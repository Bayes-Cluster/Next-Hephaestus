package api

import "time"

type DataObject struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

type DataUsage struct {
	ObjectCount int64 `json:"object_count"`
	TotalBytes  int64 `json:"total_bytes"`
}

type DataListing struct {
	Objects  []DataObject `json:"objects"`
	Prefixes []string     `json:"prefixes"`
	DataUsage
}

type DataPath struct {
	Path string `json:"path"`
}

type PresignedTransfer struct {
	URL       string              `json:"url"`
	Headers   map[string][]string `json:"headers"`
	ExpiresAt time.Time           `json:"expires_at"`
}

type SecretInfo struct {
	Name      string    `json:"name"`
	Keys      []string  `json:"keys"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// GitCredentialBinding ties one external Git host to the vault secret that carries its
// `username` and `token` keys. Only the names travel: the plaintext never leaves the vault.
type GitCredentialBinding struct {
	Host       string `json:"host"`
	SecretName string `json:"secret_name"`
}

type StorageSource struct {
	Name           string `json:"name"`
	Endpoint       string `json:"endpoint"`
	Bucket         string `json:"bucket"`
	Region         string `json:"region,omitempty"`
	Prefix         string `json:"prefix,omitempty"`
	ForcePathStyle *bool  `json:"force_path_style,omitempty"`
	SecretName     string `json:"secret_name"`
}

type ExportRequest struct {
	From string `json:"from" jsonschema:"Source URI: workspace:/path or vol:<name>:/path"`
	To   string `json:"to" jsonschema:"Destination URI: s3://prefix or ext-s3://source/prefix"`
}

type DataExport struct {
	ID               string    `json:"id"`
	TenantID         string    `json:"tenant_id"`
	SourceType       string    `json:"source_type"`
	SourceName       string    `json:"source_name"`
	SourceUID        string    `json:"-"`
	SourcePath       string    `json:"source_path"`
	Destination      string    `json:"destination"`
	Status           string    `json:"status"`
	Attempts         int       `json:"attempts"`
	ErrorMessage     string    `json:"error_message,omitempty"`
	ObjectCount      int64     `json:"object_count"`
	BytesTransferred int64     `json:"bytes_transferred"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}
