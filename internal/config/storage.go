package config

import (
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/utils/ptr"
)

type StorageClass struct {
	Name           string   `yaml:"name" json:"name"`
	AccessModes    []string `yaml:"access_modes" json:"access_modes"`
	AllowExpansion bool     `yaml:"allow_expansion" json:"allow_expansion"`
	Default        bool     `yaml:"default" json:"default"`
	Description    string   `yaml:"description" json:"description"`
}

type StoragePool struct {
	SharedStorageClass          string `yaml:"shared_storage_class"`
	PrivateArtifactsDefaultSize string `yaml:"private_artifacts_default_size"`
	RequirePublicApproval       *bool  `yaml:"require_public_approval"`
}

const (
	PrivateArtifactsPVC        = "private-artifacts-pvc"
	PublicArtifactsReadOnlyPVC = "public-artifacts-ro"
)

func ReservedArtifactPVC(name string) bool {
	return name == PrivateArtifactsPVC || name == PublicArtifactsReadOnlyPVC
}

func (p StoragePool) PrivateSize() string {
	if p.PrivateArtifactsDefaultSize == "" {
		return "50Gi"
	}
	return p.PrivateArtifactsDefaultSize
}

func (p StoragePool) ApprovalRequired() bool {
	return ptr.Deref(p.RequirePublicApproval, true)
}

func (p StoragePool) validate() error {
	if p.SharedStorageClass != "" && !IsName(p.SharedStorageClass) || !validStorageSize(p.PrivateSize()) {
		return errors.New("invalid storage_pool")
	}
	return nil
}

func StorageQuantity(value string) (resource.Quantity, error) {
	invalid := errors.New("size must represent a positive whole number of bytes")
	// Bound the work done by the quantity parser on untrusted decimal exponents.
	if len(value) > 128 {
		return resource.Quantity{}, invalid
	}
	if i := strings.LastIndexAny(value, "eE"); i >= 0 {
		if suffix := value[i+1:]; suffix != "" && suffix != "i" {
			exponent, err := strconv.Atoi(suffix)
			if err != nil || exponent < -128 || exponent > 128 {
				return resource.Quantity{}, invalid
			}
		}
	}
	q, err := resource.ParseQuantity(value)
	if err == nil && q.Sign() > 0 {
		decimal := q.DeepCopy()
		bytes, ok := new(big.Rat).SetString(decimal.AsDec().String())
		if ok && bytes.IsInt() && bytes.Num().IsInt64() {
			return q, nil
		}
	}
	return resource.Quantity{}, invalid
}

func validStorageSize(value string) bool {
	_, err := StorageQuantity(value)
	return err == nil
}

func validOptionalStorageSize(value string) bool {
	return value == "" || validStorageSize(value)
}

func validCSI(c *StaticCSI) bool {
	return c == nil || IsName(c.Driver) && (c.SecretName == "" && c.SecretNamespace == "" ||
		IsName(c.SecretName) && IsLabel(c.SecretNamespace))
}

func (t Tenant) validateStorage() error {
	if max := ptr.Deref(t.MaxVolumes, 10); !validOptionalStorageSize(t.MaxStorage) || max < 0 || max > 2147483647 {
		return errors.New("invalid tenant max_storage or max_volumes")
	}
	seen := map[string]bool{}
	hasDefault := false
	for _, class := range t.StorageClasses {
		if !IsName(class.Name) || seen[class.Name] || len(class.AccessModes) == 0 || class.Default && hasDefault {
			return fmt.Errorf("invalid or duplicate StorageClass profile %q", class.Name)
		}
		seen[class.Name], hasDefault = true, hasDefault || class.Default
		modes := map[string]bool{}
		for _, mode := range class.AccessModes {
			if modes[mode] || !slices.Contains([]string{"ReadWriteOnce", "ReadWriteOncePod", "ReadWriteMany", "ReadOnlyMany"}, mode) {
				return fmt.Errorf("invalid or duplicate access mode %q for StorageClass %q", mode, class.Name)
			}
			modes[mode] = true
		}
	}
	return nil
}

func (t Tenant) StorageClass(name string) (StorageClass, bool) {
	for _, class := range t.StorageClasses {
		if class.Name == name || name == "" && class.Default {
			return class, true
		}
	}
	return StorageClass{}, false
}

func (t Tenant) StorageLimits(override api.AdminTenantInfo) (resource.Quantity, int) {
	size := override.MaxStorage
	if size == "" {
		size = t.MaxStorage
	}
	if size == "" {
		size = "200Gi"
	}
	return resource.MustParse(size), ptr.Deref(override.MaxVolumes, ptr.Deref(t.MaxVolumes, 10))
}
