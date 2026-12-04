package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	core "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	restfake "k8s.io/client-go/rest/fake"
)

func TestFollowRejectsReplacedPodBeforeExposingLogs(t *testing.T) {
	uid := "expected"
	client, err := kubernetes.NewForConfigAndClient(&rest.Config{Host: "http://kubernetes.test"}, restfake.CreateHTTPClient(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		if strings.HasSuffix(r.URL.Path, "/log") {
			uid = "replacement"
			if r.URL.Query().Get("follow") != "true" {
				t.Error("follow option lost")
			}
			_, _ = io.WriteString(w, "replacement secret\n")
		} else {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"metadata":{"uid":"`+uid+`"}}`)
		}
		return w.Result(), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := (KubernetesLogs{Client: client}).OpenPodUID(t.Context(), "ns", "pod", "expected", core.PodLogOptions{Follow: true})
	if stream != nil {
		stream.Close()
	}
	if err == nil || stream != nil || uid != "replacement" {
		t.Fatalf("replacement accepted: stream=%v err=%v uid=%q", stream, err, uid)
	}
}

type blockedLogs struct {
	started chan struct{}
	closed  chan struct{}
	once    sync.Once
}

func (b *blockedLogs) Open(context.Context, string, string, core.PodLogOptions) (io.ReadCloser, error) {
	return b, nil
}

func (b *blockedLogs) Read([]byte) (int, error) {
	close(b.started)
	<-b.closed
	return 0, io.EOF
}

func (b *blockedLogs) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}

func TestFollowClosesUpstreamOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	logs := &blockedLogs{started: make(chan struct{}), closed: make(chan struct{})}
	defer logs.Close()
	req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
	done := make(chan error, 1)
	go func() { done <- Write(httptest.NewRecorder(), req, logs, "u-alice", []string{"pod"}, true, 200) }()
	select {
	case <-logs.started:
	case <-time.After(time.Second):
		t.Fatal("log stream did not open")
	}
	cancel()
	select {
	case <-logs.closed:
	case <-time.After(time.Second):
		t.Fatal("upstream stream stayed open after cancellation")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

type logText string

func (text logText) Open(context.Context, string, string, core.PodLogOptions) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(string(text))), nil
}

func (logText) logFinished(context.Context, string, string) bool { return true }

type runningLogs struct{ Source }

func (runningLogs) logFinished(context.Context, string, string) bool { return false }

type interruptedLogs string

func (text interruptedLogs) Open(context.Context, string, string, core.PodLogOptions) (io.ReadCloser, error) {
	return io.NopCloser(io.MultiReader(strings.NewReader(string(text)), iotest.ErrReader(io.ErrUnexpectedEOF))), nil
}

func TestLogRecordsFollowEnd(t *testing.T) {
	const stamp = "2026-12-02T12:00:00.123456789Z"
	const record = "data: {\"pod\":\"pod\",\"line\":\"finished\",\"cursor\":\"" + stamp + "/1\"}\n\n"
	for _, tc := range []struct {
		name string
		logs Source
		want string
	}{
		{"clean EOF", logText(stamp + " finished\n"), record + "event: complete\ndata: {}\n\n"},
		{"clean EOF with terminal fragment", logText(stamp + " finished\n" + stamp + " fragment"), record + "event: complete\ndata: {}\n\n"},
		{"clean EOF while running", runningLogs{logText(stamp + " finished\n" + stamp + " fragment")}, record},
		{"clean EOF on record boundary while running", runningLogs{logText(stamp + " finished\n")}, record},
		{"interrupted", interruptedLogs(stamp + " finished\n" + stamp + " fragment"), record + "event: error\ndata: {\"pod\":\"pod\",\"line\":\"Log stream unavailable\"}\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			if err := WriteLogRecords(w, r, tc.logs, "tenant", "pod", true, ""); err != nil {
				t.Fatal(err)
			}
			if got := w.Body.String(); got != tc.want {
				t.Fatalf("body = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLogRecordsResumeInStreamOrder(t *testing.T) {
	const stamp = "2026-12-02T12:00:00.123456789Z"
	logs := logText(stamp + " repeat\n" +
		"2026-12-02T12:00:01Z already printed\n" +
		stamp + " repeat\n" + stamp + " repeat")
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if err := WriteLogRecords(w, r, logs, "tenant", "pod", false, stamp+"/2"); err != nil {
		t.Fatal(err)
	}
	want := "data: {\"pod\":\"pod\",\"line\":\"repeat\",\"cursor\":\"" + stamp + "/3\"}\n\nevent: complete\ndata: {}\n\n"
	if got := w.Body.String(); got != want {
		t.Fatalf("resume body = %q, want %q", got, want)
	}
}

func TestLogRecordsWarnWhenCursorRotated(t *testing.T) {
	for _, stamp := range []string{"2026-12-02T12:00:01Z", "2026-12-02T12:00:02Z"} {
		t.Run(stamp, func(t *testing.T) {
			logs := logText(stamp + " retained\n")
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			if err := WriteLogRecords(w, r, logs, "tenant", "pod", false, "2026-12-02T12:00:00.123456789Z/1"); err != nil {
				t.Fatal(err)
			}
			want := "event: warning\ndata: {\"pod\":\"pod\",\"line\":\"resume position is no longer available\"}\n\n" +
				"data: {\"pod\":\"pod\",\"line\":\"retained\",\"cursor\":\"" + stamp + "/1\"}\n\n" +
				"event: complete\ndata: {}\n\n"
			if got := w.Body.String(); got != want {
				t.Fatalf("rotation body = %q, want %q", got, want)
			}
		})
	}
}

func TestLogRecordsFlushRotatedOverlapBeforeContinuing(t *testing.T) {
	logs := logText("2026-12-02T12:00:00Z older\n" +
		"2026-12-02T12:00:01Z retained\n2026-12-02T12:00:01Z retained\n" +
		"2026-12-02T12:00:02Z next\n")
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if err := WriteLogRecords(w, r, logs, "tenant", "pod", true, "2026-12-02T12:00:00.123456789Z/1"); err != nil {
		t.Fatal(err)
	}
	want := "event: warning\ndata: {\"pod\":\"pod\",\"line\":\"resume position is no longer available\"}\n\n" +
		"data: {\"pod\":\"pod\",\"line\":\"retained\",\"cursor\":\"2026-12-02T12:00:01Z/1\"}\n\n" +
		"data: {\"pod\":\"pod\",\"line\":\"retained\",\"cursor\":\"2026-12-02T12:00:01Z/2\"}\n\n" +
		"data: {\"pod\":\"pod\",\"line\":\"next\",\"cursor\":\"2026-12-02T12:00:02Z/1\"}\n\n" +
		"event: complete\ndata: {}\n\n"
	if got := w.Body.String(); got != want {
		t.Fatalf("rotation body = %q, want %q", got, want)
	}
}

func TestLogRecordsOverlapByteLimit(t *testing.T) {
	const stamp = "2026-12-02T12:00:01Z"
	const cursor = "2026-12-02T12:00:00.123456789Z/1"
	const frame = `{"pod":"pod","line":"","cursor":"2026-12-02T12:00:01Z/1"}` + "\n"
	const limit = 256 << 10
	payload := strings.Repeat("x", limit/2-len(frame))
	record := stamp + " " + payload + "\n"

	t.Run("exact limit still matches anchor", func(t *testing.T) {
		logs := logText(record + record + "2026-12-02T12:00:00.123456789Z anchor\n" + stamp + " after\n")
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if err := WriteLogRecords(w, r, logs, "tenant", "pod", false, cursor); err != nil {
			t.Fatal(err)
		}
		want := "data: {\"pod\":\"pod\",\"line\":\"after\",\"cursor\":\"" + stamp + "/3\"}\n\n" +
			"event: complete\ndata: {}\n\n"
		if got := w.Body.String(); got != want {
			t.Fatalf("response length %d, want %d with only the post-anchor record", len(got), len(want))
		}
	})

	t.Run("overflow warns and streams whole records", func(t *testing.T) {
		logs := logText(record + record + stamp + " overflow\n" + stamp + " after\n")
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if err := WriteLogRecords(w, r, logs, "tenant", "pod", false, cursor); err != nil {
			t.Fatal(err)
		}
		want := "event: warning\ndata: {\"pod\":\"pod\",\"line\":\"resume overlap exceeded 256 KiB, so some log records may be repeated\"}\n\n" +
			"data: {\"pod\":\"pod\",\"line\":\"" + payload + "\",\"cursor\":\"" + stamp + "/1\"}\n\n" +
			"data: {\"pod\":\"pod\",\"line\":\"" + payload + "\",\"cursor\":\"" + stamp + "/2\"}\n\n" +
			"data: {\"pod\":\"pod\",\"line\":\"overflow\",\"cursor\":\"" + stamp + "/3\"}\n\n" +
			"data: {\"pod\":\"pod\",\"line\":\"after\",\"cursor\":\"" + stamp + "/4\"}\n\n" +
			"event: complete\ndata: {}\n\n"
		if got := w.Body.String(); got != want {
			warning, _, _ := strings.Cut(got, "\n\n")
			t.Fatalf("response starts with %q and is %d bytes, want an overflow warning and %d bytes", warning, len(got), len(want))
		}
	})
}
