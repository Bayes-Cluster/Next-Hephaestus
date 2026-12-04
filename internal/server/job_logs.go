package server

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/proxy"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
)

func (s server) resolveJobLogs(ctx context.Context, user api.UserInfo, name string, q url.Values) ([]string, jobLogSources, error) {
	ctx, err := s.withGroup(ctx, user, q.Get("group"))
	if err != nil {
		return nil, jobLogSources{}, err
	}
	pod, podUID, uid := q.Get("pod"), q.Get("pod_uid"), q.Get("uid")
	group := config.Group(ctx).ID
	job, err := s.jobs.Jobs.GetGroupJob(ctx, user.Namespace, name, group, uid)
	if err != nil && !apie.IsNotFound(err) {
		return nil, jobLogSources{}, err
	}
	if err == nil {
		uid = job.UID
	}
	source := jobLogSources{live: s.logs, names: map[string]string{}, archive: archivedJobLogs{}}
	matches := func(name, id string) bool {
		return (pod == "" || pod == name) && (podUID == "" || podUID == id)
	}
	var ids []string
	for _, p := range job.Pods {
		if matches(p.Name, p.UID) {
			ids = append(ids, p.UID)
			source.names[p.UID] = p.Name
		}
	}
	history, err := s.db.JobHistory(ctx, user.TenantID, group, uid)
	if err != nil {
		return nil, jobLogSources{}, err
	}
	for _, record := range history {
		if record.Namespace != user.Namespace || record.Name != name || (record.Kind != api.KindJob && record.Kind != api.KindJobSet) {
			continue
		}
		logs, err := s.db.JobLogs(ctx, record.UID, pod)
		if err != nil {
			return nil, jobLogSources{}, err
		}
		for _, log := range logs {
			if !matches(log.Pod, log.PodUID) {
				continue
			}
			if _, online := source.names[log.PodUID]; online {
				continue
			}
			if _, found := source.archive[log.PodUID]; !found {
				ids = append(ids, log.PodUID)
			}
			source.archive[log.PodUID] = append(source.archive[log.PodUID], log)
		}
		break
	}
	if len(ids) == 0 {
		return nil, jobLogSources{}, denied("NOT_FOUND", "no matching job pod")
	}
	counts := map[string]int{}
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = source.names[id]
		if logs := source.archive[id]; len(logs) > 0 {
			names[i] = logs[0].Pod
		}
		counts[names[i]]++
	}
	result := jobLogSources{live: s.logs, names: map[string]string{}, uids: map[string]string{}, archive: archivedJobLogs{}}
	for i, id := range ids {
		label := names[i]
		if counts[label] > 1 || podUID != "" {
			label += "/" + id
		}
		names[i] = label
		if logs := source.archive[id]; len(logs) > 0 {
			result.archive[label] = logs
		} else {
			result.names[label] = source.names[id]
			result.uids[label] = id
		}
	}
	return names, result, nil
}

type jobLogSources struct {
	live    proxy.Source
	names   map[string]string
	uids    map[string]string
	archive archivedJobLogs
}

func (s jobLogSources) LogFinished(ctx context.Context, ns, pod string) bool {
	if _, ok := s.archive[pod]; ok {
		return true
	}
	return proxy.LogFinished(ctx, s.live, ns, s.names[pod])
}

func (s jobLogSources) Open(ctx context.Context, ns, pod string, opts core.PodLogOptions) (io.ReadCloser, error) {
	if _, ok := s.archive[pod]; ok {
		return s.archive.Open(ctx, ns, pod, opts)
	}
	if live, ok := s.live.(interface {
		OpenPodUID(context.Context, string, string, string, core.PodLogOptions) (io.ReadCloser, error)
	}); ok {
		return live.OpenPodUID(ctx, ns, s.names[pod], s.uids[pod], opts)
	}
	return s.live.Open(ctx, ns, s.names[pod], opts)
}

type archivedJobLogs map[string][]store.JobLog

func (a archivedJobLogs) Open(_ context.Context, _, pod string, opts core.PodLogOptions) (io.ReadCloser, error) {
	var lines []string
	snapshots := a[pod]
	for _, log := range snapshots {
		if len(snapshots) > 1 || log.Reason != "" {
			label := log.Container
			if log.Previous {
				label += " (previous)"
			}
			if !opts.Timestamps {
				lines = append(lines, fmt.Sprintf("[%s] %s", label, log.Reason))
			}
		}
		for _, line := range strings.Split(strings.TrimSuffix(string(log.Data), "\n"), "\n") {
			if line == "" {
				continue
			}
			stamp, body, _ := strings.Cut(line, " ")
			t, err := time.Parse(time.RFC3339Nano, stamp)
			if opts.Timestamps {
				if err == nil && (opts.SinceTime == nil || !t.Before(opts.SinceTime.Time)) {
					lines = append(lines, line)
				}
			} else if err == nil {
				lines = append(lines, body)
			} else {
				lines = append(lines, line)
			}
		}
	}
	if opts.TailLines != nil && *opts.TailLines < int64(len(lines)) {
		lines = lines[int64(len(lines))-*opts.TailLines:]
	}
	var data bytes.Buffer
	for _, line := range lines {
		data.WriteString(line)
		data.WriteByte('\n')
	}
	return io.NopCloser(&data), nil
}
