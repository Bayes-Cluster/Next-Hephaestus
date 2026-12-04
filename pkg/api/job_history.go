package api

import "time"

// JobRecord is the durable history of one Kubernetes workload UID.
type JobRecord struct {
	CloneConfig           *WorkloadCloneConfig `json:"clone_config,omitempty"`
	StoppedPodUID         string               `json:"stoppedPodUid,omitempty"`
	PodOwnerKey           string               `json:"podOwnerKey,omitempty"`
	InitialSnapshot       bool                 `json:"initialSnapshot,omitempty"`
	ObservedAt            time.Time            `json:"observedAt,omitempty"`
	ExitUnavailableReason string               `json:"exitUnavailableReason,omitempty"`
	UID                   string               `json:"uid"`
	TenantID              string               `json:"tenantId"`
	Group                 string               `json:"group"`
	Namespace             string               `json:"namespace"`
	Name                  string               `json:"name"`
	Kind                  string               `json:"kind"`
	Flavor                string               `json:"flavor,omitempty"`
	Status                string               `json:"status"`
	Terminal              bool                 `json:"terminal"`
	Reason                string               `json:"reason,omitempty"`
	ExitCode              *int32               `json:"exitCode,omitempty"`
	RunDirectory          string               `json:"runDirectory,omitempty"`
	CreatedAt             time.Time            `json:"createdAt"`
	StartedAt             *time.Time           `json:"startedAt,omitempty"`
	FinishedAt            *time.Time           `json:"finishedAt,omitempty"`
	Revision              string               `json:"-"`
	DeletedAt             *time.Time           `json:"deletedAt,omitempty"`
	LastStoppedAt         *time.Time           `json:"lastStoppedAt,omitempty"`
	LastStopReason        string               `json:"lastStopReason,omitempty"`
}
