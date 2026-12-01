package api

import "time"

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

type LedgerEntry struct {
	ID                 string    `json:"id"`
	TenantID           string    `json:"tenant_id"`
	EntryType          string    `json:"entry_type"`
	AmountMicros       int64     `json:"amount_micros"`
	BalanceAfterMicros int64     `json:"balance_after_micros"`
	ReferenceID        string    `json:"reference_id"`
	Note               string    `json:"note"`
	CreatedBy          string    `json:"created_by"`
	CreatedAt          time.Time `json:"created_at"`
}

type AuditEntry struct {
	ID        string    `json:"id"`
	Actor     string    `json:"actor"`
	Action    string    `json:"action"`
	Target    string    `json:"target"`
	Detail    string    `json:"detail"`
	CreatedAt time.Time `json:"created_at"`
}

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
