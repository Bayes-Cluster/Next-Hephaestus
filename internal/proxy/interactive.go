package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/gorilla/websocket"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/client-go/transport/spdy"
	utilexec "k8s.io/client-go/util/exec"
)

const DevContainer = "workload"

type Interactive interface {
	Exec(context.Context, string, string, remotecommand.StreamOptions) error
	Forward(context.Context, string, string, int) (string, error)
}

// ForwardDialer exposes port-forwarding with a channel that closes once the tunnel is dead,
// so a caller pooling forwards can rebuild one the moment it breaks.
type ForwardDialer interface {
	DialForward(ctx context.Context, ns, pod string, port int) (address string, dead <-chan struct{}, err error)
}

type NonInteractive interface {
	Run(context.Context, string, string, []string, remotecommand.StreamOptions) error
}

type KubernetesInteractive struct {
	Client kubernetes.Interface
	Config *rest.Config
}

func (k KubernetesInteractive) Exec(ctx context.Context, ns, pod string, opts remotecommand.StreamOptions) error {
	return k.Run(ctx, ns, pod, []string{"/bin/sh", "-i"}, opts)
}

func (k KubernetesInteractive) Run(ctx context.Context, ns, pod string, command []string, opts remotecommand.StreamOptions) error {
	container, err := workloadContainer(ctx, k.Client, ns, pod)
	if err != nil {
		return err
	}
	address := k.Client.CoreV1().RESTClient().Post().Namespace(ns).Resource("pods").Name(pod).SubResource("exec").
		VersionedParams(&core.PodExecOptions{Container: container, Command: command,
			Stdin: opts.Stdin != nil, Stdout: opts.Stdout != nil, Stderr: opts.Stderr != nil, TTY: opts.Tty}, scheme.ParameterCodec).URL()
	executor, err := NewExecExecutor(k.Config, address)
	if err != nil {
		return err
	}
	return executor.StreamWithContext(ctx, opts)
}

func NewExecExecutor(config *rest.Config, address *url.URL) (remotecommand.Executor, error) {
	ws, err := remotecommand.NewWebSocketExecutor(config, http.MethodGet, address.String())
	if err != nil {
		return nil, err
	}
	legacy, err := remotecommand.NewSPDYExecutor(config, http.MethodPost, address)
	if err != nil {
		return nil, err
	}
	return remotecommand.NewFallbackExecutor(ws, legacy, streamFallback)
}

func streamFallback(err error) bool {
	return httpstream.IsUpgradeFailure(err) || httpstream.IsHTTPSProxyError(err)
}

func workloadContainer(ctx context.Context, client kubernetes.Interface, ns, name string) (string, error) {
	pod, err := client.CoreV1().Pods(ns).Get(ctx, name, meta.GetOptions{})
	if err != nil {
		return "", err
	}
	return workloadContainerName(pod), nil
}

func workloadContainerName(pod *core.Pod) string {
	// Existing single-container pods keep their original container name.
	if len(pod.Spec.Containers) == 1 {
		return pod.Spec.Containers[0].Name
	}
	return DevContainer
}

func (k KubernetesInteractive) Forward(ctx context.Context, ns, pod string, port int) (string, error) {
	address, _, err := k.DialForward(ctx, ns, pod, port)
	return address, err
}

func (k KubernetesInteractive) DialForward(ctx context.Context, ns, pod string, port int) (string, <-chan struct{}, error) {
	transport, upgrader, err := spdy.RoundTripperFor(k.Config)
	if err != nil {
		return "", nil, err
	}
	address := k.Client.CoreV1().RESTClient().Post().Namespace(ns).Resource("pods").Name(pod).SubResource("portforward").URL()
	// Set a finite upgrade deadline. The context owns the forwarded connection.
	legacy := spdy.NewDialer(upgrader, &http.Client{Transport: transport, Timeout: 15 * time.Second}, http.MethodPost, address)
	cfg := rest.CopyConfig(k.Config)
	cfg.Wrap(func(next http.RoundTripper) http.RoundTripper {
		return forwardHandshake{ctx: ctx, next: next}
	})
	ws, err := portforward.NewSPDYOverWebsocketDialer(address, cfg)
	if err != nil {
		return "", nil, err
	}
	dialer := portforward.NewFallbackDialer(ws, legacy, streamFallback)
	ready := make(chan struct{})
	forwarder, err := portforward.NewOnAddresses(dialer, []string{"127.0.0.1"}, []string{"0:" + strconv.Itoa(port)},
		ctx.Done(), ready, io.Discard, io.Discard)
	if err != nil {
		return "", nil, err
	}
	failed := make(chan error, 1)
	go func() { failed <- forwarder.ForwardPorts() }()
	select {
	case <-ctx.Done():
		return "", nil, ctx.Err()
	case err := <-failed:
		return "", nil, fmt.Errorf("pod port-forward ended: %w", err)
	case <-ready:
		ports, err := forwarder.GetPorts()
		if err != nil {
			return "", nil, err
		}
		dead := make(chan struct{})
		go func() {
			<-failed
			close(dead)
		}()
		return "127.0.0.1:" + strconv.Itoa(int(ports[0].Local)), dead, nil
	}
}

type forwardHandshake struct {
	ctx  context.Context
	next http.RoundTripper
}

func (h forwardHandshake) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(h.ctx, 15*time.Second)
	defer cancel()
	return h.next.RoundTrip(req.WithContext(ctx))
}

type sizes struct {
	ctx    context.Context
	values chan remotecommand.TerminalSize
}

func (s sizes) Next() *remotecommand.TerminalSize {
	select {
	case <-s.ctx.Done():
		return nil
	case v := <-s.values:
		return &v
	}
}

type terminalWriter struct {
	ws     *websocket.Conn
	touch  func()
	mu     *sync.Mutex
	stream string
}

func (w terminalWriter) Write(p []byte) (int, error) {
	w.touch()
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.ws.SetWriteDeadline(time.Now().Add(15 * time.Second))
	if err := w.ws.WriteJSON(api.TerminalMessage{Type: w.stream, Data: p}); err != nil {
		return 0, err
	}
	return len(p), nil
}

func ServeTerminal(w http.ResponseWriter, r *http.Request, run func(context.Context, remotecommand.StreamOptions) error, touch func()) {
	serveTerminal(w, r, run, touch, 25*time.Second, 60*time.Second, nil)
}

func ServeExec(w http.ResponseWriter, r *http.Request, run func(context.Context, api.TerminalStart, remotecommand.StreamOptions) error, touch func()) {
	var start api.TerminalStart
	serveTerminal(w, r, func(ctx context.Context, opts remotecommand.StreamOptions) error {
		return run(ctx, start, opts)
	}, touch, 25*time.Second, 60*time.Second, &start)
}

func serveTerminal(w http.ResponseWriter, r *http.Request, run func(context.Context, remotecommand.StreamOptions) error, touch func(), pingInterval, readTimeout time.Duration, start *api.TerminalStart) {
	const inputBudget = 1 << 20
	upgrader := websocket.Upgrader{}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetReadLimit(128 << 10)
	attachStdin, tty := true, true
	if start != nil {
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		kind, payload, err := conn.ReadMessage()
		if err != nil || kind != websocket.TextMessage || json.Unmarshal(payload, start) != nil || start.Type != "start" {
			_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			_ = conn.WriteJSON(api.TerminalMessage{Type: "error", Message: "invalid DevPod exec start frame"})
			return
		}
		attachStdin, tty = start.Stdin, start.TTY
	}
	if err := conn.SetReadDeadline(time.Now().Add(readTimeout)); err != nil {
		return
	}
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(readTimeout))
	})
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stdin, input := io.Pipe()
	defer stdin.Close()
	defer input.Close()
	stop := context.AfterFunc(ctx, func() {
		_ = conn.Close()
		_ = stdin.Close()
	})
	defer stop()
	resize := sizes{ctx: ctx, values: make(chan remotecommand.TerminalSize, 1)}
	inputFrames := make(chan []byte, 128)
	var queuedBytes atomic.Int64
	go func() {
		ticker := time.NewTicker(pingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)); err != nil {
					cancel()
					return
				}
			}
		}
	}()
	go func() {
		defer input.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case data, ok := <-inputFrames:
				if !ok {
					return
				}
				queuedBytes.Add(-int64(len(data)))
				if _, err := input.Write(data); err != nil {
					return
				}
			}
		}
	}()
	go func() {
		defer cancel()
		inputOpen := attachStdin
		for {
			var msg api.TerminalMessage
			if conn.ReadJSON(&msg) != nil {
				return
			}
			switch msg.Type {
			case "stdin":
				if !inputOpen {
					return
				}
				if len(msg.Data) == 0 {
					continue
				}
				touch()
				// Keep reading control frames while the remote PTY is blocked.
				// This goroutine is the sole producer, so capacity can only increase.
				if len(inputFrames) == cap(inputFrames) || queuedBytes.Load()+int64(len(msg.Data)) > inputBudget {
					_ = conn.WriteControl(websocket.CloseMessage,
						websocket.FormatCloseMessage(websocket.CloseTryAgainLater, "terminal input buffer full"),
						time.Now().Add(time.Second))
					return
				}
				queuedBytes.Add(int64(len(msg.Data)))
				inputFrames <- msg.Data
			case "stdin-eof":
				if !inputOpen {
					return
				}
				inputOpen = false
				close(inputFrames)
			case "resize":
				if !tty || msg.Width == 0 || msg.Height == 0 {
					return
				}
				touch()
				// The most recent dimensions are sufficient when the remote PTY is busy.
				select {
				case <-resize.values:
				default:
				}
				resize.values <- remotecommand.TerminalSize{Width: msg.Width, Height: msg.Height}
			default:
				return
			}
		}
	}()
	var mu sync.Mutex
	opts := remotecommand.StreamOptions{Stdout: terminalWriter{ws: conn, touch: touch, mu: &mu, stream: "stdout"}, Tty: tty}
	if attachStdin {
		opts.Stdin = stdin
	}
	if tty {
		opts.TerminalSizeQueue = resize
	} else {
		opts.Stderr = terminalWriter{ws: conn, touch: touch, mu: &mu, stream: "stderr"}
	}
	err = run(ctx, opts)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		message := "DevPod terminal exited with an error"
		frame := api.TerminalMessage{Type: "error", Message: message}
		var exit utilexec.ExitError
		var detail api.Error
		if errors.As(err, &exit) {
			code := exit.ExitStatus()
			frame.ExitCode = &code
			frame.Message = fmt.Sprintf("DevPod command exited with status %d", code)
		} else if errors.As(err, &detail) {
			frame.Message = detail.Message
		}
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_ = conn.WriteJSON(frame)
	} else if start != nil {
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_ = conn.WriteJSON(api.TerminalMessage{Type: "done"})
	}
	_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
}

// ProxyLocation maps redirects within a proxied application back onto its
// public path. Relative URLs work against the browser's current URL.
func ProxyLocation(resp *http.Response, prefix string, hosts ...string) {
	target, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || target.User != nil || (target.Host != "" && !slices.Contains(hosts, target.Host)) ||
		(target.Host == "" && !hasAbsolutePath(target)) {
		return
	}
	if target.Scheme != "" && target.Scheme != "http" && target.Scheme != "https" {
		return
	}
	target.Scheme, target.Host = "", ""
	if target.Path == "" {
		target.Path = "/"
	}
	escaped := target.EscapedPath()
	target.Path = prefix + target.Path
	target.RawPath = prefix + escaped
	resp.Header.Set("Location", target.String())
}

func hasAbsolutePath(u *url.URL) bool { return len(u.Path) > 0 && u.Path[0] == '/' }
