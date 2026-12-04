package storage

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/minio/minio-go/v7"
)

func artifactUploadKey(tenant, id string) string {
	return "artifact-uploads/" + tenant + "/" + id
}

type ArchiveObject struct {
	UploadID, ETag, VersionID string
	Size                      int64
}

func (s *S3) PresignArtifactUpload(ctx context.Context, tenant, id string, size int64) (api.PresignedTransfer, error) {
	return s.presignKey(ctx, artifactUploadKey(tenant, id), http.MethodPut, false, TransferLifetime, nil, http.Header{
		"If-None-Match": {"*"}, "Content-Length": {strconv.FormatInt(size, 10)},
	})
}

func (s *S3) StatArtifactUpload(ctx context.Context, tenant, id string, size int64) (ArchiveObject, error) {
	info, err := s.internal.StatObject(ctx, s.bucket, artifactUploadKey(tenant, id), minio.StatObjectOptions{})
	if minio.ToErrorResponse(err).StatusCode == http.StatusNotFound {
		return ArchiveObject{}, api.Error{Code: "CONFLICT", Message: "archive has not been uploaded"}
	}
	if err != nil {
		return ArchiveObject{}, err
	}
	if info.Size != size || size <= 0 || size > MaxArchiveBytes || info.ETag == "" {
		return ArchiveObject{}, api.Error{Code: "INVALID_ARGUMENT", Message: "uploaded archive size or identity does not match"}
	}
	return ArchiveObject{id, info.ETag, info.VersionID, size}, nil
}

func (s *S3) PresignArchiveRead(ctx context.Context, tenant string, obj ArchiveObject, deadline time.Time) (api.PresignedTransfer, error) {
	query := url.Values{}
	if obj.VersionID != "" {
		query.Set("versionId", obj.VersionID)
	}
	// Leave room for clock skew and SigV4's whole-second expiry.
	return s.presignKey(ctx, artifactUploadKey(tenant, obj.UploadID), http.MethodGet, true, time.Until(deadline)+2*time.Minute, query, http.Header{
		"If-Match": {strconv.Quote(obj.ETag)},
	})
}

func (s *S3) DeleteArtifactUpload(ctx context.Context, tenant, id string) error {
	key := artifactUploadKey(tenant, id)
	info, err := s.internal.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if minio.ToErrorResponse(err).StatusCode == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return err
	}
	return s.internal.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{VersionID: info.VersionID})
}

type ArchiveRead struct {
	URL, ETag   string
	Size        int64
	Deadline    time.Time
	Publication string
}

const archivePublicationFile = ".heph-archive-publication"

// ArchivePublished reads the receipt installed by the same rename as the data.
func ArchivePublished(ctx context.Context, target, publication string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	data, err := os.ReadFile(filepath.Join(target, archivePublicationFile))
	if os.IsNotExist(err) {
		return false, nil
	}
	return string(data) == publication, err
}

func UnpackArchiveObject(ctx context.Context, spec, target string) error {
	var read ArchiveRead
	if err := json.Unmarshal([]byte(spec), &read); err != nil {
		return err
	}
	if read.ETag == "" || read.Publication == "" || read.Size <= 0 || read.Size > MaxArchiveBytes {
		return api.Error{Code: "INVALID_ARGUMENT", Message: "invalid archive identity"}
	}
	ctx, cancel := context.WithDeadline(ctx, read.Deadline)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	return unpackSource(ctx, read.URL, target, UnpackLimits{MaxArchiveBytes, MaxUnpackedBytes, MaxUnpackedEntries}, &read)
}
