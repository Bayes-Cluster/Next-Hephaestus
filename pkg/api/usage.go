package api

import (
	"time"
)

type BillingUsage struct {
	Buckets  []UsageBucket `json:"buckets"`
	Currency string        `json:"currency,omitempty"`
}

type DailyBillingUsage struct {
	Daily []DailyUsage `json:"daily"`
}

type DailyUsage struct {
	Day        time.Time `json:"day"`
	CostMicros int64     `json:"cost_micros"`
	GPUHours   float64   `json:"gpu_hours"`
}

// UsageBucket is one minute of a workload. TenantID names the member that ran it and GroupID
// the group that paid for it.
type UsageBucket struct {
	ID           string    `json:"id"`
	TenantID     string    `json:"tenant_id,omitempty"`
	GroupID      string    `json:"group_id,omitempty"`
	WorkloadUID  string    `json:"workload_uid"`
	WorkloadKind string    `json:"workload_kind"`
	WorkloadName string    `json:"workload_name"`
	Flavor       string    `json:"flavor"`
	BucketStart  time.Time `json:"bucket_start"`
	CPUMillis    int64     `json:"cpu_millis"`
	MemoryMiB    int64     `json:"memory_mib"`
	VGPUFraction float64   `json:"vgpu_fraction"`
	StorageGiB   float64   `json:"storage_gib"`
	CostMicros   int64     `json:"cost_micros"`
}
