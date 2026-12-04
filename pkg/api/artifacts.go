package api

import (
	"fmt"
	"strings"
)

type Artifact struct {
	ID       string            `json:"id"`
	Owner    string            `json:"owner"`
	Owned    bool              `json:"owned,omitempty"`
	Name     string            `json:"name"`
	Type     string            `json:"type"`
	Versions []ArtifactVersion `json:"versions"`
}

type ArtifactVersion struct {
	ID         string `json:"id"`
	ArtifactID string `json:"artifact_id"`
	Owner      string `json:"owner"`
	Name       string `json:"name"`
	Type       string `json:"type"`
	Version    int    `json:"version"`
	Status     string `json:"status"`

	Import *ArtifactImportState `json:"import,omitempty"`
}

// ArtifactImportState reports the transfer Job that copies a finished job's run directory into
// a private version.
type ArtifactImportState struct {
	Status string `json:"status" jsonschema:"importing, imported or failed"`
	Error  string `json:"error,omitempty"`
	JobUID string `json:"job_uid,omitempty"`
}

type CreateArtifactRequest struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	GroupID string `json:"group_id,omitempty"`
}

type PublishArtifactRequest struct {
	Version int `json:"version"`
}

type ImportArtifactRequest struct {
	Version int    `json:"version"`
	Source  string `json:"source"`
	Group   string `json:"group,omitempty" jsonschema:"Group to charge and queue under. Defaults to your default group"`
}

// SaveJobArtifactRequest stores the run directory of the finished job named in the URL as the
// next version of an artifact.
type SaveJobArtifactRequest struct {
	CreateArtifactRequest
	IdempotencyKey string `json:"idempotency_key" jsonschema:"Unique per request. A retry with the same key returns the version the first request stored"`
}

type ArtifactImport struct {
	Job     string          `json:"job"`
	Version ArtifactVersion `json:"version"`
}

type ApprovalDecision struct {
	Approve bool `json:"approve"`
}

type StorageSettings struct {
	RequirePublicApproval bool `json:"require_public_approval"`
}

type DataBinding struct {
	Type      string `json:"type"`
	Source    string `json:"source" jsonschema:"For a group artifact use group/<group_id>/<name>@vN in a workload in that group"`
	MountPath string `json:"mount_path"`
	Mode      string `json:"mode,omitempty" jsonschema:"Use ro or omit for an approved group artifact"`
}

func ParseBinding(raw string) (DataBinding, error) {
	parts := strings.Split(raw, ":")
	if (len(parts) != 3 && len(parts) != 4) || (parts[0] != "artifact" && parts[0] != "run") {
		return DataBinding{}, fmt.Errorf("expected artifact:owner/name@vN:/path[:ro|:rw], artifact:group/group-id/name@vN:/path, or run:name:/path:ro")
	}
	b := DataBinding{Type: parts[0], Source: parts[1], MountPath: parts[2]}
	if len(parts) == 4 {
		b.Mode = parts[3]
		if b.Mode != "ro" && b.Mode != "rw" {
			return DataBinding{}, fmt.Errorf("bind mode must be ro or rw")
		}
	}
	return b, nil
}
