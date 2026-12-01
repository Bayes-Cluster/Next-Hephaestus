package config

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"slices"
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
	Workload      Workload         `yaml:"workload"`
	Metrics       Metrics          `yaml:"metrics"`
	ObjectStorage ObjectStorage    `yaml:"object_storage"`
	StoragePool   StoragePool      `yaml:"storage_pool"`
	Storage       Storage          `yaml:"storage"`
	Web           Web              `yaml:"web"`
	Directory     Directory        `yaml:"directory"`
	Billing       Billing          `yaml:"billing"`
	Server        Server           `yaml:"server"`
	Auth          Auth             `yaml:"auth"`
	Git           Git              `yaml:"git"`
	Tenant        Tenant           `yaml:"tenant"`
	Images        []Image          `yaml:"images"`
	Flavors       []api.FlavorInfo `yaml:"flavors"`
	Datasets      []Dataset        `yaml:"datasets"`
}

type Workload struct {
	FinishedTTLSeconds int32 `yaml:"finished_ttl_seconds"`
}

type Server struct {
	MaxSHMSize                  string        `yaml:"max_shm_size"`
	MaxScratchSize              string        `yaml:"max_scratch_size"`
	ListenAddr                  string        `yaml:"listen_addr"`
	MaxPatchBytes               int           `yaml:"max_patch_bytes"`
	ShutdownTimeout             time.Duration `yaml:"shutdown_timeout"`
	DevPodIdleTimeoutMinutes    int           `yaml:"devpod_idle_timeout_minutes"`
	DevPodMaxIdleTimeoutMinutes int           `yaml:"devpod_max_idle_timeout_minutes"`
	DevPodReaperInterval        time.Duration `yaml:"devpod_reaper_interval"`
}

type Auth struct {
	ClientSecret    string            `yaml:"client_secret"`
	AdminUsernames  []string          `yaml:"admin_usernames"`
	AdminGroups     []string          `yaml:"admin_groups"`
	IssuerURL       string            `yaml:"issuer_url"`
	ClientID        string            `yaml:"client_id"`
	Audience        string            `yaml:"audience"`
	MCPAudience     string            `yaml:"mcp_audience"`
	UsernameClaim   string            `yaml:"username_claim"`
	GroupsClaim     string            `yaml:"groups_claim"`
	DevStaticTokens map[string]string `yaml:"dev_static_tokens"`
}

type Git struct {
	InitImage        string            `yaml:"init_image"`
	AllowedHosts     []string          `yaml:"allowed_hosts"`
	CredentialHosts  []string          `yaml:"credential_hosts"`
	InternalCloneURL string            `yaml:"internal_clone_url"`
	ServiceNamespace string            `yaml:"service_namespace"`
	ServicePodLabels map[string]string `yaml:"service_pod_labels"`
	ServicePort      int32             `yaml:"service_port"`
}

type Tenant struct {
	AutoApprove         bool              `yaml:"auto_approve"`
	NamespacePrefix     string            `yaml:"namespace_prefix"`
	DefaultLocalQueue   string            `yaml:"default_local_queue"`
	DefaultClusterQueue string            `yaml:"default_cluster_queue"`
	KueueAPIVersion     string            `yaml:"kueue_api_version"`
	Workspace           Workspace         `yaml:"workspace_pvc"`
	StorageClasses      []StorageClass    `yaml:"storage_classes"`
	MaxStorage          string            `yaml:"max_storage"`
	MaxVolumes          *int              `yaml:"max_volumes"`
	LocalQueues         map[string]string `yaml:"local_queues"`
	GroupClusterQueues  map[string]string `yaml:"group_cluster_queues"`
	GroupCohorts        map[string]string `yaml:"group_cohorts"`
	NetworkPolicy       NetworkPolicy     `yaml:"network_policy"`
}

type NetworkPolicy struct {
	Enabled            bool     `yaml:"enabled"`
	AllowedEgressCIDRs []string `yaml:"allowed_egress_cidrs"`
	ClusterCIDRs       []string `yaml:"cluster_cidrs"`
	APIServerCIDRs     []string `yaml:"api_server_cidrs"`
	APIServerPort      int32    `yaml:"api_server_port"`
}

// QueueForGroups picks the first configured group in lexical order, independent
// of the order of JWT claims. A cohort-only mapping validates the default queue.
func (t Tenant) QueueForGroups(groups []string) (cluster, cohort string, matched bool) {
	for _, group := range slices.Sorted(slices.Values(groups)) {
		queue, cohort := t.GroupClusterQueues[group], t.GroupCohorts[group]
		if queue != "" || cohort != "" {
			if queue == "" {
				queue = t.DefaultClusterQueue
			}
			return queue, cohort, true
		}
	}
	return t.DefaultClusterQueue, "", false
}

type Workspace struct {
	Name         string     `yaml:"name"`
	StorageClass string     `yaml:"storage_class"`
	Size         string     `yaml:"size"`
	AccessMode   string     `yaml:"access_mode"`
	CSI          *StaticCSI `yaml:"csi"`
}

type StaticCSI struct {
	Driver          string            `yaml:"driver"`
	VolumeHandle    string            `yaml:"volume_handle"`
	FSType          string            `yaml:"fs_type"`
	SecretName      string            `yaml:"secret_name"`
	SecretNamespace string            `yaml:"secret_namespace"`
	MountOptions    []string          `yaml:"mount_options"`
	Attributes      map[string]string `yaml:"volume_attributes"`
}

type Image struct {
	Name          string   `yaml:"name" json:"name"`
	Image         string   `yaml:"image" json:"image"`
	Description   string   `yaml:"description" json:"description"`
	DevPodCommand []string `yaml:"devpod_command,omitempty" json:"devpod_command,omitempty"`
	DefaultPorts  []int    `yaml:"default_ports,omitempty" json:"default_ports,omitempty"`
}

func (i *Image) UnmarshalYAML(node *yaml.Node) error {
	var fields map[string]any
	if err := node.Decode(&fields); err != nil {
		return err
	}
	for field := range fields {
		switch field {
		case "name", "image", "description", "devpod_command", "default_ports":
		default:
			return fmt.Errorf("unknown image field %q", field)
		}
	}
	// YAML decoding into []int would silently truncate fractional values.
	if ports, ok := fields["default_ports"].([]any); ok {
		for _, port := range ports {
			if _, ok := port.(int); !ok {
				return fmt.Errorf("image %q default_ports must contain integers", fields["name"])
			}
		}
	}
	type plainImage Image
	return node.Decode((*plainImage)(i))
}

type Dataset struct {
	api.DatasetInfo `yaml:",inline"`
	PVCName         string     `yaml:"pvc_name"`
	StorageClass    string     `yaml:"storage_class"`
	CSI             *StaticCSI `yaml:"csi"`
	Size            string     `yaml:"size"`
	AllowedGroups   []string   `yaml:"allowed_groups"`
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
		Workload: Workload{FinishedTTLSeconds: 24 * 60 * 60},
		Metrics:  Metrics{IdleCPUThreshold: 25, IdleGPUThreshold: 5},
		Storage:  Storage{Driver: "sqlite", DSN: "/var/lib/hephaestus/hephaestus.db"},
		Billing:  Billing{Mode: "showback", Currency: "USD", GracePeriodMinutes: 60},
		Server: Server{MaxPatchBytes: MaxConfigMapBytes, ShutdownTimeout: 15 * time.Second, MaxScratchSize: "100Gi",
			DevPodIdleTimeoutMinutes: 60, DevPodMaxIdleTimeoutMinutes: 1440, DevPodReaperInterval: time.Minute},
		Auth: Auth{GroupsClaim: "groups"},
		Tenant: Tenant{AutoApprove: true, NamespacePrefix: "u-", DefaultLocalQueue: "default", KueueAPIVersion: "kueue.x-k8s.io/v1beta1",
			Workspace:     Workspace{Name: "workspace-pvc", StorageClass: "local-path", Size: "50Gi"},
			NetworkPolicy: NetworkPolicy{APIServerPort: 443}},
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
	cfg.phase4Env()
	cfg.ObjectStorage.loadEnv()
	if cfg.Tenant.Workspace.AccessMode == "" {
		cfg.Tenant.Workspace.AccessMode = "ReadWriteOnce"
		if class, ok := cfg.Tenant.StorageClass(cfg.Tenant.Workspace.StorageClass); ok && slices.Contains(class.AccessModes, "ReadWriteMany") ||
			cfg.StoragePool.SharedStorageClass != "" && cfg.StoragePool.SharedStorageClass == cfg.Tenant.Workspace.StorageClass {
			cfg.Tenant.Workspace.AccessMode = "ReadWriteMany"
		}
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Config) Validate() error {
	if c.Workload.FinishedTTLSeconds <= 0 {
		return errors.New("workload.finished_ttl_seconds must be positive")
	}
	if err := c.Metrics.validate(); err != nil {
		return err
	}
	if err := c.ObjectStorage.validate(); err != nil {
		return err
	}
	if err := c.validatePhase4(); err != nil {
		return err
	}
	_, port, err := net.SplitHostPort(c.Server.ListenAddr)
	portNumber, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || portErr != nil || portNumber == 0 || c.Server.MaxPatchBytes <= 0 || c.Server.MaxPatchBytes > MaxConfigMapBytes || c.Server.ShutdownTimeout <= 0 {
		return errors.New("invalid server listen_addr, max_patch_bytes, or shutdown_timeout")
	}
	if c.Server.DevPodIdleTimeoutMinutes < 1 || c.Server.DevPodMaxIdleTimeoutMinutes < c.Server.DevPodIdleTimeoutMinutes ||
		c.Server.DevPodMaxIdleTimeoutMinutes > 525600 || c.Server.DevPodReaperInterval <= 0 {
		return errors.New("invalid DevPod idle timeout or reaper interval")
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
	if err := c.Git.validateManagedService(); err != nil {
		return err
	}
	t := c.Tenant
	if t.NamespacePrefix != "u-" ||
		!IsName(t.DefaultLocalQueue) || !IsName(t.DefaultClusterQueue) ||
		(t.KueueAPIVersion != "kueue.x-k8s.io/v1beta1" && t.KueueAPIVersion != "kueue.x-k8s.io/v1beta2") {
		return errors.New("invalid tenant namespace prefix, queues, or Kueue API version")
	}
	for local, cluster := range t.LocalQueues {
		if !IsName(local) || !IsName(cluster) || local == t.DefaultLocalQueue {
			return fmt.Errorf("invalid tenant.local_queues mapping %q", local)
		}
	}
	for _, mappings := range []map[string]string{t.GroupClusterQueues, t.GroupCohorts} {
		for group, target := range mappings {
			if strings.TrimSpace(group) == "" || !IsName(target) {
				return fmt.Errorf("invalid queue or cohort mapping for OIDC group %q", group)
			}
		}
	}
	for _, cidrs := range [][]string{t.NetworkPolicy.AllowedEgressCIDRs, t.NetworkPolicy.ClusterCIDRs, t.NetworkPolicy.APIServerCIDRs} {
		for _, cidr := range cidrs {
			prefix, err := netip.ParsePrefix(cidr)
			if err != nil || prefix != prefix.Masked() || prefix.Addr().Is4In6() {
				return fmt.Errorf("invalid network policy CIDR %q", cidr)
			}
		}
	}
	for _, cidr := range t.NetworkPolicy.APIServerCIDRs {
		prefix, _ := netip.ParsePrefix(cidr)
		if prefix.Bits() != prefix.Addr().BitLen() || prefix.Addr().IsLinkLocalUnicast() {
			return fmt.Errorf("network policy API server CIDR %q must identify one IP address", cidr)
		}
	}
	if t.NetworkPolicy.APIServerPort < 1 || t.NetworkPolicy.APIServerPort > 65535 {
		return errors.New("invalid network policy API server port")
	}
	w := t.Workspace
	if size, err := StorageQuantity(w.Size); err == nil && size.Cmp(resource.MustParse("50Gi")) > 0 {
		return errors.New("tenant.workspace_pvc.size must be at most 50Gi")
	}
	if err := c.StoragePool.validate(); err != nil {
		return err
	}
	if !IsName(w.Name) || (!IsName(w.StorageClass) && (w.StorageClass != "" || w.CSI == nil)) || !validStorageSize(w.Size) || (w.AccessMode != "ReadWriteOnce" && w.AccessMode != "ReadWriteMany" && w.AccessMode != "ReadWriteOncePod") || !validCSI(w.CSI) {
		return errors.New("invalid tenant.workspace_pvc")
	}
	if err := t.validateStorage(); err != nil {
		return err
	}
	if !validOptionalStorageSize(c.Server.MaxSHMSize) || !validOptionalStorageSize(c.Server.MaxScratchSize) {
		return errors.New("invalid server max_shm_size or max_scratch_size")
	}
	seen := map[string]bool{}
	for _, image := range c.Images {
		if seen[image.Name] {
			return fmt.Errorf("duplicate image %q", image.Name)
		}
		if err := ValidateImage(image); err != nil {
			return err
		}
		seen[image.Name] = true
	}
	if len(c.Flavors) == 0 {
		return errors.New("at least one flavor is required")
	}
	seen = map[string]bool{}
	for _, f := range c.Flavors {
		if seen[f.Name] {
			return fmt.Errorf("duplicate flavor %q", f.Name)
		}
		if err := ValidateFlavor(f); err != nil {
			return err
		}
		seen[f.Name] = true
	}
	seen = map[string]bool{}
	claims := map[string]bool{w.Name: true}
	if c.StoragePool.SharedStorageClass != "" {
		if ReservedArtifactPVC(w.Name) {
			return errors.New("tenant.workspace_pvc.name is reserved for artifacts")
		}
		claims[PrivateArtifactsPVC], claims[PublicArtifactsReadOnlyPVC] = true, true
	}
	for _, d := range c.Datasets {
		if !IsLabel(d.Name) || seen[d.Name] || !IsName(d.PVCName) || claims[d.PVCName] || d.MountPath != "/data/"+d.Name || len(d.AllowedGroups) == 0 ||
			!validOptionalStorageSize(d.Size) || (d.StorageClass != "" && !IsName(d.StorageClass)) || !validCSI(d.CSI) {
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

func ValidateImage(image Image) error {
	if !IsLabel(image.Name) || strings.TrimSpace(image.Image) == "" || strings.ContainsAny(image.Image, " \r\n\t") {
		return fmt.Errorf("invalid image %q", image.Name)
	}
	ports := map[int]bool{}
	for _, port := range image.DefaultPorts {
		if port < 1024 || port > 65535 || ports[port] {
			return fmt.Errorf("image %q default_ports must be unique integers between 1024 and 65535", image.Name)
		}
		ports[port] = true
	}
	return nil
}

func ValidateFlavor(f api.FlavorInfo) error {
	if !validOptionalStorageSize(f.MaxSHMSize) || !validOptionalStorageSize(f.MaxScratchSize) {
		return fmt.Errorf("invalid max_shm_size or max_scratch_size for flavor %q", f.Name)
	}
	if f.CardMemoryMiB < 0 || f.HourlyRateMicros != nil && *f.HourlyRateMicros < 0 {
		return fmt.Errorf("invalid billing settings for flavor %q", f.Name)
	}
	if !IsLabel(f.Name) || !IsName(f.LocalQueue) || !positiveQuantity(f.CPU) || !positiveQuantity(f.Memory) ||
		f.GPU < 0 || f.GPUMemMiB < 0 || f.GPUCores < 0 || f.GPUCores > 100 || (f.GPU == 0 && (f.GPUMemMiB > 0 || f.GPUCores > 0)) || len(f.SupportedKinds) == 0 {
		return fmt.Errorf("invalid flavor %q", f.Name)
	}
	for _, k := range f.SupportedKinds {
		if k != api.KindJob && k != api.KindJobSet && k != api.KindDevPod && k != api.KindWorkflow {
			return fmt.Errorf("invalid workload kind %q in flavor %q", k, f.Name)
		}
	}
	switch f.IsolationProfile {
	case "", "shared-vgpu":
	case "exclusive-gpu", "mig":
		if f.GPU == 0 || f.GPUMemMiB != 0 || f.GPUCores != 0 || len(f.NodeSelector) == 0 {
			return fmt.Errorf("flavor %q requires GPU units and a node selector without HAMi slicing", f.Name)
		}
	default:
		return fmt.Errorf("invalid isolation profile in flavor %q", f.Name)
	}
	if (f.IsolationProfile == "mig" && (!strings.HasPrefix(f.MIGResource, "nvidia.com/mig-") || len(validation.IsQualifiedName(f.MIGResource)) != 0)) ||
		(f.IsolationProfile != "mig" && f.MIGResource != "") || (f.RuntimeClass != "" && !IsName(f.RuntimeClass)) {
		return fmt.Errorf("invalid MIG resource or runtime class in flavor %q", f.Name)
	}
	for key, value := range f.NodeSelector {
		if len(validation.IsQualifiedName(key)) != 0 || len(validation.IsValidLabelValue(value)) != 0 {
			return fmt.Errorf("invalid node selector in flavor %q", f.Name)
		}
	}
	for _, tol := range f.Tolerations {
		if (tol.Key != "" && len(validation.IsQualifiedName(tol.Key)) != 0) || (tol.Key == "" && tol.Operator != "Exists") ||
			(tol.Operator != "" && tol.Operator != "Equal" && tol.Operator != "Exists") ||
			(tol.Operator == "Exists" && tol.Value != "") || len(validation.IsValidLabelValue(tol.Value)) != 0 ||
			(tol.Effect != "" && tol.Effect != "NoSchedule" && tol.Effect != "PreferNoSchedule" && tol.Effect != "NoExecute") ||
			(tol.TolerationSeconds != nil && (tol.Effect != "NoExecute" || *tol.TolerationSeconds < 0)) {
			return fmt.Errorf("invalid toleration in flavor %q", f.Name)
		}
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
