package server

import (
	"context"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/proxy"
)

const (
	// forwardIdleTTL closes a pooled DevPod tunnel after this much inactivity; an idle
	// tunnel holds an apiserver connection and would pin nothing else.
	forwardIdleTTL = 5 * time.Minute
	// forwardSweepInterval is how often idle tunnels are collected.
	forwardSweepInterval = time.Minute
	// forwardActivityWindow throttles the tunnel's DevPod activity touch to one per window
	// under traffic, the same rate the per-request path used through activity().
	forwardActivityWindow = 10 * time.Second
)

// forwardPool keeps one port-forward tunnel per (namespace, pod, port) and shares it across
// requests. A page of static resources used to dial and tear down one SPDY-over-WebSocket
// tunnel through kube-apiserver per request; sharing the tunnel keeps the apiserver load to
// one channel per DevPod port. A tunnel whose pod died closes its dead channel, so the next
// acquire rebuilds; the sweep collects tunnels idle past the TTL.
type forwardPool struct {
	dialer         proxy.ForwardDialer
	idleTTL        time.Duration
	activityWindow time.Duration
	mu             sync.Mutex
	entries        map[string]*forwardEntry
}

type forwardEntry struct {
	address   string
	dead      <-chan struct{}
	cancel    context.CancelFunc
	transport *http.Transport
	inflight  int
	lastUsed  time.Time
}

func newForwardPool(dialer proxy.ForwardDialer) *forwardPool {
	return &forwardPool{dialer: dialer, idleTTL: forwardIdleTTL, activityWindow: forwardActivityWindow,
		entries: make(map[string]*forwardEntry)}
}

func (p *forwardPool) finished(e *forwardEntry) bool {
	select {
	case <-e.dead:
		return true
	default:
		return false
	}
}

// acquire returns a live local address with its shared transport. release must run when the
// request ends; the creating request's touch keeps the DevPod's activity fresh for as long
// as its connections carry traffic.
func (p *forwardPool) acquire(ctx context.Context, ns, pod string, port int, touch func(context.Context) error) (string, http.RoundTripper, func(), error) {
	key := ns + "/" + pod + "/" + strconv.Itoa(port)
	now := time.Now()
	p.mu.Lock()
	if e, ok := p.entries[key]; ok && !p.finished(e) {
		e.inflight++
		e.lastUsed = now
		p.mu.Unlock()
		return e.address, e.transport, func() { p.release(e) }, nil
	}
	if e, ok := p.entries[key]; ok {
		p.evictLocked(key, e)
	}
	p.mu.Unlock()
	// The tunnel outlives the request that created it, so it hangs off a detached context.
	dialCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	address, dead, err := p.dialer.DialForward(dialCtx, ns, pod, port)
	if err != nil {
		cancel()
		return "", nil, nil, err
	}
	// Only connections that actually carry traffic count as activity, throttled to one
	// touch per window: an unthrottled touch on every socket chunk would put a Deployment
	// read on the data path. An idle tunnel never touches, so an idle DevPod can sleep.
	var bumpMu sync.Mutex
	var bumpNext time.Time
	window := p.activityWindow
	bump := func() {
		bumpMu.Lock()
		if !bumpNext.IsZero() && time.Now().Before(bumpNext) {
			bumpMu.Unlock()
			return
		}
		bumpNext = time.Now().Add(window)
		bumpMu.Unlock()
		timeout, cancel := context.WithTimeout(dialCtx, 2*time.Second)
		defer cancel()
		_ = touch(timeout)
	}
	transport := &http.Transport{ResponseHeaderTimeout: 30 * time.Second, IdleConnTimeout: 90 * time.Second,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", address)
			if err != nil {
				return nil, err
			}
			return activityConn{Conn: conn, touch: bump}, nil
		}}
	e := &forwardEntry{address: address, dead: dead, cancel: cancel, transport: transport, inflight: 1, lastUsed: now}
	p.mu.Lock()
	if other, ok := p.entries[key]; ok && !p.finished(other) {
		// A concurrent request won the dial race: discard our tunnel and share theirs.
		other.inflight++
		other.lastUsed = now
		winner := other
		p.mu.Unlock()
		cancel()
		transport.CloseIdleConnections()
		return winner.address, winner.transport, func() { p.release(winner) }, nil
	}
	p.entries[key] = e
	p.mu.Unlock()
	go func() {
		<-dead
		p.mu.Lock()
		if p.entries[key] == e {
			p.evictLocked(key, e)
		}
		p.mu.Unlock()
	}()
	return e.address, e.transport, func() { p.release(e) }, nil
}

func (p *forwardPool) release(e *forwardEntry) {
	p.mu.Lock()
	e.inflight--
	e.lastUsed = time.Now()
	p.mu.Unlock()
}

// evictLocked removes and closes an entry. The caller holds p.mu.
func (p *forwardPool) evictLocked(key string, e *forwardEntry) {
	delete(p.entries, key)
	e.cancel()
	e.transport.CloseIdleConnections()
}

// sweep closes every tunnel that is idle past the TTL and every dead tunnel still listed.
func (p *forwardPool) sweep() {
	cutoff := time.Now().Add(-p.idleTTL)
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, e := range p.entries {
		if e.inflight > 0 {
			continue
		}
		if p.finished(e) || e.lastUsed.Before(cutoff) {
			p.evictLocked(key, e)
		}
	}
}

// run sweeps on an interval until ctx ends, then cancels every tunnel so a shutdown leaves
// no detached dial contexts behind.
func (p *forwardPool) run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			p.close()
			return
		case <-ticker.C:
			p.sweep()
		}
	}
}

// close cancels every pooled tunnel.
func (p *forwardPool) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, e := range p.entries {
		p.evictLocked(key, e)
	}
}
