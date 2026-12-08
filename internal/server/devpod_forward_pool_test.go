package server

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// scriptedDialer hands out a fresh address per dial and records the tunnels for tests to
// break from the outside.
type scriptedDialer struct {
	mu        sync.Mutex
	dials     int
	addresses []string
	deads     []chan struct{}
	ctxs      []context.Context
	err       error
	override  string // when set, handed out instead of a synthetic address
}

func (d *scriptedDialer) DialForward(ctx context.Context, _, _ string, _ int) (string, <-chan struct{}, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.dials++
	dead := make(chan struct{})
	d.deads = append(d.deads, dead)
	d.ctxs = append(d.ctxs, ctx)
	address := d.override
	if address == "" {
		address = fmt.Sprintf("127.0.0.1:%d", 20000+d.dials)
	}
	d.addresses = append(d.addresses, address)
	return address, dead, d.err
}

func (d *scriptedDialer) dialCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.dials
}

func noopTouch(context.Context) error { return nil }

// TestForwardPoolSharesTunnel pins the pooling contract: one tunnel per (namespace, pod,
// port) shared by concurrent acquires, rebuilt after the tunnel dies, and collected when
// idle.
func TestForwardPoolSharesTunnel(t *testing.T) {
	ctx := context.Background()
	dialer := &scriptedDialer{}
	pool := newForwardPool(dialer)
	pool.idleTTL = time.Minute

	// Two acquires of one tunnel share the address and dial once.
	first, transport1, release1, err := pool.acquire(ctx, "u-alice", "dev", 8888, noopTouch)
	if err != nil {
		t.Fatal(err)
	}
	second, transport2, release2, err := pool.acquire(ctx, "u-alice", "dev", 8888, noopTouch)
	if err != nil {
		t.Fatal(err)
	}
	if first != second || transport1 != transport2 {
		t.Fatalf("acquires = %q/%q, want one shared tunnel", first, second)
	}
	if dialer.dialCount() != 1 {
		t.Fatalf("dial count = %d, want 1", dialer.dialCount())
	}
	// A different port dials its own tunnel.
	other, _, releaseOther, err := pool.acquire(ctx, "u-alice", "dev", 6006, noopTouch)
	if err != nil {
		t.Fatal(err)
	}
	if other == first {
		t.Fatal("a second port shared the first tunnel")
	}
	if dialer.dialCount() != 2 {
		t.Fatalf("dial count = %d, want 2", dialer.dialCount())
	}
	release1()
	release2()
	releaseOther()

	// In-flight tunnels survive the sweep.
	pool.sweep()
	if dialer.dialCount() != 2 {
		t.Fatalf("sweep re-dialed an in-flight pool: %d", dialer.dialCount())
	}

	// A dead tunnel is evicted and the next acquire rebuilds.
	close(dialer.deads[0])
	deadline := time.Now().Add(time.Second)
	for {
		pool.mu.Lock()
		_, present := pool.entries["u-alice/dev/8888"]
		pool.mu.Unlock()
		if !present {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the death watcher never evicted the broken tunnel")
		}
		time.Sleep(time.Millisecond)
	}
	third, _, release3, err := pool.acquire(ctx, "u-alice", "dev", 8888, noopTouch)
	if err != nil {
		t.Fatal(err)
	}
	if third == first {
		t.Fatal("a dead tunnel was handed out again")
	}
	if dialer.dialCount() != 3 {
		t.Fatalf("dial count = %d, want 3 after death", dialer.dialCount())
	}
	release3()

	// An idle tunnel is collected, and the next acquire dials again.
	pool.idleTTL = time.Nanosecond
	time.Sleep(2 * time.Millisecond)
	pool.sweep()
	if len(pool.entries) != 0 {
		t.Fatalf("sweep kept %d idle tunnels", len(pool.entries))
	}
	if _, _, release4, err := pool.acquire(ctx, "u-alice", "dev", 8888, noopTouch); err != nil {
		t.Fatal(err)
	} else {
		release4()
	}
	if dialer.dialCount() != 4 {
		t.Fatalf("dial count = %d, want 4 after idle eviction", dialer.dialCount())
	}

	// A dial failure surfaces and caches nothing.
	dialer.err = fmt.Errorf("apiserver unavailable")
	if _, _, _, err := pool.acquire(ctx, "u-alice", "dev", 9999, noopTouch); err == nil {
		t.Fatal("dial failure was not reported")
	}
	if _, cached := pool.entries["u-alice/dev/9999"]; cached {
		t.Fatal("failed dial cached an entry")
	}
}

// TestForwardPoolConcurrentAcquire runs concurrent acquires through the dial race: every
// caller ends on the same installed tunnel and every dial but the installed one is closed.
func TestForwardPoolConcurrentAcquire(t *testing.T) {
	ctx := context.Background()
	dialer := &scriptedDialer{}
	pool := newForwardPool(dialer)
	const callers = 8
	addresses := make([]string, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			address, _, release, err := pool.acquire(ctx, "u-alice", "dev", 8888, noopTouch)
			if err != nil {
				t.Error(err)
				return
			}
			addresses[i] = address
			release()
		}()
	}
	wg.Wait()
	for i, address := range addresses {
		if address != addresses[0] || address == "" {
			t.Fatalf("caller %d = %q, want the shared %q", i, address, addresses[0])
		}
	}
	if pool.entries["u-alice/dev/8888"].inflight != 0 {
		t.Fatalf("inflight = %d after all releases", pool.entries["u-alice/dev/8888"].inflight)
	}
}

// TestForwardPoolThrottlesActivity pins the data-path contract: the tunnel's touch runs at
// most once per activity window no matter how many socket chunks carry traffic, and an idle
// tunnel never touches at all.
func TestForwardPoolThrottlesActivity(t *testing.T) {
	ctx := context.Background()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	dialer := &scriptedDialer{override: listener.Addr().String()}
	pool := newForwardPool(dialer)
	pool.idleTTL = time.Minute
	pool.activityWindow = 25 * time.Millisecond
	var touches atomic.Int64
	_, transport, release, err := pool.acquire(ctx, "u-alice", "dev", 8888, func(context.Context) error {
		touches.Add(1)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := transport.(*http.Transport).DialContext(ctx, "tcp", "")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		if _, err := conn.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	got := touches.Load()
	if got == 0 {
		t.Fatal("carrying traffic never touched the DevPod")
	}
	if got >= 50 {
		t.Fatalf("activity touch ran %d times for 100 writes, the throttle failed", got)
	}
	before := touches.Load()
	time.Sleep(75 * time.Millisecond)
	if touches.Load() != before {
		t.Fatal("an idle tunnel touched the DevPod")
	}
	release()
}

// TestForwardPoolCloseCancelsTunnels pins the shutdown contract: run's context ending
// cancels every pooled tunnel's dial context and empties the pool.
func TestForwardPoolCloseCancelsTunnels(t *testing.T) {
	ctx := context.Background()
	dialer := &scriptedDialer{}
	pool := newForwardPool(dialer)
	sweepCtx, cancelSweep := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		pool.run(sweepCtx, time.Minute)
		close(done)
	}()
	if _, _, release, err := pool.acquire(ctx, "u-alice", "dev", 8888, noopTouch); err != nil {
		t.Fatal(err)
	} else {
		release()
	}
	cancelSweep()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("run did not stop after its context ended")
	}
	if len(pool.entries) != 0 {
		t.Fatalf("close left %d tunnels pooled", len(pool.entries))
	}
	dialer.mu.Lock()
	dialCtx := dialer.ctxs[0]
	dialer.mu.Unlock()
	if dialCtx.Err() == nil {
		t.Fatal("the tunnel's dial context survived shutdown")
	}
}
