package config

import (
	"errors"
	"net/url"

	"k8s.io/utils/ptr"
)

type Metrics struct {
	Enabled          *bool   `yaml:"enabled"`
	PrometheusURL    string  `yaml:"prometheus_url"`
	IdleCPUThreshold float64 `yaml:"idle_cpu_threshold"`
	IdleGPUThreshold float64 `yaml:"idle_gpu_threshold"`
}

func (m Metrics) Collect() bool {
	return ptr.Deref(m.Enabled, true)
}

func (m Metrics) validate() error {
	if m.PrometheusURL != "" {
		u, err := url.Parse(m.PrometheusURL)
		if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("metrics.prometheus_url must be an HTTP(S) URL without credentials, query, or fragment")
		}
	}
	if err := validateIdleCPU(m.IdleCPUThreshold); err != nil {
		return err
	}
	return validateIdleGPU(m.IdleGPUThreshold)
}
