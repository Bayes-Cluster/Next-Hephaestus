package api

import (
	"fmt"
	"strings"
)

// An artifact is private to its creator until one of its versions is approved, public from then
// on, and belongs to a group when the group owns it.
const (
	ArtifactPrivate = "private"
	ArtifactGroup   = "group"
	ArtifactPublic  = "public"
)

type Artifact struct {
	ID          string            `json:"id"`
	Owner       string            `json:"owner"`
	Owned       bool              `json:"owned,omitempty"`
	Creator     bool              `json:"creator,omitempty"`
	Name        string            `json:"name"`
	Type        string            `json:"type"`
	Description string            `json:"description"`
	Tags        []string          `json:"tags"`
	Versions    []ArtifactVersion `json:"versions"`
}

type ArtifactVersion struct {
	ID         string `json:"id"`
	ArtifactID string `json:"artifact_id"`
	Owner      string `json:"owner"`
	Name       string `json:"name"`
	Type       string `json:"type"`
	Version    int    `json:"version"`
	Status     string `json:"status"`
	SizeBytes  int64  `json:"size_bytes"`

	Import *ArtifactImportState `json:"import,omitempty"`
}

// ArtifactImportState reports the transfer into a private version. awaiting_upload waits for
// the client's archive, importing runs the import Job, recovery_paused stopped after repeated
// archive failures until the owner retries.
type ArtifactImportState struct {
	Status          string `json:"status" jsonschema:"awaiting_upload, importing, imported, failed or recovery_paused"`
	Error           string `json:"error,omitempty"`
	JobUID          string `json:"job_uid,omitempty"`
	CanRetryArchive bool   `json:"can_retry_archive,omitempty"`
}

// ArtifactPage is one page of the listing that acts under a group, the datasets configured for
// that group first.
type ArtifactPage struct {
	Artifacts []Artifact `json:"artifacts"`
	Total     int        `json:"total"`
}

// ArtifactListOptions selects one page of the listing that acts under one group. The server
// narrows the rows to what the caller may see under that group before it filters, searches and
// pages them.
type ArtifactListOptions struct {
	Type       string `json:"type,omitempty" jsonschema:"dataset or model, omit for both"`
	Query      string `json:"q,omitempty" jsonschema:"Artifacts whose name contains this text"`
	Tag        string `json:"tag,omitempty" jsonschema:"Artifacts carrying this tag"`
	Visibility string `json:"visibility,omitempty" jsonschema:"private (your personal artifacts without an approved version), group (owned by the group the listing acts under), or public (has an approved version). Omit for all of them"`
	Limit      int    `json:"limit,omitempty" jsonschema:"Artifacts to return, 1 to 500. Defaults to 50"`
	Offset     int    `json:"offset,omitempty" jsonschema:"Artifacts to skip"`
}

type CreateArtifactRequest struct {
	Name        string   `json:"name" jsonschema:"RFC 1123 label naming the artifact, such as qwen-finetune; the ID itself is a UUID"`
	Type        string   `json:"type" jsonschema:"dataset or model"`
	GroupID     string   `json:"group_id,omitempty" jsonschema:"Group to own the artifact. Defaults to your personal artifacts"`
	Description string   `json:"description,omitempty" jsonschema:"Plain text of at most 1024 characters"`
	Tags        []string `json:"tags,omitempty" jsonschema:"Up to 20 lowercase DNS labels, such as llm or computer-vision, that group the artifact in search"`
}

// ArtifactPatch changes the description or tags of an artifact. An omitted field keeps its
// value and empty tags remove every tag. Unlike an omitted list, `tags` is sent even when it is
// empty, so the two cannot be told apart by leaving the field out.
type ArtifactPatch struct {
	Description *string  `json:"description,omitempty"`
	Tags        []string `json:"tags"`
}

type PublishArtifactRequest struct {
	Version int `json:"version"`
}

type ImportArtifactRequest struct {
	Version int    `json:"version" jsonschema:"Private version of the artifact to fill"`
	Source  string `json:"source" jsonschema:"Source URI: workspace:relative/path or ext-s3://source/prefix"`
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
