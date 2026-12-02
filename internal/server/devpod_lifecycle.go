package server

import (
	"context"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/proxy"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"k8s.io/client-go/tools/remotecommand"
)

func (s server) stopDevPod(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	name := r.PathValue("name")
	out, err := s.doStopDevPod(r.Context(), u, name)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doStopDevPod(ctx context.Context, u api.UserInfo, name string) (api.DevPodInfo, error) {
	out, err := s.jobs.DevPods.StopDevPod(ctx, u.Namespace, name)
	return out, err
}

func (s server) startDevPod(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	name := r.PathValue("name")
	out, err := s.doStartDevPod(r.Context(), u, name)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doStartDevPod(ctx context.Context, u api.UserInfo, name string) (api.DevPodInfo, error) {
	out, err := s.jobs.DevPods.StartDevPod(ctx, u.Namespace, name)
	return out, err
}

func (s server) updateDevPod(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var req api.UpdateDevPodRequest
	if err := readRequest(w, r, 65536, &req); err != nil {
		return err
	}
	name := r.PathValue("name")
	out, err := s.doUpdateDevPod(r.Context(), u, name, req)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doUpdateDevPod(ctx context.Context, u api.UserInfo, name string, req api.UpdateDevPodRequest) (api.DevPodInfo, error) {
	out, err := s.jobs.DevPods.UpdateDevPod(ctx, u.Namespace, name, req)
	return out, err
}

func (s server) runDevPod(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var req api.DevPodExecRequest
	if err := readRequest(w, r, 65536, &req); err != nil {
		return err
	}
	r, release := s.streamRequest(r)
	defer release()
	name := r.PathValue("name")
	out, err := s.doExecDevPod(r.Context(), u, name, req)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doExecDevPod(ctx context.Context, u api.UserInfo, name string, req api.DevPodExecRequest) (api.DevPodExecResult, error) {
	argv, err := devPodCommand(req)
	if err != nil {
		return api.DevPodExecResult{}, err
	}
	return s.captureDevPodCommand(ctx, u, name, req, argv)
}

func devPodCommand(req api.DevPodExecRequest) ([]string, error) {
	if len(req.Command) == 0 || req.Command[0] == "" {
		return nil, invalid("command must contain an executable")
	}
	for _, arg := range req.Command {
		if strings.ContainsRune(arg, 0) {
			return nil, invalid("command arguments cannot contain NUL bytes")
		}
	}
	if req.Workdir != "" && (!path.IsAbs(req.Workdir) || strings.ContainsRune(req.Workdir, 0)) {
		return nil, invalid("workdir must be an absolute container path")
	}
	if req.Workdir == "" {
		return req.Command, nil
	}
	return append([]string{"/bin/sh", "-c", `cd "$1" || exit; shift; exec "$@"`, "heph-exec", req.Workdir}, req.Command...), nil
}

func (s server) captureDevPodCommand(ctx context.Context, u api.UserInfo, name string, req api.DevPodExecRequest, argv []string) (api.DevPodExecResult, error) {
	if req.TimeoutSeconds < 0 || req.TimeoutSeconds > api.MaxDevPodExecTimeoutSeconds {
		return *new(api.DevPodExecResult), invalid("timeout_seconds must be between 0 and 600")
	}
	if req.MaxOutputBytes < 0 || req.MaxOutputBytes > api.MaxDevPodExecOutputBytes {
		return *new(api.DevPodExecResult), invalid("max_output_bytes must be between 0 and 262144")
	}
	if req.TimeoutSeconds == 0 {
		req.TimeoutSeconds = api.DefaultDevPodExecTimeoutSeconds
	}
	if req.MaxOutputBytes == 0 {
		req.MaxOutputBytes = api.DefaultDevPodExecOutputBytes
	}
	pod, touch, err := s.jobs.DevPods.OpenDevPod(ctx, u.Namespace, name, 0)
	if err != nil {
		return *new(api.DevPodExecResult), err
	}
	backend, ok := s.interactive.(proxy.NonInteractive)
	if !ok {
		return *new(api.DevPodExecResult), api.Error{Code: "BAD_GATEWAY", Message: "DevPod command execution is unavailable"}
	}
	out, err := proxy.CaptureExec(ctx, time.Duration(req.TimeoutSeconds)*time.Second, req.MaxOutputBytes, func(ctx context.Context, opts remotecommand.StreamOptions) error {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		go func() {
			ticker := time.NewTicker(15 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if err := touch(ctx); err != nil {
						cancel()
						return
					}
				}
			}
		}()
		return backend.Run(ctx, u.Namespace, pod, argv, opts)
	})
	if err != nil {
		return *new(api.DevPodExecResult), api.Error{Code: "BAD_GATEWAY", Message: "DevPod command stream failed"}
	}
	return out, nil
}
