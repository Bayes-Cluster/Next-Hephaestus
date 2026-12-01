package config

type Web struct {
	PublicURL               string   `yaml:"public_url"`
	ProxyWildcardDomain     string   `yaml:"proxy_wildcard_domain"`
	SigningKey              string   `yaml:"signing_key"`
	PreviousSigningKeys     []string `yaml:"previous_signing_keys"`
	HAMiSchedulerMetricsURL string   `yaml:"hami_scheduler_metrics_url"`
	HAMiDeviceMetricsURL    string   `yaml:"hami_device_metrics_url"`
}

type Directory struct {
	Gitea Gitea `yaml:"gitea"`
}

type Gitea struct {
	URL        string `yaml:"url"`
	PublicURL  string `yaml:"public_url"`
	AdminToken string `yaml:"admin_token"`
}
