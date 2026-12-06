package api

import "time"

type GroupMembership struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	Default     bool   `json:"default"`
	Status      string `json:"status"`
}

// Group owns the balance, the ClusterQueue and the dataset allowlist that its members'
// workloads use. Its ID is derived from the display name at creation and never changes. An
// archived group refuses new workloads but keeps its history and its running workloads.
type Group struct {
	ID                 string        `json:"id"`
	DisplayName        string        `json:"display_name"`
	Description        string        `json:"description"`
	Status             string        `json:"status"`
	ClusterQueue       string        `json:"cluster_queue"`
	Cohort             string        `json:"cohort"`
	AllowedDatasets    []string      `json:"allowed_datasets"`
	DatasetsOverridden bool          `json:"datasets_overridden"`
	BillingState       string        `json:"billing_state"`
	BalanceMicros      int64         `json:"balance_micros"`
	WarningSince       *time.Time    `json:"-"`
	Members            []GroupMember `json:"members"`
}

type GroupMember struct {
	TenantID string `json:"tenant_id"`
	Username string `json:"username"`
	Role     string `json:"role"`
}

// GroupMemberCandidate is one active tenant a group administrator may add to their group,
// found by a username prefix search.
type GroupMemberCandidate struct {
	ID       string `json:"id"`
	Username string `json:"username"`
}

// CreateGroupRequest names a new group. The server derives its ID from the display name.
type CreateGroupRequest struct {
	DisplayName string `json:"display_name"`
	Description string `json:"description"`
}

// GroupPatch changes a group. A field left out keeps its value; the audit entry records only
// the fields that were set. Status moves a group between active and archived.
type GroupPatch struct {
	DisplayName          *string   `json:"display_name,omitempty"`
	Description          *string   `json:"description,omitempty"`
	Status               *string   `json:"status,omitempty"`
	ClusterQueue         *string   `json:"cluster_queue,omitempty"`
	Cohort               *string   `json:"cohort,omitempty"`
	AllowedDatasets      *[]string `json:"allowed_datasets,omitempty"`
	ResetAllowedDatasets bool      `json:"reset_allowed_datasets,omitempty"`
}

type SetGroupMemberRequest struct {
	Role string `json:"role"`
}

// AdminOptions lists what an administrator picks from when binding a group: every ClusterQueue
// in the cluster with its cohort, the queue an unbound group routes to, and the isolation
// profiles a tenant or a flavor can be restricted to.
type AdminOptions struct {
	ClusterQueues       []ClusterQueueOption `json:"cluster_queues"`
	DefaultClusterQueue string               `json:"default_cluster_queue"`
	IsolationProfiles   []string             `json:"isolation_profiles"`
}

// ClusterQueueOption names a ClusterQueue in the cluster and the cohort it belongs to.
type ClusterQueueOption struct {
	Name   string `json:"name"`
	Cohort string `json:"cohort"`
}
