package api

import (
	"time"
)

type BillingUsage struct {
	Buckets []UsageBucket `json:"buckets"`
}

type UsageBucket struct {
	ID           string    `json:"id"`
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
