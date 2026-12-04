package storage

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"k8s.io/utils/ptr"
)

type S3 struct {
	internal, public *minio.Client
	bucket, region   string
	config           config.ObjectStorage
	mu               sync.Mutex
	ready            bool
}

func New(c config.ObjectStorage) (*S3, error) {
	if !c.Enabled {
		return nil, nil
	}
	region := c.Region
	if region == "" {
		region = "us-east-1"
	}
	internal, err := newClient(c.Endpoint, region, c.AccessKey, c.SecretKey, c.ForcePathStyle)
	if err != nil {
		return nil, err
	}
	public, err := newClient(c.PublicEndpoint, region, c.AccessKey, c.SecretKey, c.ForcePathStyle)
	if err != nil {
		return nil, err
	}
	return &S3{internal: internal, public: public, bucket: c.Bucket, region: region, config: c}, nil
}

func newClient(endpoint, region, access, secret string, pathStyle *bool, token ...string) (*minio.Client, error) {
	u, err := config.S3Endpoint(endpoint)
	if err != nil {
		return nil, err
	}
	lookup := minio.BucketLookupDNS
	if ptr.Deref(pathStyle, true) {
		lookup = minio.BucketLookupPath
	}
	session := ""
	if len(token) != 0 {
		session = token[0]
	}
	return minio.New(u.Host, &minio.Options{Creds: credentials.NewStaticV4(access, secret, session), Secure: u.Scheme == "https", Region: region, BucketLookup: lookup})
}

func (s *S3) ExportTarget(ctx context.Context, tenant, prefix string) (string, []byte, error) {
	root, key, err := scoped(tenant, prefix)
	if err != nil || key == root || strings.ContainsAny(key, "*?$") {
		return "", nil, api.Error{Code: "INVALID_ARGUMENT", Message: "invalid platform export prefix"}
	}
	if err := s.EnsureBucket(ctx); err != nil {
		return "", nil, err
	}
	policy, err := json.Marshal(map[string]any{
		"Version": "2012-10-17",
		"Statement": []map[string]any{{
			"Effect":   "Allow",
			"Action":   []string{"s3:PutObject", "s3:AbortMultipartUpload"},
			"Resource": []string{"arn:aws:s3:::" + s.bucket + "/" + key + "/*"},
		}},
	})
	if err != nil {
		return "", nil, err
	}
	provider, err := credentials.NewSTSAssumeRole(s.config.Endpoint, credentials.STSAssumeRoleOptions{
		AccessKey: s.config.AccessKey, SecretKey: s.config.SecretKey, Policy: string(policy),
		Location: s.region, DurationSeconds: 5400,
	})
	if err != nil {
		return "", nil, err
	}
	value, err := provider.GetWithContext(&credentials.CredContext{Client: &http.Client{Timeout: 15 * time.Second}})
	if err != nil || value.SessionToken == "" {
		return "", nil, errors.New("issue scoped platform S3 credentials failed")
	}
	spec, err := json.Marshal(ExternalTransfer{Source: api.StorageSource{
		Endpoint: s.config.Endpoint, Bucket: s.bucket, Region: s.region, ForcePathStyle: s.config.ForcePathStyle,
	}, Prefix: key})
	if err != nil {
		return "", nil, err
	}
	input, err := json.Marshal(exportCredentials{value.AccessKeyID, value.SecretAccessKey, value.SessionToken})
	return string(spec), input, err
}

func (s *S3) EnsureBucket(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ready {
		return nil
	}
	exists, err := s.internal.BucketExists(ctx, s.bucket)
	if err != nil {
		return err
	}
	if !exists {
		err = s.internal.MakeBucket(ctx, s.bucket, minio.MakeBucketOptions{Region: s.region})
		if err != nil {
			switch minio.ToErrorResponse(err).Code {
			case "BucketAlreadyOwnedByYou", "BucketAlreadyExists":
				if visible, check := s.internal.BucketExists(ctx, s.bucket); check != nil || !visible {
					return errors.Join(err, check)
				}
			default:
				return err
			}
		}
	}
	s.ready = true
	return nil
}

// Relative accepts canonical portable paths and optionally a directory slash.
func Relative(value string) (string, error) {
	p := strings.TrimSuffix(value, "/")
	if value == "" {
		return "", nil
	}
	if p == "" || len(p) > 1024 || !utf8.ValidString(p) || strings.HasPrefix(p, "/") ||
		strings.ContainsAny(p, "\\%") || strings.ContainsFunc(p, unicode.IsControl) || path.Clean(p) != p ||
		slices.Contains(strings.Split(p, "/"), "..") || p == "." {
		return "", api.Error{Code: "INVALID_ARGUMENT", Message: "path must be a canonical relative path"}
	}
	return p, nil
}

func scoped(id, value string) (root, key string, err error) {
	if !config.IsLabel(id) {
		return "", "", api.Error{Code: "FORBIDDEN", Message: "immutable tenant ID required"}
	}
	p, err := Relative(value)
	if err != nil {
		return "", "", err
	}
	if p == "tenants" || strings.HasPrefix(p, "tenants/") {
		return "", "", api.Error{Code: "INVALID_ARGUMENT", Message: "tenant-qualified paths are reserved"}
	}
	root = "tenants/" + id + "/"
	if len(root)+len(p) > 1024 {
		return "", "", api.Error{Code: "INVALID_ARGUMENT", Message: "object key is too long"}
	}
	return root, root + p, nil
}

func (s *S3) List(ctx context.Context, id, prefix string, recursive bool) (api.DataListing, error) {
	return s.list(ctx, id, prefix, recursive, false)
}

// ListShallow reports totals for the returned objects only.
func (s *S3) ListShallow(ctx context.Context, id, prefix string) (api.DataListing, error) {
	return s.list(ctx, id, prefix, false, true)
}

func (s *S3) list(ctx context.Context, id, prefix string, recursive, shallow bool) (api.DataListing, error) {
	out := api.DataListing{Objects: []api.DataObject{}, Prefixes: []string{}}
	root, key, err := scoped(id, prefix)
	if err != nil {
		return out, err
	}
	if err := s.EnsureBucket(ctx); err != nil {
		return out, err
	}
	directory := key
	if key != root {
		directory += "/"
	}
	queryPrefix := key
	if strings.HasSuffix(prefix, "/") {
		queryPrefix = directory
	}
	if shallow {
		queryPrefix = directory
		if key != root && !strings.HasSuffix(prefix, "/") {
			obj, err := s.internal.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
			if err == nil {
				out.Objects = append(out.Objects, api.DataObject{Path: strings.TrimPrefix(key, root), Size: obj.Size})
				out.ObjectCount++
				out.TotalBytes += obj.Size
			} else if minio.ToErrorResponse(err).Code != "NoSuchKey" {
				return out, err
			}
		}
	}
	seen := map[string]bool{}
	for obj := range s.internal.ListObjectsIter(ctx, s.bucket, minio.ListObjectsOptions{Prefix: queryPrefix, Recursive: !shallow}) {
		if obj.Err != nil {
			return out, obj.Err
		}
		if !strings.HasPrefix(obj.Key, queryPrefix) {
			continue
		}
		if obj.Key != key && !strings.HasPrefix(obj.Key, directory) || obj.Key == root || obj.Key == directory {
			continue
		}
		rel := strings.TrimPrefix(obj.Key, root)
		if shallow && strings.HasSuffix(rel, "/") {
			if _, _, err := scoped(id, rel); err == nil && !seen[rel] {
				out.Prefixes = append(out.Prefixes, rel)
				seen[rel] = true
			}
			continue
		}
		if _, _, err := scoped(id, rel); err != nil || strings.HasSuffix(rel, "/") {
			continue
		}
		out.ObjectCount++
		out.TotalBytes += obj.Size
		tail := strings.TrimPrefix(obj.Key, directory)
		if head, _, nested := strings.Cut(tail, "/"); !recursive && nested && obj.Key != key {
			common := strings.TrimPrefix(directory, root) + head + "/"
			if !seen[common] {
				out.Prefixes = append(out.Prefixes, common)
				seen[common] = true
			}
			continue
		}
		out.Objects = append(out.Objects, api.DataObject{Path: rel, Size: obj.Size})
	}
	return out, nil
}

const TransferLifetime = 15 * time.Minute

func (s *S3) Presign(ctx context.Context, id, object, method string, internal bool) (api.PresignedTransfer, error) {
	root, key, err := scoped(id, object)
	if err != nil {
		return api.PresignedTransfer{}, err
	}
	if key == root || strings.HasSuffix(object, "/") {
		return api.PresignedTransfer{}, api.Error{Code: "INVALID_ARGUMENT", Message: "object path required"}
	}
	return s.presignKey(ctx, key, method, internal, TransferLifetime, nil, nil)
}

func (s *S3) presignKey(ctx context.Context, key, method string, internal bool, lifetime time.Duration, query url.Values, headers http.Header) (api.PresignedTransfer, error) {
	if err := s.EnsureBucket(ctx); err != nil {
		return api.PresignedTransfer{}, err
	}
	client := s.public
	if internal {
		client = s.internal
	}
	expires := time.Now().UTC().Add(lifetime)
	u, err := client.PresignHeader(ctx, method, s.bucket, key, lifetime, query, headers)
	if err != nil {
		return api.PresignedTransfer{}, err
	}
	if headers == nil {
		headers = http.Header{}
	}
	return api.PresignedTransfer{URL: u.String(), Headers: headers, ExpiresAt: expires}, nil
}

func (s *S3) Delete(ctx context.Context, id, object string, recursive bool) error {
	root, key, err := scoped(id, object)
	if err != nil {
		return err
	}
	if key == root || (!recursive && strings.HasSuffix(object, "/")) {
		return api.Error{Code: "INVALID_ARGUMENT", Message: "object or nonempty prefix required"}
	}
	if err := s.EnsureBucket(ctx); err != nil {
		return err
	}
	if recursive {
		prefix := key + "/"
		batch := make([]minio.ObjectInfo, 0, 1000)
		for obj := range s.internal.ListObjectsIter(ctx, s.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
			if obj.Err != nil {
				return obj.Err
			}
			if strings.HasPrefix(obj.Key, prefix) {
				batch = append(batch, obj)
				if len(batch) == cap(batch) {
					if err := s.removeBatch(ctx, batch); err != nil {
						return err
					}
					batch = batch[:0]
				}
			}
		}
		if len(batch) > 0 {
			if err := s.removeBatch(ctx, batch); err != nil {
				return err
			}
		}
		if strings.HasSuffix(object, "/") {
			return nil
		}
	}
	return s.internal.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{})
}

func (s *S3) removeBatch(ctx context.Context, batch []minio.ObjectInfo) error {
	objects := make(chan minio.ObjectInfo, len(batch))
	for _, obj := range batch {
		objects <- obj
	}
	close(objects)
	var first error
	for result := range s.internal.RemoveObjects(ctx, s.bucket, objects, minio.RemoveObjectsOptions{}) {
		if first == nil {
			first = result.Err
		}
	}
	return first
}

func (s *S3) Upload(ctx context.Context, id, object string, input io.Reader, size int64) error {
	root, key, err := scoped(id, object)
	if err != nil {
		return err
	}
	if root == key {
		return errors.New("object path required")
	}
	if err := s.EnsureBucket(ctx); err != nil {
		return err
	}
	_, err = s.internal.PutObject(ctx, s.bucket, key, input, size, minio.PutObjectOptions{})
	return err
}

// DirectHTTP keeps signed requests on their original SigV4 host.
var DirectHTTP = &http.Client{
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		ForceAttemptHTTP2:     true,
		DisableCompression:    true,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}
