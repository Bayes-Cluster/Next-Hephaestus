package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

const maxAvatarPNG = 256 << 10

func (s server) initMyAvatar(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	return s.initAvatar(w, r, u.TenantID)
}

func (s server) initTenantAvatar(w http.ResponseWriter, r *http.Request, _ api.UserInfo, _ string) error {
	return s.initAvatar(w, r, r.PathValue("id"))
}

func (s server) initAvatar(w http.ResponseWriter, r *http.Request, id string) error {
	var in struct {
		Source string `json:"source"`
		Image  string `json:"image_png_base64"`
	}
	if err := readRequest(w, r, int64(base64.StdEncoding.EncodedLen(maxAvatarPNG)+1024), &in); err != nil {
		return err
	}
	if in.Source != "gravatar" && in.Source != "notionists" {
		return invalid("avatar source must be gravatar or notionists")
	}
	ctx := r.Context()
	t, err := s.db.Tenant(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return denied("NOT_FOUND", "tenant not found")
	}
	if err != nil {
		return err
	}
	if t.AvatarSource != "" && t.AvatarSource != in.Source {
		// The source locks only once a PNG exists: a Gravatar miss left the account unlocked,
		// so any source can still be chosen.
		if _, err := s.db.AvatarPNG(ctx, id); err == nil {
			return denied("CONFLICT", "avatar source is already locked")
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	if t.AvatarGiteaSynced {
		write(w, http.StatusOK, t.AvatarState)
		return nil
	}
	saved, err := s.db.AvatarPNG(ctx, id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if in.Image != "" {
		if _, err := decodeAvatarPNG(in.Image); err != nil {
			return err
		}
	} else if saved == "" {
		if in.Source == "notionists" {
			return invalid("a PNG is required for a Notionists avatar")
		}
		in.Image = fetchGravatarPNG(ctx, t.Email)
	}
	t, err = s.db.FinalizeAvatar(ctx, id, in.Source, in.Image)
	if errors.Is(err, store.ErrAvatarConflict) {
		return denied("CONFLICT", "avatar source is already locked")
	}
	if err != nil {
		return err
	}
	if s.directory != nil && !t.AvatarGiteaSynced {
		err := s.db.SyncAvatar(ctx, id, func(tenant api.AdminTenantInfo, image string) error {
			pngBytes, err := base64.StdEncoding.DecodeString(image)
			if err != nil {
				return err
			}
			return s.directory.SetAvatar(ctx, tenant.Username, pngBytes)
		})
		if err != nil {
			slog.Warn("sync account avatar to Gitea", "tenant", id, "error", err)
		}
		t, err = s.db.Tenant(ctx, id)
		if err != nil {
			return err
		}
	}
	write(w, http.StatusOK, t.AvatarState)
	return nil
}

func validAvatarDimensions(cfg image.Config) bool {
	return cfg.Width >= 1 && cfg.Width <= 512 && cfg.Height >= 1 && cfg.Height <= 512
}

func decodeAvatarPNG(encoded string) ([]byte, error) {
	if len(encoded) > base64.StdEncoding.EncodedLen(maxAvatarPNG) {
		return nil, invalid("avatar PNG exceeds 256 KiB")
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(data) > maxAvatarPNG {
		return nil, invalid("invalid base64 avatar PNG or image exceeds 256 KiB")
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || !validAvatarDimensions(cfg) {
		return nil, invalid("avatar must be a PNG with dimensions between 1 and 512 pixels")
	}
	if _, err := png.Decode(bytes.NewReader(data)); err != nil {
		return nil, invalid("invalid avatar PNG")
	}
	return data, nil
}

func gravatarURL(email string) string {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || strings.Contains(email, "@noreply.") || strings.HasSuffix(email, "@noreply") {
		return ""
	}
	return fmt.Sprintf("https://www.gravatar.com/avatar/%x?d=404&s=256", sha256.Sum256([]byte(email)))
}

func fetchGravatarPNG(ctx context.Context, email string) string {
	url := gravatarURL(email)
	if url == "" {
		return ""
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return ""
	}
	client := http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	res, err := client.Do(r)
	if err != nil {
		return ""
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxAvatarPNG+1))
	if err != nil || len(data) > maxAvatarPNG {
		return ""
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || !validAvatarDimensions(cfg) {
		return ""
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return ""
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil || buf.Len() > maxAvatarPNG {
		return ""
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func (s server) tenantAvatar(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	id := r.PathValue("id")
	if u.TenantID != id && u.Role != "admin" {
		return denied("FORBIDDEN", "avatar belongs to another account")
	}
	encoded, err := s.db.AvatarPNG(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		return denied("NOT_FOUND", "avatar image not found")
	}
	if err != nil {
		return err
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=86400, immutable")
	_, err = w.Write(data)
	return err
}
