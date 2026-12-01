package proxy

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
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
)

const DevContainer = "workload"

type Interactive interface {
	Exec(context.Context, string, string, remotecommand.StreamOptions) error
	Forward(context.Context, string, string, int) (string, error)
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
	// Existing single-container pods keep their original container name.
	if len(pod.Spec.Containers) == 1 {
		return pod.Spec.Containers[0].Name, nil
	}
	return DevContainer, nil
}

func (k KubernetesInteractive) Forward(ctx context.Context, ns, pod string, port int) (string, error) {
	transport, upgrader, err := spdy.RoundTripperFor(k.Config)
	if err != nil {
		return "", err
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
		return "", err
	}
	dialer := portforward.NewFallbackDialer(ws, legacy, streamFallback)
	ready := make(chan struct{})
	forwarder, err := portforward.NewOnAddresses(dialer, []string{"127.0.0.1"}, []string{"0:" + strconv.Itoa(port)},
		ctx.Done(), ready, io.Discard, io.Discard)
	if err != nil {
		return "", err
	}
	failed := make(chan error, 1)
	go func() { failed <- forwarder.ForwardPorts() }()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case err := <-failed:
		return "", fmt.Errorf("pod port-forward ended: %w", err)
	case <-ready:
		ports, err := forwarder.GetPorts()
		if err != nil {
			return "", err
		}
		return "127.0.0.1:" + strconv.Itoa(int(ports[0].Local)), nil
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
	ws    *websocket.Conn
	touch func()
}

func (w terminalWriter) Write(p []byte) (int, error) {
	w.touch()
	_ = w.ws.SetWriteDeadline(time.Now().Add(15 * time.Second))
	if err := w.ws.WriteJSON(api.TerminalMessage{Type: "stdout", Data: p}); err != nil {
		return 0, err
	}
	return len(p), nil
}

func ServeTerminal(w http.ResponseWriter, r *http.Request, run func(context.Context, remotecommand.StreamOptions) error, touch func()) {
	serveTerminal(w, r, run, touch, 25*time.Second, 60*time.Second)
}

func serveTerminal(w http.ResponseWriter, r *http.Request, run func(context.Context, remotecommand.StreamOptions) error, touch func(), pingInterval, readTimeout time.Duration) {
	const inputBudget = 1 << 20
	upgrader := websocket.Upgrader{}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetReadLimit(128 << 10)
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
			case data := <-inputFrames:
				queuedBytes.Add(-int64(len(data)))
				if _, err := input.Write(data); err != nil {
					return
				}
			}
		}
	}()
	go func() {
		defer cancel()
		for {
			var msg api.TerminalMessage
			if conn.ReadJSON(&msg) != nil {
				return
			}
			switch msg.Type {
			case "stdin":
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
			case "resize":
				if msg.Width == 0 || msg.Height == 0 {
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
	if err := run(ctx, remotecommand.StreamOptions{Stdin: stdin, Stdout: terminalWriter{ws: conn, touch: touch}, Tty: true, TerminalSizeQueue: resize}); err != nil && ctx.Err() == nil {
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_ = conn.WriteJSON(api.TerminalMessage{Type: "error", Message: "DevPod terminal exited with an error"})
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
