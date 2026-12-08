package server

import (
	"encoding/json"
	"net/http"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func (s server) registerRuntimeSettings(mux *routes) {
	mux.HandleFunc("GET /api/v1/admin/settings", s.protect(accessAdmin, s.listRuntimeSettings))
	mux.HandleFunc("PATCH /api/v1/admin/settings/{key}", s.protect(accessAdmin, s.changeRuntimeSetting))
	mux.HandleFunc("DELETE /api/v1/admin/settings/{key}", s.protect(accessAdmin, s.changeRuntimeSetting))
}

func (s server) listRuntimeSettings(w http.ResponseWriter, r *http.Request, _ api.UserInfo, _ string) error {
	write(w, http.StatusOK, s.db.RuntimeSettings(r.Context(), s.cfg))
	return nil
}

func (s server) changeRuntimeSetting(w http.ResponseWriter, r *http.Request, u api.UserInfo, _ string) error {
	if s.db == nil {
		return denied("UNAVAILABLE", "persistent storage is unavailable")
	}
	var req struct {
		Value json.RawMessage `json:"value"`
	}
	if r.Method == http.MethodPatch {
		if err := readRequest(w, r, 64<<10, &req); err != nil {
			return err
		}
		if req.Value == nil {
			return invalid("value is required")
		}
	}
	result, err := s.db.ChangeRuntimeSetting(r.Context(), s.cfg, u.Username, r.PathValue("key"), req.Value)
	if err != nil {
		return err
	}
	write(w, http.StatusOK, result)
	return nil
}
