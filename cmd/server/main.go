package main

import (
	"context"
	"encoding/base64"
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
	"strconv"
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
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/Bayes-Cluster/Next-Hephaestus/web"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "storage-helper" {
		if len(os.Args) >= 5 && os.Args[2] == "run-with-log" {
			os.Exit(runWithLog("/heph-run", os.Args[3], os.Args[4:], jobLogFileLimit))
		}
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

// discoverVerifier fetches the OIDC discovery document with bounded retries so
// a cold-starting Gitea does not crash-loop the control plane. The worst case
// (six 15s attempts with 3s pauses, 105s total) stays under the 150 seconds
// the chart's startupProbe allows before kubelet restarts the container.
func discoverVerifier(ctx context.Context, cfg config.Auth) (*auth.Verifier, error) {
	const attempts, timeout, pause = 6, 15 * time.Second, 3 * time.Second
	var verifier *auth.Verifier
	var err error
	for attempt := 1; attempt <= attempts; attempt++ {
		discover, cancel := context.WithTimeout(ctx, timeout)
		verifier, err = auth.NewVerifier(discover, cfg)
		cancel()
		if err == nil {
			return verifier, nil
		}
		if ctx.Err() != nil {
			return nil, err
		}
		slog.Warn("oidc discovery failed", "attempt", attempt, "error", err)
		if attempt < attempts {
			select {
			case <-ctx.Done():
				return nil, err
			case <-time.After(pause):
			}
		}
	}
	return nil, err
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
	// The server drives every namespace's workloads; client-go's defaults (5 QPS, burst 10)
	// saturate on a burst of job creations and start client-side throttling, which the waits
	// then have to survive. 20 QPS with a 40 burst keeps one creation from doing that.
	restCfg.QPS = 20
	restCfg.Burst = 40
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
		verifier, err = discoverVerifier(ctx, cfg.Auth)
	}
	if err != nil {
		return fmt.Errorf("initialize authentication: %w", err)
	}
	secretMetadata, err := metadata.NewForConfig(restCfg)
	if err != nil {
		return err
	}
	servingCtx, stopServing := context.WithCancel(context.WithoutCancel(ctx))
	defer stopServing()
	shutdownCtx, stopStreams := context.WithCancel(ctx)
	defer stopStreams()
	manager := k8s.New(client, dyn, cfg)
	cacheCtx, cancelCacheSetup := context.WithTimeout(ctx, 15*time.Second)
	err = manager.Observer.ConfigureWorkloadCache(cacheCtx)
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
	if err := manager.Observer.ConfigureJobHistory(servingCtx, db); err != nil {
		return err
	}
	manager.Observer.StartWorkloadCache(servingCtx)
	listenerCtx, stopListener := context.WithCancel(ctx)
	listenerDone := make(chan struct{})
	go func() {
		defer close(listenerDone)
		db.ListenEvents(listenerCtx, cfg.Storage.DSN)
	}()
	defer func() {
		stopListener()
		<-listenerDone
	}()
	if err := db.SeedCatalog(ctx, cfg); err != nil {
		return fmt.Errorf("seed catalog: %w", err)
	}
	if err := manager.Transfers.ConfigureData(db); err != nil {
		return fmt.Errorf("initialize object storage: %w", err)
	}
	tenants := tenant.New(client, dyn, cfg, db)
	var users directory.Directory
	if cfg.Directory.Gitea.AdminToken != "" {
		users = directory.NewGitea(cfg.Directory.Gitea.URL, cfg.Directory.Gitea.PublicURL, cfg.Directory.Gitea.AdminToken)
	}
	webFS, err := web.DistFS()
	if err != nil {
		return fmt.Errorf("load embedded web dashboard: %w", err)
	}
	workersDone := make(chan struct{})
	go func() {
		defer close(workersDone)
		runLeaderWorkers(shutdownCtx, client,
			func(ctx context.Context) {
				k8s.RunGitCredentialCleanup(ctx, secretMetadata, manager.Observer.GitCredentialOwnerActive)
			},
			func(ctx context.Context) { manager.Transfers.RunArtifactTransfers(ctx, tenants) },
			func(ctx context.Context) { manager.Transfers.RunExports(ctx, restCfg) },
			manager.Transfers.RunPrefetchRefresh,
			billing.Engine{Store: db, Source: manager.Observer, Config: cfg}.Run,
			manager.DevPods.RunDevPodReaper,
			manager.Observer.RunPlatformEvents,
			func(ctx context.Context) { manager.WorkflowService.RunWorkflowSubmissionSweep(ctx) },
		)
	}()
	defer func() { stopStreams(); stopServing(); <-workersDone }()
	handler := server.New(cfg, verifier, tenants, manager, proxy.KubernetesLogs{Client: client},
		proxy.KubernetesInteractive{Client: client, Config: restCfg}, server.Options{
			Store: db, Directory: users, WebFS: webFS, StreamShutdown: shutdownCtx,
		})
	httpServer := &http.Server{Addr: cfg.Server.ListenAddr, Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute,
		BaseContext: func(net.Listener) context.Context { return servingCtx }}
	done := make(chan error, 1)
	go func() { done <- httpServer.ListenAndServe() }()
	slog.Info("serving HTTP", "addr", cfg.Server.ListenAddr)
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		stopStreams()
		drain, cancel := context.WithTimeout(context.Background(), cfg.Server.ShutdownTimeout)
		defer cancel()
		if err := httpServer.Shutdown(drain); err != nil {
			stopServing()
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

// reportCopiedSize answers the copy's outcome and reports the bytes the walk laid down as the
// termination message the reconciler reads. A failed copy keeps the message empty, so the log
// fallback carries the error.
func reportCopiedSize(written int64, err error) error {
	if err != nil {
		return err
	}
	return os.WriteFile("/dev/termination-log", []byte(strconv.FormatInt(written, 10)), 0644)
}

func runStorageHelper(ctx context.Context, args []string) error {
	switch {
	case len(args) >= 5 && args[0] == "scan-job-metrics":
		var cursors map[string]storage.MetricCursor
		raw, err := base64.RawStdEncoding.DecodeString(strings.Join(args[4:], ""))
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &cursors); err != nil {
			return err
		}
		allowance, err := strconv.Atoi(args[3])
		if err != nil {
			return err
		}
		if allowance < 1 {
			return errors.New("invalid storage helper arguments")
		}
		batch, err := storage.ScanJobMetrics(ctx, args[1], args[2], cursors, allowance)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(batch)
	case len(args) == 6 && args[0] == "browse":
		offset, err := strconv.Atoi(args[5])
		if err != nil {
			return err
		}
		result, err := storage.Browse(args[1], args[2], args[3], args[4] == "true", offset)
		if err != nil {
			var detail api.Error
			if !errors.As(err, &detail) {
				detail = api.Error{Code: "UNAVAILABLE", Message: "could not read output"}
			}
			result.Error = &detail
		}
		return json.NewEncoder(os.Stdout).Encode(result)
	case len(args) == 4 && args[0] == "dump":
		_, err := storage.Dump(args[1], args[2], args[3], os.Stdout)
		if err == nil {
			return nil
		}
		var detail api.Error
		if !errors.As(err, &detail) {
			// A failure after the header: the stream the size declared is already truncated,
			// so the exit code carries the failure and stdout stays a byte stream.
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(storage.DumpHeader{Error: &detail})
	case len(args) == 3 && args[0] == "read-tfevents":
		return readTFEvents(ctx, args[1], args[2], os.Stdout)
	case len(args) == 2 && args[0] == "install-log-helper":
		return installLogHelper(args[1])
	case len(args) == 1 && args[0] == "wait":
		<-ctx.Done()
		return nil
	case len(args) == 3 && args[0] == "export-platform":
		usage, err := storage.ExportPlatform(ctx, args[1], args[2], os.Stdin)
		return errors.Join(err, json.NewEncoder(os.Stdout).Encode(usage))
	case len(args) == 5 && args[0] == "artifact-copy":
		return reportCopiedSize(storage.CopyArtifact(args[1], args[2], args[3], args[4]))
	case len(args) == 4 && args[0] == "artifact-import-workspace":
		return reportCopiedSize(storage.CopyArtifact(args[1], args[2], args[3], ""))
	case len(args) == 3 && args[0] == "prefetch":
		return storage.Prefetch(ctx, args[1], args[2])
	case len(args) >= 3 && args[0] == "prefetch-external":
		written, err := storage.PrefetchExternal(ctx, args[1], args[2])
		// The argument gates the report because the workload init container shares this
		// subcommand and its termination message is not a size. A failed run leaves the
		// message to the error the log fallback carries.
		if err == nil && len(args) > 3 && args[3] == "report-size" {
			err = os.WriteFile("/dev/termination-log", []byte(strconv.FormatInt(written, 10)), 0644)
		}
		return err
	case len(args) == 3 && args[0] == "export-external":
		usage, err := storage.ExportExternal(ctx, args[1], args[2])
		return errors.Join(err, json.NewEncoder(os.Stdout).Encode(usage))
	case len(args) == 3 && args[0] == "unpack":
		return storage.Unpack(ctx, args[1], args[2])
	case len(args) == 3 && args[0] == "unpack-archive-object":
		return storage.UnpackArchiveObject(ctx, args[1], args[2])
	case len(args) == 3 && args[0] == "check-archive-publication":
		published, err := storage.ArchivePublished(ctx, args[1], args[2])
		if err != nil {
			return err
		}
		return os.WriteFile("/dev/termination-log", []byte(strconv.FormatBool(published)), 0644)
	default:
		return errors.New("invalid storage helper arguments")
	}
}
