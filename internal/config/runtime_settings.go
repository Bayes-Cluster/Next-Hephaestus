package config

import (
	"errors"
	"fmt"
	"math"
	"net"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	runtimeDefaultKey = "server.devpod_max_runtime_minutes"
	runtimeLimitKey   = "server.devpod_max_runtime_limit_minutes"
)

var (
	errPatchBytes    = errors.New("invalid server listen_addr, max_patch_bytes, or shutdown_timeout")
	errIdleRange     = errors.New("invalid DevPod idle timeout or reaper interval")
	errGitRequired   = errors.New("git requires init_image and allowed_hosts")
	errStorageSize   = errors.New("invalid server max_shm_size or max_scratch_size")
	errIdleThreshold = errors.New("metrics idle thresholds require non-negative CPU millicores and GPU percent between 0 and 100")
)

func (c *Config) ValidateRuntimeSetting(key string) error {
	switch key {
	case "git.allowed_hosts":
		if len(c.Git.AllowedHosts) == 0 {
			return errGitRequired
		}
		return validateGitHosts(c.Git.AllowedHosts)
	case "git.credential_hosts":
		return validateGitHosts(c.Git.CredentialHosts)
	case "server.max_shm_size":
		if !validOptionalStorageSize(c.Server.MaxSHMSize) {
			return errStorageSize
		}
	case "server.max_scratch_size":
		if !validOptionalStorageSize(c.Server.MaxScratchSize) {
			return errStorageSize
		}
	case "server.max_patch_bytes":
		if c.Server.MaxPatchBytes <= 0 || c.Server.MaxPatchBytes > MaxConfigMapBytes {
			return errPatchBytes
		}
	case "server.devpod_idle_timeout_minutes", "server.devpod_max_idle_timeout_minutes":
		if c.Server.DevPodIdleTimeoutMinutes < 1 || c.Server.DevPodMaxIdleTimeoutMinutes < c.Server.DevPodIdleTimeoutMinutes ||
			c.Server.DevPodMaxIdleTimeoutMinutes > 525600 {
			return errIdleRange
		}
	case runtimeDefaultKey, runtimeLimitKey:
		// A default of zero leaves the limit to each DevPod.
		if c.Server.DevPodMaxRuntimeMinutes < 0 || c.Server.DevPodMaxRuntimeLimitMinutes < 1 ||
			c.Server.DevPodMaxRuntimeLimitMinutes < c.Server.DevPodMaxRuntimeMinutes || c.Server.DevPodMaxRuntimeLimitMinutes > 525600 {
			return errors.New("invalid DevPod maximum runtime: the default must not exceed the limit, and the limit must be between 1 and 525600 minutes")
		}
	case "workload.finished_ttl_seconds":
		if c.Workload.FinishedTTLSeconds <= 0 {
			return errors.New("workload.finished_ttl_seconds must be positive")
		}
	case "metrics.idle_cpu_threshold":
		return validateIdleCPU(c.Metrics.IdleCPUThreshold)
	case "metrics.idle_gpu_threshold":
		return validateIdleGPU(c.Metrics.IdleGPUThreshold)
	default:
		return fmt.Errorf("unknown runtime setting %q", key)
	}
	return nil
}

func validateGitHosts(hosts []string) error {
	for _, host := range hosts {
		if net.ParseIP(host) == nil && (len(validation.IsDNS1123Subdomain(host)) != 0 || strings.Contains(host, "..")) {
			return fmt.Errorf("invalid Git hostname %q", host)
		}
	}
	return nil
}

func validateIdleCPU(cpu float64) error {
	if math.IsNaN(cpu) || math.IsInf(cpu, 0) || cpu < 0 {
		return errIdleThreshold
	}
	return nil
}

func validateIdleGPU(gpu float64) error {
	if math.IsNaN(gpu) || gpu < 0 || gpu > 100 {
		return errIdleThreshold
	}
	return nil
}
