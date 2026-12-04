package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	core "k8s.io/api/core/v1"
	apie "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
)

type Source interface {
	Open(context.Context, string, string, core.PodLogOptions) (io.ReadCloser, error)
}

type KubernetesLogs struct{ Client kubernetes.Interface }

func (l KubernetesLogs) OpenPodUID(ctx context.Context, ns, pod, uid string, opts core.PodLogOptions) (io.ReadCloser, error) {
	pods := l.Client.CoreV1().Pods(ns)
	check := func() (*core.Pod, error) {
		p, err := pods.Get(ctx, pod, meta.GetOptions{})
		if err == nil && string(p.UID) != uid {
			return nil, apie.NewNotFound(schema.GroupResource{Resource: "pods"}, pod)
		}
		return p, err
	}
	p, err := check()
	if err != nil {
		return nil, err
	}
	if opts.Container == DevContainer {
		opts.Container = workloadContainerName(p)
	}
	stream, err := pods.GetLogs(pod, &opts).Stream(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := check(); err != nil {
		stream.Close()
		return nil, err
	}
	return stream, nil
}

func (l KubernetesLogs) Open(ctx context.Context, ns, pod string, opts core.PodLogOptions) (io.ReadCloser, error) {
	if opts.Container == DevContainer {
		container, err := workloadContainer(ctx, l.Client, ns, pod)
		if err != nil {
			return nil, err
		}
		opts.Container = container
	}
	return l.Client.CoreV1().Pods(ns).GetLogs(pod, &opts).Stream(ctx)
}

func Write(w http.ResponseWriter, r *http.Request, source Source, ns string, pods []string, follow bool, tail int64) error {
	return WriteContainer(w, r, source, ns, pods, DevContainer, follow, tail)
}

func WriteContainer(w http.ResponseWriter, r *http.Request, source Source, ns string, pods []string, container string, follow bool, tail int64) error {
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	opts := core.PodLogOptions{Follow: follow, TailLines: &tail, Container: container}
	if !follow {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		return copyRecentLogs(ctx, w, source, ns, pods, opts)
	}
	flusher, err := startLogStream(w)
	if err != nil {
		return err
	}
	type event struct {
		pod, line string
		failed    bool
	}
	events := make(chan event)
	send := func(e event) {
		select {
		case events <- e:
		case <-ctx.Done():
		}
	}
	var readers sync.WaitGroup
	defer func() {
		cancel()
		readers.Wait()
	}()
	for _, pod := range pods {
		readers.Add(1)
		go func() {
			defer readers.Done()
			stream, err := source.Open(ctx, ns, pod, opts)
			if err != nil {
				send(event{pod: pod, failed: true})
				return
			}
			stop := context.AfterFunc(ctx, func() { _ = stream.Close() })
			defer func() {
				if stop() {
					_ = stream.Close()
				}
			}()
			scanner := bufio.NewScanner(stream)
			scanner.Buffer(make([]byte, 4096), 1<<20)
			for ctx.Err() == nil && scanner.Scan() {
				send(event{pod: pod, line: scanner.Text()})
			}
			if scanner.Err() != nil && ctx.Err() == nil {
				send(event{pod: pod, failed: true})
			}
		}()
	}
	go func() { readers.Wait(); close(events) }()
	for {
		select {
		case <-ctx.Done():
			return nil
		case e, ok := <-events:
			if !ok {
				return nil
			}
			if e.failed {
				body, _ := json.Marshal(api.LogEvent{Pod: e.pod, Line: "Log stream unavailable"})
				if _, err := fmt.Fprintf(w, "event: error\ndata: %s\n\n", body); err != nil {
					return nil
				}
			} else {
				body, _ := json.Marshal(api.LogEvent{Pod: e.pod, Line: e.line})
				if _, err := fmt.Fprintf(w, "data: %s\n\n", body); err != nil {
					return nil
				}
			}
			flusher.Flush()
		}
	}
}

func startLogStream(w http.ResponseWriter) (http.Flusher, error) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return nil, fmt.Errorf("streaming is unavailable")
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	flusher.Flush()
	return flusher, nil
}

// CopyRecentLogs writes a non-following log excerpt to a transport-neutral writer.
func CopyRecentLogs(ctx context.Context, w io.Writer, source Source, ns string, pods []string, container string, tail int64) error {
	return copyRecentLogs(ctx, w, source, ns, pods, core.PodLogOptions{TailLines: &tail, Container: container})
}

func copyRecentLogs(ctx context.Context, w io.Writer, source Source, ns string, pods []string, opts core.PodLogOptions) error {
	// Open and close each upstream response independently to bound connections.
	for i, pod := range pods {
		stream, err := source.Open(ctx, ns, pod, opts)
		if err != nil {
			if i == 0 {
				return err
			}
			_, err = fmt.Fprintf(w, "\n[%s] Log stream unavailable\n", pod)
			if err != nil {
				return nil
			}
			continue
		}
		stop := context.AfterFunc(ctx, func() { _ = stream.Close() })
		if len(pods) > 1 {
			_, err = fmt.Fprintf(w, "\n[%s]\n", pod)
		}
		if err == nil {
			_, err = io.Copy(w, stream)
		}
		if stop() {
			_ = stream.Close()
		}
		if err != nil {
			return nil
		}
	}
	return nil
}
