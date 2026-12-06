package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"github.com/minio/minio-go/v7"
	"golang.org/x/sync/errgroup"
	"k8s.io/apimachinery/pkg/util/wait"
)

const prefetchConcurrency = 4

type Download struct {
	Path string `json:"path"`
	URL  string `json:"url"`
}

type Manifest struct {
	ExpiresAt time.Time  `json:"expires_at"`
	Downloads []Download `json:"downloads"`
}

type ExternalTransfer struct {
	Source api.StorageSource `json:"source"`
	Prefix string            `json:"prefix"`
}

func ExternalTarget(spec string) (name, prefix string, err error) {
	name, prefix, _ = strings.Cut(spec, "/")
	prefix, err = Relative(prefix)
	return
}

func (s *S3) DownloadManifest(ctx context.Context, tenant, prefix string) (Manifest, error) {
	list, err := s.List(ctx, tenant, prefix, true)
	if err != nil {
		return Manifest{}, err
	}
	out := Manifest{ExpiresAt: time.Now().UTC().Add(TransferLifetime)}
	names := map[string]bool{}
	for _, obj := range list.Objects {
		local := strings.TrimPrefix(obj.Path, prefix+"/")
		if prefix != "" && obj.Path == prefix {
			local = path.Base(prefix)
		}
		if names[local] {
			return Manifest{}, errors.New("object paths collide in prefetch destination")
		}
		names[local] = true
		signed, err := s.Presign(ctx, tenant, obj.Path, http.MethodGet, true)
		if err != nil {
			return Manifest{}, err
		}
		out.Downloads = append(out.Downloads, Download{Path: local, URL: signed.URL})
	}
	return out, nil
}

func readManifest(ctx context.Context, filename string) (Manifest, error) {
	var manifest Manifest
	err := wait.PollUntilContextTimeout(ctx, 5*time.Second, 4*time.Minute, true, func(context.Context) (bool, error) {
		raw, err := os.ReadFile(filename)
		if err != nil {
			return false, err
		}
		manifest = Manifest{}
		if err := json.Unmarshal(raw, &manifest); err != nil {
			return false, err
		}
		return time.Until(manifest.ExpiresAt) > time.Minute, nil
	})
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return Manifest{}, errors.New("prefetch manifest expired")
	}
	return manifest, err
}

func Prefetch(ctx context.Context, filename, target string) error {
	root, err := os.OpenRoot(target)
	if err != nil {
		return err
	}
	defer root.Close()
	manifest, err := readManifest(ctx, filename)
	if err != nil {
		return err
	}
	var refreshed map[string]Download
	expires := manifest.ExpiresAt
	var mu sync.Mutex
	group, downloadCtx := errgroup.WithContext(ctx)
	group.SetLimit(prefetchConcurrency)
	resolve := func(original Download) (Download, error) {
		mu.Lock()
		defer mu.Unlock()
		if time.Until(expires) <= time.Minute {
			current, err := readManifest(downloadCtx, filename)
			if err != nil {
				return Download{}, err
			}
			expires = current.ExpiresAt
			refreshed = make(map[string]Download, len(current.Downloads))
			for _, download := range current.Downloads {
				refreshed[download.Path] = download
			}
		}
		if refreshed != nil {
			return refreshed[original.Path], nil
		}
		return original, nil
	}
	destinations := make(map[string]bool, len(manifest.Downloads))
	for _, download := range manifest.Downloads {
		name := path.Clean(download.Path)
		if destinations[name] {
			return fmt.Errorf("duplicate prefetch destination %q", name)
		}
		destinations[name] = true
	}
	for _, original := range manifest.Downloads {
		if downloadCtx.Err() != nil {
			break
		}
		group.Go(func() error {
			download, err := resolve(original)
			if err != nil {
				return err
			}
			if download.URL == "" {
				return errors.New("object is unavailable in renewed prefetch manifest")
			}
			req, err := http.NewRequestWithContext(downloadCtx, http.MethodGet, download.URL, nil)
			if err != nil {
				return errors.New("invalid prefetch URL")
			}
			response, err := DirectHTTP.Do(req)
			if err != nil {
				return errors.New("prefetch request failed")
			}
			defer response.Body.Close()
			if response.StatusCode != http.StatusOK {
				return fmt.Errorf("prefetch S3 response: %s", response.Status)
			}
			return writeDownload(root, download.Path, response.Body)
		})
	}
	if err := group.Wait(); err != nil {
		return err
	}
	return ctx.Err()
}

func writeDownload(root *os.Root, name string, input io.Reader) error {
	normalized, err := Relative(name)
	if err != nil || normalized == "" || normalized != name {
		return errors.New("invalid download path")
	}
	if err := mkdirParents(root, name, nil); err != nil {
		return err
	}
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, input)
	return errors.Join(err, file.Close())
}

// mkdirParents creates the directories above name and reports each new one to
// created. os.Root in Go 1.24 provides Mkdir, but not MkdirAll.
func mkdirParents(root *os.Root, name string, created func(string) error) error {
	dir := ""
	for _, component := range strings.Split(path.Dir(name), "/") {
		if component == "." {
			continue
		}
		dir = path.Join(dir, component)
		err := root.Mkdir(dir, 0755)
		if errors.Is(err, fs.ErrExist) {
			if info, stat := root.Lstat(dir); stat != nil || !info.IsDir() {
				return fmt.Errorf("%s is not a directory", dir)
			}
			continue
		}
		if err != nil {
			return err
		}
		if created != nil {
			if err := created(dir); err != nil {
				return err
			}
		}
	}
	return nil
}

func external(input string) (ExternalTransfer, *minio.Client, error) {
	var spec ExternalTransfer
	if err := json.Unmarshal([]byte(input), &spec); err != nil {
		return spec, nil, err
	}
	access, secret := os.Getenv("ACCESS_KEY_ID"), os.Getenv("SECRET_ACCESS_KEY")
	if access == "" || secret == "" {
		return spec, nil, errors.New("missing S3 credentials")
	}
	client, err := newClient(spec.Source.Endpoint, spec.Source.Region, access, secret, spec.Source.ForcePathStyle)
	return spec, client, err
}

// PrefetchExternal copies an external S3 prefix into the target directory and answers the
// bytes it downloaded, which an artifact import reports as the version's size.
func PrefetchExternal(ctx context.Context, input, target string) (int64, error) {
	var written int64
	spec, client, err := external(input)
	if err != nil {
		return 0, err
	}
	root, err := os.OpenRoot(target)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	prefix := path.Join(spec.Source.Prefix, spec.Prefix)
	directory := prefix
	if directory != "" {
		directory += "/"
	}
	group, downloadCtx := errgroup.WithContext(ctx)
	group.SetLimit(prefetchConcurrency)
	destinations := map[string]bool{}
	var listErr error
	for obj := range client.ListObjectsIter(downloadCtx, spec.Source.Bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if obj.Err != nil {
			listErr = obj.Err
			break
		}
		if (obj.Key != prefix && !strings.HasPrefix(obj.Key, directory)) || strings.HasSuffix(obj.Key, "/") {
			continue
		}
		name := strings.TrimPrefix(obj.Key, directory)
		if obj.Key == prefix {
			name = path.Base(prefix)
		}
		clean := path.Clean(name)
		if destinations[clean] {
			listErr = fmt.Errorf("duplicate prefetch destination %q", clean)
			break
		}
		destinations[clean] = true
		size := obj.Size
		group.Go(func() error {
			file, err := client.GetObject(downloadCtx, spec.Source.Bucket, obj.Key, minio.GetObjectOptions{})
			if err != nil {
				return err
			}
			defer file.Close()
			return writeDownload(root, name, file)
		})
		// The listing answers the object size before the downloads finish.
		written += size
	}
	if err := group.Wait(); err != nil {
		return written, err
	}
	return written, listErr
}

func ExportExternal(ctx context.Context, input, source string) (api.DataUsage, error) {
	spec, client, err := external(input)
	if err != nil {
		return api.DataUsage{}, err
	}
	return exportFiles(ctx, spec, client, source)
}

type exportCredentials struct {
	Access, Secret, Token string
}

func ExportPlatform(ctx context.Context, input, source string, stdin io.Reader) (api.DataUsage, error) {
	var spec ExternalTransfer
	var session exportCredentials
	if json.Unmarshal([]byte(input), &spec) != nil ||
		json.NewDecoder(io.LimitReader(stdin, 64<<10)).Decode(&session) != nil ||
		session.Access == "" || session.Secret == "" || session.Token == "" {
		return api.DataUsage{}, errors.New("invalid platform export settings")
	}
	client, err := newClient(spec.Source.Endpoint, spec.Source.Region, session.Access, session.Secret, spec.Source.ForcePathStyle, session.Token)
	if err != nil {
		return api.DataUsage{}, errors.New("initialize platform S3 client failed")
	}
	return exportFiles(ctx, spec, client, source)
}

func exportFiles(ctx context.Context, spec ExternalTransfer, client *minio.Client, source string) (api.DataUsage, error) {
	var result api.DataUsage
	err := walkExport(source, func(name string, size int64, file io.Reader) error {
		key := path.Join(spec.Source.Prefix, spec.Prefix, name)
		if _, err := Relative(key); err != nil {
			return err
		}
		_, err := client.PutObject(ctx, spec.Source.Bucket, key, file, size, minio.PutObjectOptions{})
		if err == nil {
			result.ObjectCount++
			result.TotalBytes += size
		}
		if err != nil {
			return fmt.Errorf("S3 upload failed (%s)", minio.ToErrorResponse(err).Code)
		}
		return nil
	})
	return result, err
}

func walkExport(source string, upload func(string, int64, io.Reader) error) error {
	root, err := os.OpenRoot("/export")
	if err != nil {
		return err
	}
	defer root.Close()
	if source == "" || source == "." {
		source = "."
	}
	sourceFS := root.FS()
	return fs.WalkDir(sourceFS, source, func(name string, entry fs.DirEntry, err error) error {
		if source == "." && isSystemMountEntry(name) {
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("export contains a non-regular file")
		}
		relative := strings.TrimPrefix(name, source+"/")
		if name == source {
			relative = path.Base(name)
		}
		if _, err := Relative(relative); err != nil {
			return err
		}
		file, err := root.OpenFile(name, os.O_RDONLY|nonblocking, 0)
		if err != nil {
			return err
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("export contains a non-regular file")
		}
		return upload(relative, info.Size(), file)
	})
}

func isSystemMountEntry(name string) bool {
	switch name {
	case "lost+found", ".accesslog", ".config", ".stats", ".control", ".oplog", ".trash", ".snap":
		return true
	default:
		return false
	}
}
