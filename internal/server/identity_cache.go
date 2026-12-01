package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"golang.org/x/sync/singleflight"
)

type identityCache struct {
	mu      sync.Mutex
	entries map[string]identityEntry
	refresh singleflight.Group
}

type identityEntry struct {
	id      string
	expires time.Time
}

func (c *identityCache) lookup(key string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[key]
	if time.Now().Before(entry.expires) {
		return entry.id
	}
	delete(c.entries, key)
	return ""
}

func (c *identityCache) remember(key, id string) {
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
		c.entries = make(map[string]identityEntry)
	}
	c.entries[key] = identityEntry{id: id, expires: time.Now().Add(30 * time.Second)}
}

func (s server) identifyBearer(r *http.Request, u api.UserInfo) (api.AdminTenantInfo, error) {
	c := s.identities
	keyBytes, _ := json.Marshal(struct {
		Issuer, Subject, Username, Email string
		EmailVerified                    bool
		Groups                           []string
	}{u.Issuer, u.Subject, u.Username, u.Email, u.EmailVerified, u.Groups})
	key := string(keyBytes)
	read := func(ctx context.Context, id string) (api.AdminTenantInfo, error) {
		t, err := s.db.Tenant(ctx, id)
		if err == nil && (t.Issuer != u.Issuer || t.Subject != u.Subject) {
			return api.AdminTenantInfo{}, sql.ErrNoRows
		}
		return t, err
	}
	if id := c.lookup(key); id != "" {
		t, err := read(r.Context(), id)
		if !errors.Is(err, sql.ErrNoRows) {
			return t, err
		}
	}
	result := c.refresh.DoChan(key, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		defer cancel()
		if id := c.lookup(key); id != "" {
			t, err := read(ctx, id)
			if !errors.Is(err, sql.ErrNoRows) {
				return t.ID, err
			}
		}
		t, err := s.identify(r.WithContext(ctx), u)
		if err == nil {
			c.remember(key, t.ID)
		}
		return t.ID, err
	})
	select {
	case <-r.Context().Done():
		return api.AdminTenantInfo{}, r.Context().Err()
	case res := <-result:
		if res.Err != nil {
			return api.AdminTenantInfo{}, res.Err
		}
		return read(r.Context(), res.Val.(string))
	}
}
