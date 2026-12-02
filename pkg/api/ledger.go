package api

import (
	"time"
)

type BillingLedger struct {
	Entries []LedgerEntry `json:"entries"`
	Total   int           `json:"total"`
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
