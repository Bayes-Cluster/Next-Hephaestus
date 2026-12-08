package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

// settledDevPod adapts DevPodInfo.Settled to the wait helper's Terminal constraint.
type settledDevPod struct{ api.DevPodInfo }

func (w settledDevPod) Terminal() bool { return w.DevPodInfo.Settled() }

func (s server) doWaitDevPod(ctx context.Context, user api.UserInfo, name, expectedUID string, timeout time.Duration) (api.DevPodInfo, error) {
	out, err := waitForWorkload(ctx, s, user, timeout, func(ctx context.Context) (settledDevPod, error) {
		info, err := s.doGetDevPod(ctx, user, name)
		if err == nil && expectedUID == "" {
			// The first observation pins the instance: a same-name rebuild can no longer
			// hijack the wait the way it would if only the name were followed.
			expectedUID = info.UID
		}
		if err == nil && info.UID != expectedUID {
			return settledDevPod{info}, api.Error{Code: "CONFLICT", Message: "DevPod instance changed"}
		}
		return settledDevPod{info}, err
	})
	info := out.DevPodInfo
	// A deadline with an observation on the table is a result, not a failure, and the caller's
	// own context still rules: only the wait's window deadline clears here.
	if errors.Is(err, context.DeadlineExceeded) && info.Name != "" && ctx.Err() == nil {
		err = nil
	}
	return info, err
}

func (s server) devPodWait(w http.ResponseWriter, r *http.Request, user api.UserInfo, _ string) error {
	timeout, err := workloadWaitTimeout(r)
	if err != nil {
		return err
	}
	r, release := s.streamRequest(r)
	defer release()
	info, err := s.doWaitDevPod(r.Context(), user, r.PathValue("name"), r.URL.Query().Get("uid"), timeout)
	return storageResult(w, http.StatusOK, info, err)
}
