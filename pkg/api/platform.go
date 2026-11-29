package api

import (
	"encoding/json"
	"time"
)

const RateVersionAnnotation = "next-hephaestus.io/rate-version"

type RateCard struct {
	UnitRates
	Currency string `json:"currency"`
}

type RateCardVersion struct {
	RateCard
	Version     int64             `json:"version"`
	FlavorRates map[string]*int64 `json:"flavor_rates"`
	CreatedBy   string            `json:"created_by"`
	CreatedAt   time.Time         `json:"created_at"`
}

type PlatformEvent struct {
	ID           int64           `json:"id"`
	Kind         string          `json:"kind"`
	ResourceKind string          `json:"resource_kind"`
	ResourceName string          `json:"resource_name"`
	Severity     string          `json:"severity"`
	Title        string          `json:"title"`
	Message      string          `json:"message"`
	Metadata     json.RawMessage `json:"metadata"`
	CreatedAt    time.Time       `json:"created_at"`
}
