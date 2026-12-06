package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/k8s"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/google/uuid"
)

func (s server) startArtifactUpload(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	if err := s.requireStoragePool(); err != nil {
		return err
	}
	client, err := s.platform(u)
	if err != nil {
		return err
	}
	var req struct {
		Version int    `json:"version"`
		Group   string `json:"group"`
		Size    int64  `json:"size"`
	}
	if err := readRequest(w, r, 16<<10, &req); err != nil {
		return err
	}
	// A browser upload uses a single S3 PUT.
	if req.Size <= 0 || req.Size > 5<<30 {
		return invalid("archive size must be between 1 byte and 5 GiB")
	}
	_, err = submitGroup(r.Context(), s, u, req.Group, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, func() error {
			id := r.PathValue("id")
			v, err := s.db.PrivateArtifactVersion(ctx, u.TenantID, id, req.Version)
			if err != nil {
				return err
			}
			group := config.Group(ctx).ID
			if owner, ok := strings.CutPrefix(v.Owner, "group/"); ok && owner != group {
				return denied("NOT_FOUND", "artifact is unavailable in the selected group")
			}
			upload := store.ArtifactUpload{ID: uuid.NewString(), VersionID: v.ID, TenantID: u.TenantID, Group: group, Size: req.Size}
			transfer, err := client.PresignArtifactUpload(ctx, u.TenantID, upload.ID, upload.Size)
			if err != nil {
				return err
			}
			upload.Expires = transfer.ExpiresAt.Unix()
			if err := s.db.StartArtifactUpload(ctx, id, upload); err != nil {
				return err
			}
			w.Header().Set("Cache-Control", "no-store")
			write(w, http.StatusCreated, struct {
				api.PresignedTransfer
				ID string `json:"id"`
			}{transfer, upload.ID})
			return nil
		}()
	})
	return err
}

func (s server) retryArchiveRecovery(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	var req struct {
		Version int    `json:"version"`
		Group   string `json:"group"`
	}
	if err := readRequest(w, r, 16<<10, &req); err != nil {
		return err
	}
	ctx, err := s.withGroup(r.Context(), u, req.Group)
	if err != nil {
		return err
	}
	v, err := s.db.PrivateArtifactVersion(ctx, u.TenantID, r.PathValue("id"), req.Version)
	if err != nil {
		return err
	}
	return storageResult(w, http.StatusNoContent, nil, s.db.ResumeArchiveRecovery(ctx, u.TenantID, config.Group(ctx).ID, v.ID))
}

func (s server) confirmArtifactUpload(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	client, err := s.platform(u)
	if err != nil {
		return err
	}
	id := r.PathValue("id")
	upload, err := s.db.ArtifactUpload(r.Context(), r.PathValue("upload"), u.TenantID, id)
	if err != nil {
		return err
	}
	if !upload.Confirmed && upload.Expires <= time.Now().Unix() {
		return denied("UPLOAD_EXPIRED", "Upload expired. Upload the archive again.")
	}
	_, err = submitGroup(r.Context(), s, u, upload.Group, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, func() error {
			if !upload.Confirmed {
				object, err := client.StatArtifactUpload(ctx, u.TenantID, upload.ID, upload.Size)
				if err != nil {
					return err
				}
				spec, err := json.Marshal(object)
				if err != nil {
					return err
				}
				if err := s.db.ConfirmArtifactUpload(ctx, id, upload, "archive:"+string(spec)); err != nil {
					return err
				}
			} else {
				// A replay of a confirmed upload answers from the import's state: the same
				// confirm is a 202 — the row must still carry this upload's key — while a
				// failed import answers the error it failed with and a superseded upload is
				// not this one.
				phase, key, importError, err := s.db.ImportState(ctx, upload.VersionID)
				if err != nil {
					return err
				}
				switch {
				case key != "upload:"+upload.ID:
					return denied("CONFLICT", "This upload was superseded by another. Upload the archive again.")
				case phase == "importing" || phase == "recovery_paused" || phase == "imported":
				case phase == "failed":
					return denied("UPLOAD_EXPIRED", "Import failed"+importErrorClause(importError)+". Upload the archive again.")
				default:
					return denied("CONFLICT", "This upload was superseded by another. Upload the archive again.")
				}
			}
			write(w, http.StatusAccepted, map[string]string{"job": k8s.ArchiveImportJob(upload.ID)})
			return nil
		}()
	})
	return err
}

// importErrorClause names the failure a replayed confirm answers with, when the transfer
// helper recorded one.
func importErrorClause(importError string) string {
	if importError == "" {
		return ""
	}
	return " (" + importError + ")"
}
