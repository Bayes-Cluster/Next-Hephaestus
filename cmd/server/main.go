package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/proxy"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/server"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/tenant"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

func main() {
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
	go manager.RunDevPodReaper(cleanupCtx)
	handler := server.New(cfg, verifier, tenant.New(client, dyn, cfg), manager, proxy.KubernetesLogs{Client: client},
		proxy.KubernetesInteractive{Client: client, Config: restCfg})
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
