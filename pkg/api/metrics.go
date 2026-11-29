package api

import "time"

type WorkloadMetrics struct {
	Name string       `json:"name"`
	Pods []PodMetrics `json:"pods"`
}

type PodMetrics struct {
	Pod    string         `json:"pod"`
	Sample *MetricsSample `json:"sample,omitempty"`
	Status string         `json:"status"`
}

type MetricsSample struct {
	Source                string    `json:"source"`
	SampledAt             time.Time `json:"sampled_at"`
	CPUMillicores         float64   `json:"cpu_millicores"`
	MemoryBytes           float64   `json:"memory_bytes"`
	GPUUtilizationPercent *float64  `json:"gpu_utilization_percent,omitempty"`
}
