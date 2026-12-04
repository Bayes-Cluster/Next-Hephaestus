package api

import "time"

type GroupMembership struct {
	ID      string `json:"id"`
	Role    string `json:"role"`
	Default bool   `json:"default"`
}

// Group owns the balance, the ClusterQueue and the dataset allowlist that its members'
// workloads use.
type Group struct {
	ID                 string        `json:"id"`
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

type CreateGroupRequest struct {
	ID string `json:"id"`
}

type GroupPatch struct {
	ClusterQueue         *string   `json:"cluster_queue"`
	Cohort               *string   `json:"cohort"`
	AllowedDatasets      *[]string `json:"allowed_datasets"`
	ResetAllowedDatasets bool      `json:"reset_allowed_datasets,omitempty"`
}

type SetGroupMemberRequest struct {
	Role string `json:"role"`
}
