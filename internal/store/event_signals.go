package store

import (
	"context"
	"database/sql"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

type eventSignals struct {
	mu          sync.Mutex
	subscribers map[string]map[chan struct{}]struct{}
	pending     map[*sql.Tx]map[string]struct{}
}

func (s *Store) SubscribeEvents(tenantID string) (<-chan struct{}, func()) {
	e := &s.events
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.subscribers == nil {
		e.subscribers = make(map[string]map[chan struct{}]struct{})
	}
	if e.subscribers[tenantID] == nil {
		e.subscribers[tenantID] = make(map[chan struct{}]struct{})
	}
	wake := make(chan struct{}, 1)
	e.subscribers[tenantID][wake] = struct{}{}
	return wake, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		delete(e.subscribers[tenantID], wake)
		if len(e.subscribers[tenantID]) == 0 {
			delete(e.subscribers, tenantID)
		}
	}
}

func (e *eventSignals) queue(tx *sql.Tx, tenantID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.pending == nil {
		e.pending = make(map[*sql.Tx]map[string]struct{})
	}
	if e.pending[tx] == nil {
		e.pending[tx] = make(map[string]struct{})
	}
	e.pending[tx][tenantID] = struct{}{}
}

func (e *eventSignals) finish(tx *sql.Tx, committed bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if committed {
		for tenantID := range e.pending[tx] {
			signalSubscribers(e.subscribers[tenantID])
		}
	}
	delete(e.pending, tx)
}

func signalSubscribers(subscribers map[chan struct{}]struct{}) {
	for wake := range subscribers {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

// ListenEvents runs until the server context is canceled.
func (s *Store) ListenEvents(ctx context.Context, dsn string) {
	if !s.postgres {
		return
	}
	for ctx.Err() == nil {
		if err := s.listenEvents(ctx, dsn); err != nil && ctx.Err() == nil {
			slog.Warn("event listener disconnected", "error", err)
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
		timer.Stop()
	}
}

func (s *Store) listenEvents(ctx context.Context, dsn string) error {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = conn.Close(closeCtx)
	}()
	if _, err := conn.Exec(ctx, "LISTEN heph_platform_events"); err != nil {
		return err
	}
	e := &s.events
	e.mu.Lock()
	for _, subscribers := range e.subscribers {
		signalSubscribers(subscribers)
	}
	e.mu.Unlock()
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		e.mu.Lock()
		signalSubscribers(e.subscribers[n.Payload])
		e.mu.Unlock()
	}
}
