package api

import (
	"time"
)

type AdminTenantInfo struct {
	AvatarState
	MaxStorage         string     `json:"max_storage,omitempty"`
	MaxVolumes         *int       `json:"max_volumes,omitempty"`
	ID                 string     `json:"id"`
	Issuer             string     `json:"issuer"`
	Subject            string     `json:"subject"`
	Username           string     `json:"username"`
	Email              string     `json:"email"`
	Namespace          string     `json:"namespace"`
	AuthSource         string     `json:"auth_source"`
	GiteaSourceID      int64      `json:"gitea_source_id"`
	Status             string     `json:"status"`
	Role               string     `json:"role"`
	ClusterQueue       string     `json:"cluster_queue"`
	Cohort             string     `json:"cohort"`
	AllowedDatasets    []string   `json:"allowed_datasets"`
	DatasetsOverridden bool       `json:"datasets_overridden"`
	IsolationProfile   string     `json:"isolation_profile"`
	BillingState       string     `json:"billing_state"`
	BalanceMicros      int64      `json:"balance_micros"`
	WarningSince       *time.Time `json:"-"`
	CreatedAt          time.Time  `json:"created_at"`
	LastSeenAt         *time.Time `json:"last_seen_at"`

	PublicApprovalExempt bool `json:"public_approval_exempt"`
}

type TenantPatch struct {
	MaxStorage           *string   `json:"max_storage,omitempty"`
	MaxVolumes           *int      `json:"max_volumes,omitempty"`
	ResetMaxVolumes      bool      `json:"reset_max_volumes,omitempty"`
	Status               *string   `json:"status"`
	Role                 *string   `json:"role"`
	ClusterQueue         *string   `json:"cluster_queue"`
	Cohort               *string   `json:"cohort"`
	AllowedDatasets      *[]string `json:"allowed_datasets"`
	ResetAllowedDatasets bool      `json:"reset_allowed_datasets,omitempty"`
	IsolationProfile     *string   `json:"isolation_profile"`
}
