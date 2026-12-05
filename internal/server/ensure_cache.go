package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"golang.org/x/sync/singleflight"
)

const defaultEnsureTTL = 30 * time.Second

// The flight outlives a disconnecting caller so concurrent requests sharing it still get the
// reconciled namespace, while a stuck reconciliation cannot hold the cache forever.
const ensureFlightTimeout = 30 * time.Second

// ensureCache remembers a read request's reconciled tenant namespace. There is no proactive
// invalidation: every mutating request reconciles synchronously and never reads or writes the
// cache, so a mutation can never be served from it, and the TTL only bounds how long a read
// trails a change another replica made. Within the window a warm read also skips
// EnsureTenant's namespace ownership and lifecycle checks, so a namespace that is terminating
// or was recreated under another tenant label still serves reads until the entry expires; the
// next write or the expiry re-ensures.
type ensureCache struct {
	mu      sync.Mutex
	entries map[string]ensureEntry
	refresh singleflight.Group
}

type ensureEntry struct {
	namespace string
	expires   time.Time
}

func (c *ensureCache) lookup(key string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[key]
	if time.Now().Before(entry.expires) {
		return entry.namespace
	}
	delete(c.entries, key)
	return ""
}

func (c *ensureCache) remember(key, namespace string, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= 4096 {
		now := time.Now()
		for k, entry := range c.entries {
			if !now.Before(entry.expires) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= 4096 {
			return
		}
	}
	if c.entries == nil {
		c.entries = make(map[string]ensureEntry)
	}
	c.entries[key] = ensureEntry{namespace: namespace, expires: time.Now().Add(ttl)}
}

// ensureNow reconciles the tenant's namespace, queues, quota and claims synchronously. Every
// mutation takes this path, so a submission always runs against the storage and queues it is
// charged for.
func (s server) ensureNow(ctx context.Context, t api.AdminTenantInfo, name string) (string, error) {
	var groups []api.Group
	if s.db != nil {
		var err error
		if groups, err = s.db.TenantGroups(ctx, t.ID); err != nil {
			return "", err
		}
	}
	ensureQueue := func(ctx context.Context, ns string, g api.Group) error {
		return s.db.WithGroupSubmissionLock(ctx, g.ID, func(ctx context.Context) error {
			group, err := s.db.SelectGroup(ctx, t.ID, g.ID)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			return s.tenants.EnsureGroupQueue(ctx, ns, group)
		})
	}
	return s.tenants.EnsureTenant(ctx, name, groups, ensureQueue)
}

// ensureCached serves a read's namespace from the ensure cache. A hit remembers the namespace
// without repeating the group query, the submission locks and the Kubernetes calls; a miss runs
// one reconciliation per tenant, shared by concurrent requests through a singleflight.
func (s server) ensureCached(ctx context.Context, name string, t api.AdminTenantInfo) (string, error) {
	if ns := s.ensures.lookup(name); ns != "" {
		return ns, nil
	}
	result := s.ensures.refresh.DoChan(name, func() (any, error) {
		return s.ensureFlight(ctx, name, t)
	})
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case res := <-result:
		return res.Val.(string), res.Err
	}
}

// ensureFlight runs the reconciliation for every request sharing the flight and remembers a
// successful result. A panic is recovered here because singleflight re-panics in its own
// goroutine, outside the HTTP handler's recovery, so an unrecovered reconciliation panic would
// take the process down. Nothing is stored on failure and every waiter sees the usual
// unavailable error; the next request retries.
func (s server) ensureFlight(ctx context.Context, name string, t api.AdminTenantInfo) (ns string, err error) {
	defer func() {
		if r := recover(); r != nil {
			ns, err = "", fmt.Errorf("tenant reconciliation panicked: %v", r)
		}
	}()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ensureFlightTimeout)
	defer cancel()
	if ns := s.ensures.lookup(name); ns != "" {
		return ns, nil
	}
	ns, err = s.ensureNow(ctx, t, name)
	if err == nil {
		s.ensures.remember(name, ns, s.ensureTTL)
	}
	return ns, err
}
