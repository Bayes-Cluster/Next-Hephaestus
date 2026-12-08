package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (s server) registerPlatform(mux *routes) {
	protect := func(level access, next handler) http.HandlerFunc {
		return s.protect(level, func(w http.ResponseWriter, r *http.Request, u api.UserInfo, token string) error {
			if s.db == nil {
				return denied("UNAVAILABLE", "persistent storage is unavailable")
			}
			return next(w, r, u, token)
		})
	}
	mux.HandleFunc("GET /api/v1/admin/catalog", protect(accessAdmin, s.catalog))
	mux.HandleFunc("GET /api/v1/admin/images", protect(accessAdmin, s.catalog))
	mux.HandleFunc("GET /api/v1/admin/flavors", protect(accessAdmin, s.catalog))
	for _, operation := range []struct{ method, suffix string }{{"POST", ""}, {"PUT", "/{name}"}, {"DELETE", "/{name}"}} {
		mux.HandleFunc(operation.method+" /api/v1/admin/images"+operation.suffix, protect(accessAdmin, s.mutateImage))
		mux.HandleFunc(operation.method+" /api/v1/admin/flavors"+operation.suffix, protect(accessAdmin, s.mutateFlavor))
	}
	mux.HandleFunc("GET /api/v1/admin/billing/rates", protect(accessAdmin, s.rateHistory))
	mux.HandleFunc("PUT /api/v1/admin/billing/rates", protect(accessAdmin, s.updateRates))
	mux.HandleFunc("GET /api/v1/events", protect(accessPending, s.events))
	mux.HandleFunc("GET /api/v1/events/stream", protect(accessPending, s.streamEvents))
}

func (s server) catalog(w http.ResponseWriter, r *http.Request, _ api.UserInfo, _ string) error {
	catalog, err := s.db.Catalog(r.Context())
	if err != nil {
		return err
	}
	switch r.URL.Path {
	case "/api/v1/admin/images":
		write(w, http.StatusOK, catalog.Images)
	case "/api/v1/admin/flavors":
		write(w, http.StatusOK, catalog.Flavors)
	default:
		write(w, http.StatusOK, catalog)
	}
	return nil
}

func catalogOperation(r *http.Request) string {
	switch r.Method {
	case http.MethodPost:
		return "create"
	case http.MethodPut:
		return "update"
	default:
		return "delete"
	}
}

func catalogName(r *http.Request, name string) (string, error) {
	if target := r.PathValue("name"); target != "" {
		if name != "" && name != target {
			return "", invalid("name must match the catalog resource")
		}
		name = target
	}
	if !config.IsLabel(name) {
		return "", invalid("name must be an RFC 1123 label")
	}
	return name, nil
}

func catalogResponse(w http.ResponseWriter, r *http.Request, value any) {
	switch r.Method {
	case http.MethodPost:
		write(w, http.StatusCreated, value)
	case http.MethodPut:
		write(w, http.StatusOK, value)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s server) mutateImage(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var image config.Image
	if r.Method != http.MethodDelete {
		if err := readRequest(w, r, 64<<10, &image); err != nil {
			return err
		}
	}
	name, err := catalogName(r, image.Name)
	if err != nil {
		return err
	}
	image.Name = name
	if r.Method != http.MethodDelete {
		if err := config.ValidateImage(image); err != nil {
			return invalid(err.Error())
		}
	}
	if err := s.db.MutateImage(r.Context(), image, catalogOperation(r), u.Username); err != nil {
		return err
	}
	catalogResponse(w, r, image)
	return nil
}

func (s server) mutateFlavor(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var flavor api.FlavorInfo
	if r.Method != http.MethodDelete {
		if err := readRequest(w, r, 64<<10, &flavor); err != nil {
			return err
		}
	}
	name, err := catalogName(r, flavor.Name)
	if err != nil {
		return err
	}
	flavor.Name = name
	if r.Method != http.MethodDelete {
		if flavor.HourlyRateMicros != nil && *flavor.HourlyRateMicros > api.MaxRateMicros {
			return invalid(fmt.Sprintf("hourly_rate_micros must be at most %d", api.MaxRateMicros))
		}
		if err := config.ValidateFlavor(flavor); err != nil {
			return invalid(err.Error())
		}
	}
	if err := s.db.MutateFlavor(r.Context(), flavor, catalogOperation(r), u.Username, s.yamlRates().RateCard); err != nil {
		return err
	}
	catalogResponse(w, r, flavor)
	return nil
}

func (s server) yamlRates() api.RateCardVersion {
	card := api.RateCardVersion{RateCard: api.RateCard{Currency: s.currency(), UnitRates: s.cfg.Billing.RateCard}, FlavorRates: map[string]*int64{}}
	for _, f := range s.cfg.Flavors {
		card.FlavorRates[f.Name] = f.HourlyRateMicros
	}
	return card
}

func (s server) activeRates(ctx context.Context) (api.RateCardVersion, error) {
	active, err := s.db.RateVersion(ctx, 0)
	if errors.Is(err, sql.ErrNoRows) {
		return s.yamlRates(), nil
	}
	return active, err
}

func (s server) rateHistory(w http.ResponseWriter, r *http.Request, _ api.UserInfo, _ string) error {
	history, err := s.db.RateHistory(r.Context())
	if err != nil {
		return err
	}
	current := s.yamlRates()
	if len(history) > 0 {
		current = history[0]
	}
	write(w, http.StatusOK, map[string]any{"current": current, "history": history})
	return nil
}

func (s server) updateRates(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var v api.RateCard
	if err := readRequest(w, r, 64<<10, &v); err != nil {
		return err
	}
	if len(v.Currency) != 3 || strings.IndexFunc(v.Currency, func(r rune) bool { return r < 'A' || r > 'Z' }) >= 0 {
		return invalid("currency must be a three-letter uppercase code")
	}
	// A larger rate is still an int64, but the console would round it before it came back.
	if !v.UnitRates.WithinRange() {
		return invalid(fmt.Sprintf("rates must be between 0 and %d micros, the largest amount the console keeps exact", api.MaxRateMicros))
	}
	next, err := s.db.UpdateRates(r.Context(), v, u.Username)
	if err != nil {
		return err
	}
	write(w, http.StatusOK, next)
	return nil
}

func eventCursor(value string) (int64, error) {
	if value == "" {
		return 0, nil
	}
	cursor, err := strconv.ParseInt(value, 10, 64)
	if err != nil || cursor < 0 {
		return 0, invalid("event cursor must be a non-negative integer")
	}
	return cursor, nil
}

func (s server) events(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	after, err := eventCursor(r.URL.Query().Get("after"))
	if err != nil {
		return err
	}
	limit := 100
	if value := r.URL.Query().Get("limit"); value != "" {
		limit, err = strconv.Atoi(value)
		if err != nil || limit < 1 || limit > 500 {
			return invalid("limit must be between 1 and 500")
		}
	}
	out, err := s.doEvents(r.Context(), u, after, limit)
	return storageResult(w, http.StatusOK, out, err)
}

func (s server) doEvents(ctx context.Context, u api.UserInfo, after int64, limit int) ([]api.PlatformEvent, error) {
	events, err := s.db.Events(ctx, u.TenantID, after, limit)
	if err != nil {
		return *new([]api.PlatformEvent), err
	}
	return events, nil
}

func (s server) streamEvents(w http.ResponseWriter, r *http.Request, u api.UserInfo, token string) error {
	query := r.URL.Query()
	value := r.Header.Get("Last-Event-ID")
	if value == "" {
		value = query.Get("after")
	}
	liveTail := value == "" && query.Get("tail") == "1"
	after, err := eventCursor(value)
	if err != nil {
		return err
	}
	const batchSize = 100
	r, release := s.streamRequest(r)
	defer release()
	ctx := r.Context()
	checkAccess := func() error {
		var status string
		if token != "" {
			if _, _, err := s.auth.Authenticate(r); err != nil {
				return denied("UNAUTHENTICATED", "valid bearer token required")
			}
			t, err := s.db.Tenant(ctx, u.TenantID)
			if err != nil {
				return denied("UNAVAILABLE", "tenant is unavailable")
			}
			status = t.Status
		} else {
			cookie, err := r.Cookie(auth.SessionCookie)
			if err != nil {
				return denied("UNAUTHENTICATED", "valid session required")
			}
			t, _, err := s.db.Session(ctx, cookie.Value)
			if err != nil || t.ID != u.TenantID {
				return denied("UNAUTHENTICATED", "valid session required")
			}
			status = t.Status
		}
		if status == "suspended" {
			return denied("TENANT_SUSPENDED", "tenant is suspended")
		}
		return nil
	}
	if err := checkAccess(); err != nil {
		return err
	}
	wake, unsubscribe := s.db.SubscribeEvents(u.TenantID)
	defer unsubscribe()
	if liveTail {
		// Subscribe before taking the cursor snapshot so later commits wake the stream.
		after, err = s.db.LatestEventID(ctx, u.TenantID)
		if err != nil {
			return err
		}
	}
	events, err := s.db.Events(ctx, u.TenantID, after, batchSize)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	defer controller.SetWriteDeadline(time.Time{})
	if liveTail {
		_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
		// An ID-only frame seeds browser reconnects without dispatching a platform event.
		if _, err := fmt.Fprintf(w, "id: %d\n\n", after); err != nil {
			return nil
		}
	}
	poll := time.NewTicker(30 * time.Second)
	defer poll.Stop()
	access := time.NewTicker(time.Second)
	defer access.Stop()
	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()
	for {
		_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
		for _, event := range events {
			raw, err := json.Marshal(event)
			if err != nil {
				return nil
			}
			if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", event.ID, event.Kind, raw); err != nil {
				return nil
			}
			after = event.ID
		}
		if err := controller.Flush(); err != nil {
			return nil
		}
		_ = controller.SetWriteDeadline(time.Time{})
		for len(events) < batchSize {
			select {
			case <-ctx.Done():
				return nil
			case <-access.C:
				if err := checkAccess(); err != nil {
					return nil
				}
				continue
			case <-keepalive.C:
				_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil || controller.Flush() != nil {
					return nil
				}
				_ = controller.SetWriteDeadline(time.Time{})
				continue
			case <-wake:
			case <-poll.C:
			}
			break
		}
		if err := checkAccess(); err != nil {
			return nil
		}
		events, err = s.db.Events(ctx, u.TenantID, after, batchSize)
		if err != nil {
			return nil // Headers were sent; reconnecting clients resume using the last ID.
		}
	}
}
