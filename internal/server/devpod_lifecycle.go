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
	out, err := s.jobs.DevPods.StopDevPod(r.Context(), u.Namespace, r.PathValue("name"))
	if err == nil {
		write(w, http.StatusOK, out)
	}
	return err
}

func (s server) startDevPod(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	out, err := s.jobs.DevPods.StartDevPod(r.Context(), u.Namespace, r.PathValue("name"))
	if err == nil {
		write(w, http.StatusOK, out)
	}
	return err
}

func (s server) updateDevPod(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var req api.UpdateDevPodRequest
	if err := readRequest(w, r, 65536, &req); err != nil {
		return err
	}
	out, err := s.jobs.DevPods.UpdateDevPod(r.Context(), u.Namespace, r.PathValue("name"), req)
	if err == nil {
		write(w, http.StatusOK, out)
	}
	return err
}

func (s server) runDevPod(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var req api.DevPodExecRequest
	if err := readRequest(w, r, 65536, &req); err != nil {
		return err
	}
	if len(req.Command) == 0 || req.Command[0] == "" {
		return invalid("command must contain an executable")
	}
	for _, arg := range req.Command {
		if strings.ContainsRune(arg, 0) {
			return invalid("command arguments cannot contain NUL bytes")
		}
	}
	if req.Workdir != "" && (!path.IsAbs(req.Workdir) || strings.ContainsRune(req.Workdir, 0)) {
		return invalid("workdir must be an absolute container path")
	}
	if req.TimeoutSeconds < 0 || req.TimeoutSeconds > api.MaxDevPodExecTimeoutSeconds {
		return invalid("timeout_seconds must be between 0 and 600")
	}
	if req.MaxOutputBytes < 0 || req.MaxOutputBytes > api.MaxDevPodExecOutputBytes {
		return invalid("max_output_bytes must be between 0 and 262144")
	}
	if req.TimeoutSeconds == 0 {
		req.TimeoutSeconds = api.DefaultDevPodExecTimeoutSeconds
	}
	if req.MaxOutputBytes == 0 {
		req.MaxOutputBytes = api.DefaultDevPodExecOutputBytes
	}
	pod, touch, err := s.jobs.DevPods.OpenDevPod(r.Context(), u.Namespace, r.PathValue("name"), 0)
	if err != nil {
		return err
	}
	backend, ok := s.interactive.(proxy.NonInteractive)
	if !ok {
		return api.Error{Code: "BAD_GATEWAY", Message: "DevPod command execution is unavailable"}
	}
	argv := req.Command
	if req.Workdir != "" {
		argv = append([]string{"/bin/sh", "-c", `cd "$1" || exit; shift; exec "$@"`, "heph-exec", req.Workdir}, argv...)
	}
	out, err := proxy.CaptureExec(r.Context(), time.Duration(req.TimeoutSeconds)*time.Second, req.MaxOutputBytes, func(ctx context.Context, opts remotecommand.StreamOptions) error {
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
		return api.Error{Code: "BAD_GATEWAY", Message: "DevPod command stream failed"}
	}
	write(w, http.StatusOK, out)
	return nil
}
