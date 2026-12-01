package server

import (
	"bytes"
	"context"
	"io"
	"net/http"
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
find "$stage" -type f -exec /bin/sh -eu -c '
stage=$1
prefix=$2
anchor=$3
shift 3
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
        [ -d "./$segment" ] || mkdir -- "./$segment"
        cd -P "./$segment"
        current=$current/$segment
        [ "$(pwd -P)" = "$current" ]
    done
    [ ! -L "./$rel" ]
    temp=$(mktemp ./.heph-sync.XXXXXXXX)
    trap '\''rm -f -- "$temp"'\'' EXIT
    cp -p -- "$file" "$temp"
    mv -fT -- "$temp" "./$rel"
    trap - EXIT
done' heph-sync "$stage" "$prefix" "$anchor" {} +
`

func (s server) syncDevPod(w http.ResponseWriter, r *http.Request, user api.UserInfo, _ string) error {
	dest, err := workspacesync.Destination(r.URL.Query().Get("dest"))
	if err != nil {
		return invalid(err.Error())
	}
	var archive bytes.Buffer
	body := http.MaxBytesReader(w, r.Body, workspacesync.MaxArchiveBytes)
	defer body.Close()
	count, err := workspacesync.CopyArchive(&archive, body)
	if err != nil {
		return invalid(err.Error())
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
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
		if err := runner.Run(ctx, user.Namespace, pod, command, remotecommand.StreamOptions{Stdin: bytes.NewReader(archive.Bytes()), Stderr: io.Discard}); err != nil {
			return api.Error{Code: "BAD_GATEWAY", Message: "workspace upload failed, check that the destination is writable and contains no symlinks"}
		}
		_ = touch(ctx)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
