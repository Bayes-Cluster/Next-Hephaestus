package api

import (
	"time"
)

type BillingLedger struct {
	Entries  []LedgerEntry `json:"entries"`
	Total    int           `json:"total"`
	Currency string        `json:"currency,omitempty"`
}

// LedgerEntry is one movement of a group's balance. TenantID names the member whose usage or
// action produced it and is empty when no member caused it.
type LedgerEntry struct {
	ID                 string    `json:"id"`
	GroupID            string    `json:"group_id"`
	TenantID           string    `json:"tenant_id,omitempty"`
	Username           string    `json:"username,omitempty"`
	EntryType          string    `json:"entry_type"`
	AmountMicros       int64     `json:"amount_micros"`
	BalanceAfterMicros int64     `json:"balance_after_micros"`
	ReferenceID        string    `json:"reference_id"`
	Note               string    `json:"note"`
	CreatedBy          string    `json:"created_by"`
	CreatedAt          time.Time `json:"created_at"`
}
