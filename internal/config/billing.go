package config

import (
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

type Billing struct {
	Mode               string            `yaml:"mode"`
	Currency           string            `yaml:"currency"`
	GracePeriodMinutes int               `yaml:"grace_period_minutes"`
	BlockDuringWarning bool              `yaml:"block_during_warning"`
	CardMemoryMiB      int64             `yaml:"card_memory_mib"`
	RateCard           api.UnitRates     `yaml:"rate_card"`
	WebhookSecrets     map[string]string `yaml:"webhook_secrets"`
}
