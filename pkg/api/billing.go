package api

import (
	"time"
)

type BillingBreakdown struct {
	Flavor         string  `json:"flavor"`
	Kind           string  `json:"kind"`
	CPUCoreHours   float64 `json:"cpu_core_hours"`
	MemoryGiBHours float64 `json:"memory_gib_hours"`
	GPUHours       float64 `json:"gpu_hours"`
	CostMicros     int64   `json:"cost_micros"`
}

type BillingSummary struct {
	Mode             string             `json:"mode"`
	Currency         string             `json:"currency"`
	BillingState     string             `json:"billing_state"`
	BalanceMicros    int64              `json:"balance_micros"`
	MonthSpendMicros int64              `json:"month_spend_micros"`
	TotalSpendMicros int64              `json:"total_spend_micros"`
	WarningSince     *time.Time         `json:"warning_since"`
	Breakdown        []BillingBreakdown `json:"breakdown"`
}

type UnitRates struct {
	CPUCoreHourMicros   int64 `json:"cpu_core_hour_micros" yaml:"cpu_core_hour_micros"`
	MemoryGiBHourMicros int64 `json:"memory_gib_hour_micros" yaml:"memory_gib_hour_micros"`
	GPUHourMicros       int64 `json:"gpu_hour_micros" yaml:"gpu_hour_micros"`
	StorageGiBDayMicros int64 `json:"storage_gib_day_micros" yaml:"storage_gib_day_micros"`
}
