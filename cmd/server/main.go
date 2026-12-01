package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/billing"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/directory"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/proxy"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/server"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"github.com/Bayes-Cluster/Next-Hephaestus/web"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "storage-helper" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := runStorageHelper(ctx, os.Args[2:]); err != nil {
			slog.Error("storage helper failed", "error", err)
			os.Exit(1)
		}
		return
	}
	path := flag.String("config", "configs/server.example.yaml", "server configuration file")
	kubeconfig := flag.String("kubeconfig", "", "Kubernetes configuration file (defaults to in-cluster credentials)")
	staticOnly := flag.Bool("dev-static-only", false, "use only explicitly configured development tokens")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *path, *kubeconfig, *staticOnly); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, path, kubeconfig string, staticOnly bool) error {
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	var restCfg *rest.Config
	if kubeconfig == "" {
		restCfg, err = rest.InClusterConfig()
	} else {
		restCfg, err = clientcmd.BuildConfigFromFlags("", kubeconfig)
	}
	if err != nil {
		return err
	}
	client, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return err
	}
	dyn, err := dynamic.NewForConfig(restCfg)
	if err != nil {
		return err
	}
	var verifier *auth.Verifier
	if staticOnly {
		verifier, err = auth.NewStaticVerifier(cfg.Auth)
	} else {
		discover, cancel := context.WithTimeout(ctx, 15*time.Second)
		verifier, err = auth.NewVerifier(discover, cfg.Auth)
		cancel()
	}
	if err != nil {
		return fmt.Errorf("initialize authentication: %w", err)
	}
	secretMetadata, err := metadata.NewForConfig(restCfg)
	if err != nil {
		return err
	}
	cleanupCtx, stopCleanup := context.WithCancel(ctx)
	defer stopCleanup()
	go k8s.RunGitCredentialCleanup(cleanupCtx, secretMetadata)
	manager := k8s.New(client, dyn, cfg)
	cacheCtx, cancelCacheSetup := context.WithTimeout(cleanupCtx, 15*time.Second)
	err = manager.ConfigureWorkloadCache(cacheCtx)
	cancelCacheSetup()
	if err != nil {
		return err
	}
	if cfg.Storage.Driver == "sqlite" && cfg.Storage.DSN != ":memory:" && !strings.HasPrefix(cfg.Storage.DSN, "file:") {
		if err := os.MkdirAll(filepath.Dir(cfg.Storage.DSN), 0700); err != nil {
			return fmt.Errorf("create SQLite directory: %w", err)
		}
	}
	db, err := store.Open(ctx, cfg.Storage.Driver, cfg.Storage.DSN)
	if err != nil {
		return fmt.Errorf("initialize storage: %w", err)
	}
	defer db.Close()
	if err := db.SeedCatalog(ctx, cfg); err != nil {
		return fmt.Errorf("seed catalog: %w", err)
	}
	if err := manager.ConfigureData(db); err != nil {
		return fmt.Errorf("initialize object storage: %w", err)
	}
	tenants := tenant.New(client, dyn, cfg, db)
	artifactDone := make(chan struct{})
	go func() {
		defer close(artifactDone)
		manager.RunArtifactCopies(cleanupCtx, tenants)
	}()
	defer func() { stopCleanup(); <-artifactDone }()
	dataDone := make(chan struct{})
	go func() {
		defer close(dataDone)
		manager.RunExports(cleanupCtx, restCfg)
	}()
	prefetchDone := make(chan struct{})
	go func() {
		defer close(prefetchDone)
		manager.RunPrefetchRefresh(cleanupCtx)
	}()
	defer func() { stopCleanup(); <-dataDone; <-prefetchDone }()
	var users directory.Directory
	if cfg.Directory.Gitea.AdminToken != "" {
		users = directory.NewGitea(cfg.Directory.Gitea.URL, cfg.Directory.Gitea.AdminToken)
	}
	billingDone := make(chan struct{})
	go func() {
		defer close(billingDone)
		billing.Engine{Store: db, Source: manager, Config: cfg}.Run(cleanupCtx)
	}()
	defer func() { stopCleanup(); <-billingDone }()
	reaperDone, eventsDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(reaperDone)
		manager.RunDevPodReaper(cleanupCtx)
	}()
	go func() {
		defer close(eventsDone)
		manager.RunPlatformEvents(cleanupCtx)
	}()
	defer func() { stopCleanup(); <-reaperDone; <-eventsDone }()
	webFS, err := web.DistFS()
	if err != nil {
		return fmt.Errorf("load embedded web dashboard: %w", err)
	}
	handler := server.New(cfg, verifier, tenants, manager, proxy.KubernetesLogs{Client: client},
		proxy.KubernetesInteractive{Client: client, Config: restCfg}, server.Options{Store: db, Directory: users, WebFS: webFS})
	httpServer := &http.Server{Addr: cfg.Server.ListenAddr, Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute,
		BaseContext: func(net.Listener) context.Context { return cleanupCtx }}
	done := make(chan error, 1)
	go func() { done <- httpServer.ListenAndServe() }()
	slog.Info("serving HTTP", "addr", cfg.Server.ListenAddr)
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		drain, cancel := context.WithTimeout(context.Background(), cfg.Server.ShutdownTimeout)
		defer cancel()
		if err := httpServer.Shutdown(drain); err != nil {
			_ = httpServer.Close()
			<-done
			return err
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}

func runStorageHelper(ctx context.Context, args []string) error {
	switch {
	case len(args) == 1 && args[0] == "wait":
		<-ctx.Done()
		return nil
	case len(args) == 2 && args[0] == "archive":
		return storage.ExportArchive(args[1], os.Stdout)
	case len(args) == 5 && args[0] == "artifact-copy":
		return storage.CopyArtifact(args[1], args[2], args[3], args[4], true)
	case len(args) == 4 && args[0] == "artifact-import-workspace":
		return storage.CopyArtifact(args[1], args[2], args[3], "", false)
	case len(args) == 3 && args[0] == "prefetch":
		return storage.Prefetch(ctx, args[1], args[2])
	case len(args) == 3 && args[0] == "prefetch-external":
		return storage.PrefetchExternal(ctx, args[1], args[2])
	case len(args) == 3 && args[0] == "export-external":
		usage, err := storage.ExportExternal(ctx, args[1], args[2])
		return errors.Join(err, json.NewEncoder(os.Stdout).Encode(usage))
	default:
		return errors.New("invalid storage helper arguments")
	}
}
