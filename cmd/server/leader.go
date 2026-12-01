package main

import (
	"context"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
)

func runLeaderWorkers(ctx context.Context, client kubernetes.Interface, workers ...func(context.Context)) {
	namespace := os.Getenv("HEPH_LEASE_NAMESPACE")
	if namespace == "" {
		namespace = "hephaestus-system"
	}
	host, _ := os.Hostname()
	lock := &resourcelock.LeaseLock{
		LeaseMeta:  meta.ObjectMeta{Namespace: namespace, Name: "hephaestus-server"},
		Client:     client.CoordinationV1(),
		LockConfig: resourcelock.ResourceLockConfig{Identity: host + "_" + uuid.NewString()},
	}
	for ctx.Err() == nil {
		var gate sync.Mutex
		started, stopped := false, false
		drained := make(chan struct{})
		leaderelection.RunOrDie(ctx, leaderelection.LeaderElectionConfig{
			Lock: lock, LeaseDuration: 30 * time.Second, RenewDeadline: 20 * time.Second, RetryPeriod: 4 * time.Second,
			// Allow expiry on shutdown so a successor cannot start during worker drain.
			Callbacks: leaderelection.LeaderCallbacks{
				OnStartedLeading: func(leaderCtx context.Context) {
					gate.Lock()
					if stopped {
						gate.Unlock()
						return
					}
					started = true
					gate.Unlock()
					defer close(drained)
					slog.Info("starting control plane workers", "lease", lock.Describe())
					var wg sync.WaitGroup
					for _, worker := range workers {
						wg.Add(1)
						go func() {
							defer wg.Done()
							worker(leaderCtx)
						}()
					}
					wg.Wait()
				},
				OnStoppedLeading: func() {
					slog.Info("control plane election stopped", "lease", lock.Describe())
				},
			},
		})
		// Run can return before its asynchronous callback is scheduled.
		gate.Lock()
		stopped = true
		wait := started
		gate.Unlock()
		if wait {
			<-drained
		}
	}
}
