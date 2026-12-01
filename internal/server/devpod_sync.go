package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/proxy"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/workspacesync"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"k8s.io/client-go/tools/remotecommand"
)

const unpackWorkspace = `
set -eu
anchor=$1
dest=$2
cd -P "$anchor"
[ "$(pwd -P)" = "$anchor" ]
prefix=${dest#"$anchor"}
prefix=${prefix#/}
stage=$(mktemp -d /tmp/heph-sync.XXXXXXXX)
trap 'rm -rf -- "$stage"' EXIT
tar -xf - -C "$stage"
mkdir -p "$stage/upload" "$stage/delete"
for operation in upload delete; do
find "$stage/$operation" -type f -exec /bin/sh -eu -c '
stage=$1
prefix=$2
anchor=$3
operation=$4
shift 4
for file do
    cd -P "$anchor"
    [ "$(pwd -P)" = "$anchor" ]
    rel=${file#"$stage/"}
    [ -z "$prefix" ] || rel=$prefix/$rel
    current=$anchor
    while [ "${rel#*/}" != "$rel" ]; do
        segment=${rel%%/*}
        rel=${rel#*/}
        [ ! -L "./$segment" ]
        if [ ! -d "./$segment" ]; then
            if [ "$operation" = delete ]; then
                [ ! -e "./$segment" ] && continue 2
                exit 1
            fi
            mkdir -- "./$segment"
        fi
        cd -P "./$segment"
        current=$current/$segment
        [ "$(pwd -P)" = "$current" ]
    done
    [ ! -L "./$rel" ]
    { [ ! -e "./$rel" ] || [ -f "./$rel" ]; }
    if [ "$operation" = delete ]; then
        rm -f "./$rel"
        continue
    fi
    temp=$(mktemp -d ./.heph-sync.XXXXXXXX)
    trap '\''rm -rf -- "$temp"'\'' EXIT
    cp -p -- "$file" "$temp/$rel"
    # Passing the parent fixes the target basename even if it becomes a directory.
    mv -f "$temp/$rel" .
    rmdir "$temp"
    trap - EXIT
done' heph-sync "$stage/$operation" "$prefix" "$anchor" "$operation" {} +
done
`

var syncSpoolSlots = make(chan struct{}, 4)

type syncSpool struct {
	io.Writer
	remaining int64
}

func (s *syncSpool) Write(data []byte) (int, error) {
	if int64(len(data)) > s.remaining {
		return 0, fmt.Errorf("sanitized workspace archive exceeds %d bytes", workspacesync.MaxArchiveBytes)
	}
	n, err := s.Writer.Write(data)
	s.remaining -= int64(n)
	if err != nil {
		return n, &syncSpoolError{fmt.Errorf("write sync spool: %w", err)}
	}
	return n, nil
}

type syncSpoolError struct{ error }

func (s server) syncDevPod(w http.ResponseWriter, r *http.Request, user api.UserInfo, _ string) error {
	dest, err := workspacesync.Destination(r.URL.Query().Get("dest"))
	if err != nil {
		return invalid(err.Error())
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	select {
	case syncSpoolSlots <- struct{}{}:
		defer func() { <-syncSpoolSlots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	archive, err := os.CreateTemp("", "heph-sync-*.tar")
	if err != nil {
		return err
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	body := http.MaxBytesReader(w, r.Body, workspacesync.MaxArchiveBytes)
	defer body.Close()
	deadline, _ := ctx.Deadline()
	controller := http.NewResponseController(w)
	if controller.SetReadDeadline(deadline) == nil {
		defer controller.SetReadDeadline(time.Time{})
	}
	count, err := workspacesync.CopyArchive(&syncSpool{Writer: archive, remaining: workspacesync.MaxArchiveBytes}, body)
	if err != nil {
		var diskError *syncSpoolError
		if errors.As(err, &diskError) {
			return err
		}
		return invalid(err.Error())
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return err
	}
	pod, touch, err := s.jobs.DevPods.OpenDevPod(ctx, user.Namespace, r.PathValue("name"), 0)
	if err != nil {
		return err
	}
	runner, ok := s.interactive.(proxy.NonInteractive)
	if !ok {
		return api.Error{Code: "BAD_GATEWAY", Message: "DevPod sync is unavailable"}
	}
	if count > 0 {
		command := []string{"/bin/sh", "-eu", "-c", unpackWorkspace, "heph-sync", "/workspace", dest}
		if err := runner.Run(ctx, user.Namespace, pod, command, remotecommand.StreamOptions{Stdin: archive, Stderr: io.Discard}); err != nil {
			return api.Error{Code: "BAD_GATEWAY", Message: "workspace sync failed, check destination permissions and path conflicts"}
		}
		_ = touch(ctx)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
