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
	GroupID          string             `json:"group_id"`
	DisplayName      string             `json:"display_name"`
	Mode             string             `json:"mode"`
	Currency         string             `json:"currency"`
	BillingState     string             `json:"billing_state"`
	BalanceMicros    int64              `json:"balance_micros"`
	MonthSpendMicros int64              `json:"month_spend_micros"`
	TotalSpendMicros int64              `json:"total_spend_micros"`
	WarningSince     *time.Time         `json:"warning_since,omitempty"`
	Breakdown        []BillingBreakdown `json:"breakdown"`
}

// GroupBilling is one group's standing in the admin billing summary.
type GroupBilling struct {
	ID               string  `json:"group_id"`
	DisplayName      string  `json:"display_name"`
	BillingState     string  `json:"billing_state"`
	BalanceMicros    int64   `json:"balance_micros"`
	TopupMicros      int64   `json:"topup_micros"`
	MonthSpendMicros int64   `json:"month_spend_micros"`
	TotalSpendMicros int64   `json:"total_spend_micros"`
	GPUHours         float64 `json:"gpu_hours"`
}

// MaxRateMicros is the largest amount a rate may hold. It is the largest integer a browser
// keeps exact, so a rate never arrives rounded in the console and is never saved rounded from it.
const MaxRateMicros int64 = 1<<53 - 1

type UnitRates struct {
	CPUCoreHourMicros   int64 `json:"cpu_core_hour_micros" yaml:"cpu_core_hour_micros"`
	MemoryGiBHourMicros int64 `json:"memory_gib_hour_micros" yaml:"memory_gib_hour_micros"`
	GPUHourMicros       int64 `json:"gpu_hour_micros" yaml:"gpu_hour_micros"`
	StorageGiBDayMicros int64 `json:"storage_gib_day_micros" yaml:"storage_gib_day_micros"`
}

// WithinRange reports whether every unit rate is between zero and MaxRateMicros.
func (r UnitRates) WithinRange() bool {
	for _, rate := range []int64{r.CPUCoreHourMicros, r.MemoryGiBHourMicros, r.GPUHourMicros, r.StorageGiBDayMicros} {
		if rate < 0 || rate > MaxRateMicros {
			return false
		}
	}
	return true
}
