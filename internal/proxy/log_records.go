package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const maxLogOverlapBytes = 256 << 10

func (l KubernetesLogs) logFinished(ctx context.Context, ns, name string) bool {
	pod, err := l.Client.CoreV1().Pods(ns).Get(ctx, name, meta.GetOptions{})
	if err != nil {
		return false
	}
	if pod.Status.Phase == core.PodSucceeded || pod.Status.Phase == core.PodFailed {
		return true
	}
	if pod.Spec.RestartPolicy == core.RestartPolicyNever {
		container := workloadContainerName(pod)
		for _, status := range pod.Status.ContainerStatuses {
			if status.Name == container && status.State.Terminated != nil {
				return true
			}
		}
	}
	return false
}

func LogFinished(ctx context.Context, source Source, ns, pod string) bool {
	if source, ok := source.(interface {
		LogFinished(context.Context, string, string) bool
	}); ok {
		return source.LogFinished(ctx, ns, pod)
	}
	status, ok := source.(interface {
		logFinished(context.Context, string, string) bool
	})
	return ok && status.logFinished(ctx, ns, pod)
}

// WriteLogRecords streams resumable records for one job Pod.
func WriteLogRecords(w http.ResponseWriter, r *http.Request, source Source, ns, pod string, follow bool, cursor string) error {
	opts := core.PodLogOptions{Container: DevContainer, Follow: follow, Timestamps: true}
	var resumeTime time.Time
	var resumeOccurrence uint64
	var resumeWindowEnd time.Time
	if cursor != "" {
		stamp, occurrence, found := strings.Cut(cursor, "/")
		var stampErr, occurrenceErr error
		resumeTime, stampErr = time.Parse(time.RFC3339Nano, stamp)
		resumeOccurrence, occurrenceErr = strconv.ParseUint(occurrence, 10, 64)
		if !found || stampErr != nil || resumeTime.IsZero() || occurrenceErr != nil || resumeOccurrence == 0 {
			return api.Error{Code: "INVALID_ARGUMENT", Message: "invalid log cursor"}
		}
		// Kubernetes encodes SinceTime at second precision. Include the prior
		// second because stdout and stderr timestamps can arrive out of order.
		resumeSecond := resumeTime.Truncate(time.Second)
		since := meta.NewTime(resumeSecond.Add(-time.Second))
		opts.SinceTime = &since
		resumeWindowEnd = resumeSecond.Add(2 * time.Second)
	}

	flusher, err := startLogStream(w)
	if err != nil {
		return err
	}
	ctx := r.Context()
	send := func(kind string, body []byte) bool {
		if ctx.Err() != nil {
			return false
		}
		if kind != "" {
			if _, err := fmt.Fprintf(w, "event: %s\n", kind); err != nil {
				return false
			}
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", body); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	sendNotice := func(kind, message string) bool {
		body, _ := json.Marshal(api.LogEvent{Pod: pod, Line: message})
		return send(kind, body)
	}
	const unavailable = "Log stream unavailable"
	const gap = "resume position is no longer available"
	var overlap []byte
	recoverOverlap := func(message string) bool {
		if !sendNotice("warning", message) {
			return false
		}
		for len(overlap) > 0 {
			body, remaining, _ := bytes.Cut(overlap, []byte{'\n'})
			if !send("", body) {
				return false
			}
			overlap = remaining
		}
		overlap = nil
		return true
	}
	stream, err := source.Open(ctx, ns, pod, opts)
	if err != nil {
		sendNotice("error", unavailable)
		return nil
	}
	stop := context.AfterFunc(ctx, func() { _ = stream.Close() })
	defer func() {
		if stop() {
			_ = stream.Close()
		}
	}()
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	scanner.Split(scanLogRecord)
	occurrences := make(map[time.Time]uint64)
	var latestSecond time.Time
	resuming := cursor != ""
	for ctx.Err() == nil && scanner.Scan() {
		record := scanner.Bytes()
		if record[len(record)-1] != '\n' && (follow || scanner.Err() != nil) {
			break
		}
		stamp, line, found := strings.Cut(strings.TrimSuffix(strings.TrimSuffix(string(record), "\n"), "\r"), " ")
		recordTime, err := time.Parse(time.RFC3339Nano, stamp)
		if !found || err != nil || recordTime.IsZero() {
			sendNotice("error", unavailable)
			return nil
		}
		recordTime = recordTime.UTC()
		if second := recordTime.Truncate(time.Second); second.After(latestSecond) {
			latestSecond = second
			keepSince := second.Add(-time.Second)
			maps.DeleteFunc(occurrences, func(t time.Time, _ uint64) bool { return t.Before(keepSince) })
		}
		occurrences[recordTime]++
		occurrence := occurrences[recordTime]
		inOverlap := resuming && recordTime.Before(resumeWindowEnd)
		if inOverlap && !recordTime.After(resumeTime) {
			if recordTime.Equal(resumeTime) && occurrence == resumeOccurrence {
				resuming = false
				overlap = nil
			}
			continue
		}
		position := recordTime.Format(time.RFC3339Nano) + "/" + strconv.FormatUint(occurrence, 10)
		body, _ := json.Marshal(api.LogEvent{Pod: pod, Line: line, Cursor: position})
		if resuming {
			message := gap
			if inOverlap {
				// Marshal escapes newlines in the log text. Keep one complete JSON record per line.
				if len(body)+1 <= maxLogOverlapBytes-len(overlap) {
					if overlap == nil {
						overlap = make([]byte, 0, maxLogOverlapBytes)
					}
					overlap = append(overlap, body...)
					overlap = append(overlap, '\n')
					continue
				}
				message = fmt.Sprintf("resume overlap exceeded %d KiB, so some log records may be repeated", maxLogOverlapBytes>>10)
			}
			resuming = false
			if !recoverOverlap(message) {
				return nil
			}
		}
		if !send("", body) {
			return nil
		}
	}
	if scanner.Err() != nil {
		sendNotice("error", unavailable)
		return nil
	}
	if resuming && !recoverOverlap(gap) {
		return nil
	}
	if follow {
		// A clean EOF can mask a kubelet copy error. Stop following only after termination.
		if ctx.Err() != nil || !LogFinished(ctx, source, ns, pod) {
			return nil
		}
	}
	send("complete", []byte("{}"))
	return nil
}

// Keep the delimiter so a fragment from an interrupted live read can't become a cursor.
func scanLogRecord(data []byte, atEOF bool) (int, []byte, error) {
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		return i + 1, data[:i+1], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}
