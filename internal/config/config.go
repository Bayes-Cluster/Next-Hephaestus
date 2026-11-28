package config

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"gopkg.in/yaml.v3"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/validation"
)

const MaxConfigMapBytes = 1 << 20

type Config struct {
	Server   Server           `yaml:"server"`
	Auth     Auth             `yaml:"auth"`
	Git      Git              `yaml:"git"`
	Tenant   Tenant           `yaml:"tenant"`
	Images   []Image          `yaml:"images"`
	Flavors  []api.FlavorInfo `yaml:"flavors"`
	Datasets []Dataset        `yaml:"datasets"`
}

type Server struct {
	ListenAddr      string        `yaml:"listen_addr"`
	MaxPatchBytes   int           `yaml:"max_patch_bytes"`
	ShutdownTimeout time.Duration `yaml:"shutdown_timeout"`
}

type Auth struct {
	IssuerURL       string            `yaml:"issuer_url"`
	ClientID        string            `yaml:"client_id"`
	Audience        string            `yaml:"audience"`
	UsernameClaim   string            `yaml:"username_claim"`
	GroupsClaim     string            `yaml:"groups_claim"`
	DevStaticTokens map[string]string `yaml:"dev_static_tokens"`
}

type Git struct {
	InitImage       string   `yaml:"init_image"`
	AllowedHosts    []string `yaml:"allowed_hosts"`
	CredentialHosts []string `yaml:"credential_hosts"`
}

type Tenant struct {
	NamespacePrefix     string            `yaml:"namespace_prefix"`
	DefaultLocalQueue   string            `yaml:"default_local_queue"`
	DefaultClusterQueue string            `yaml:"default_cluster_queue"`
	KueueAPIVersion     string            `yaml:"kueue_api_version"`
	Workspace           Workspace         `yaml:"workspace_pvc"`
	JuiceFS             *JuiceFS          `yaml:"juicefs"`
	LocalQueues         map[string]string `yaml:"local_queues"`
}

type Workspace struct {
	Name         string `yaml:"name"`
	StorageClass string `yaml:"storage_class"`
	Size         string `yaml:"size"`
	AccessMode   string `yaml:"access_mode"`
}

type JuiceFS struct {
	SecretName      string `yaml:"secret_name"`
	SecretNamespace string `yaml:"secret_namespace"`
	WorkspaceStatic bool   `yaml:"workspace_static"`
}

type Image struct {
	Name        string `yaml:"name"`
	Image       string `yaml:"image"`
	Description string `yaml:"description"`
}

type Dataset struct {
	api.DatasetInfo `yaml:",inline"`
	PVCName         string   `yaml:"pvc_name"`
	JuiceFSSubdir   string   `yaml:"juicefs_subdir"`
	Size            string   `yaml:"size"`
	AllowedGroups   []string `yaml:"allowed_groups"`
}

func Load(file string) (*Config, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return Decode(f)
}

func Decode(r io.Reader) (*Config, error) {
	cfg := Config{
		Server: Server{MaxPatchBytes: MaxConfigMapBytes, ShutdownTimeout: 15 * time.Second},
		Auth:   Auth{GroupsClaim: "groups"},
		Tenant: Tenant{NamespacePrefix: "u-", DefaultLocalQueue: "default", KueueAPIVersion: "kueue.x-k8s.io/v1beta1"},
	}
	d := yaml.NewDecoder(r)
	d.KnownFields(true)
	if err := d.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("decode config: %w", err)
	}
	var extra any
	if err := d.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("configuration must contain one YAML document")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Config) Validate() error {
	_, port, err := net.SplitHostPort(c.Server.ListenAddr)
	portNumber, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || portErr != nil || portNumber == 0 || c.Server.MaxPatchBytes <= 0 || c.Server.MaxPatchBytes > MaxConfigMapBytes || c.Server.ShutdownTimeout <= 0 {
		return errors.New("invalid server listen_addr, max_patch_bytes, or shutdown_timeout")
	}
	issuer, err := url.Parse(c.Auth.IssuerURL)
	if err != nil || issuer.Hostname() == "" || (issuer.Scheme != "http" && issuer.Scheme != "https") || issuer.User != nil || issuer.RawQuery != "" || issuer.Fragment != "" {
		return errors.New("auth.issuer_url must be an HTTP(S) issuer URL")
	}
	if strings.TrimSpace(c.Auth.ClientID) == "" || strings.TrimSpace(c.Auth.Audience) == "" || strings.TrimSpace(c.Auth.UsernameClaim) == "" || strings.TrimSpace(c.Auth.GroupsClaim) == "" {
		return errors.New("auth requires client_id, audience, username_claim and groups_claim")
	}
	for token, user := range c.Auth.DevStaticTokens {
		if token == "" || strings.ContainsAny(token, " \t\r\n") || !IsLabel(strings.ToLower(user)) {
			return errors.New("invalid auth.dev_static_tokens entry")
		}
	}
	if strings.TrimSpace(c.Git.InitImage) == "" || len(c.Git.AllowedHosts) == 0 {
		return errors.New("git requires init_image and allowed_hosts")
	}
	for _, hosts := range [][]string{c.Git.AllowedHosts, c.Git.CredentialHosts} {
		for _, host := range hosts {
			if net.ParseIP(host) == nil && (len(validation.IsDNS1123Subdomain(host)) != 0 || strings.Contains(host, "..")) {
				return fmt.Errorf("invalid Git hostname %q", host)
			}
		}
	}
	t := c.Tenant
	if t.NamespacePrefix == "" || !strings.HasSuffix(t.NamespacePrefix, "-") || !IsLabel(t.NamespacePrefix+"a") ||
		!IsName(t.DefaultLocalQueue) || !IsName(t.DefaultClusterQueue) ||
		(t.KueueAPIVersion != "kueue.x-k8s.io/v1beta1" && t.KueueAPIVersion != "kueue.x-k8s.io/v1beta2") {
		return errors.New("invalid tenant namespace prefix, queues, or Kueue API version")
	}
	for local, cluster := range t.LocalQueues {
		if !IsName(local) || !IsName(cluster) || local == t.DefaultLocalQueue {
			return fmt.Errorf("invalid tenant.local_queues mapping %q", local)
		}
	}
	w := t.Workspace
	if !IsName(w.Name) || !IsName(w.StorageClass) || !positiveQuantity(w.Size) || (w.AccessMode != "ReadWriteOnce" && w.AccessMode != "ReadWriteMany" && w.AccessMode != "ReadWriteOncePod") {
		return errors.New("invalid tenant.workspace_pvc")
	}
	if t.JuiceFS != nil && (!IsName(t.JuiceFS.SecretName) || !IsLabel(t.JuiceFS.SecretNamespace)) {
		return errors.New("tenant.juicefs requires a valid secret_name and secret_namespace")
	}
	seen := map[string]bool{}
	for _, image := range c.Images {
		if !IsLabel(image.Name) || seen[image.Name] || strings.TrimSpace(image.Image) == "" || strings.ContainsAny(image.Image, " \r\n\t") {
			return fmt.Errorf("invalid or duplicate image %q", image.Name)
		}
		seen[image.Name] = true
	}
	if len(c.Flavors) == 0 {
		return errors.New("at least one flavor is required")
	}
	seen = map[string]bool{}
	for _, f := range c.Flavors {
		if !IsLabel(f.Name) || seen[f.Name] || !IsName(f.LocalQueue) || !positiveQuantity(f.CPU) || !positiveQuantity(f.Memory) ||
			f.GPU < 0 || f.GPUMemMiB < 0 || f.GPUCores < 0 || f.GPUCores > 100 || (f.GPU == 0 && (f.GPUMemMiB > 0 || f.GPUCores > 0)) || len(f.SupportedKinds) == 0 {
			return fmt.Errorf("invalid or duplicate flavor %q", f.Name)
		}
		for _, k := range f.SupportedKinds {
			if k != api.KindJob && k != api.KindPyTorch {
				return fmt.Errorf("invalid workload kind %q in flavor %q", k, f.Name)
			}
		}
		seen[f.Name] = true
	}
	seen = map[string]bool{}
	claims := map[string]bool{w.Name: true}
	for _, d := range c.Datasets {
		if !IsLabel(d.Name) || seen[d.Name] || !IsName(d.PVCName) || claims[d.PVCName] || d.MountPath != "/data/"+d.Name || len(d.AllowedGroups) == 0 ||
			(d.Size != "" && !positiveQuantity(d.Size)) || (d.JuiceFSSubdir != "" && (!strings.HasPrefix(d.JuiceFSSubdir, "/datasets/") || path.Clean(d.JuiceFSSubdir) != d.JuiceFSSubdir)) {
			return fmt.Errorf("invalid or duplicate dataset %q", d.Name)
		}
		for _, group := range d.AllowedGroups {
			if strings.TrimSpace(group) == "" {
				return fmt.Errorf("invalid allowed group in dataset %q", d.Name)
			}
		}
		seen[d.Name], claims[d.PVCName] = true, true
	}
	return nil
}

func IsLabel(s string) bool { return len(validation.IsDNS1123Label(s)) == 0 }
func IsName(s string) bool  { return len(validation.IsDNS1123Subdomain(s)) == 0 }

func positiveQuantity(s string) bool {
	q, err := resource.ParseQuantity(s)
	return err == nil && q.Sign() > 0
}

func (c *Config) AuthorizedDatasets(groups []string) []Dataset {
	allowed := make([]Dataset, 0, len(c.Datasets))
	for _, dataset := range c.Datasets {
		for _, group := range dataset.AllowedGroups {
			if group == "*" || contains(groups, group) {
				allowed = append(allowed, dataset)
				break
			}
		}
	}
	return allowed
}

func contains(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}
