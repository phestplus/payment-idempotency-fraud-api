// Package payment holds the domain types shared across the idempotency
// store, fraud engine, processor, and audit log.
package payment

import "time"

type CreateRequest struct {
	CustomerID  string `json:"customer_id"`
	AmountCents int64  `json:"amount_cents"`
	Currency    string `json:"currency"`
	// CardLast4 is a mock field, never a real card number. See the
	// project README for the no-real-payment-data disclaimer.
	CardLast4 string `json:"card_last4"`
}

const (
	StatusApproved          = "approved"
	StatusDeclinedFraud     = "declined_fraud"
	StatusDeclinedProcessor = "declined_processor"
)

type Payment struct {
	ID             string    `json:"id"`
	IdempotencyKey string    `json:"idempotency_key"`
	CustomerID     string    `json:"customer_id"`
	AmountCents    int64     `json:"amount_cents"`
	Currency       string    `json:"currency"`
	Status         string    `json:"status"`
	FraudScore     int       `json:"fraud_score"`
	FraudFlagged   bool      `json:"fraud_flagged"`
	FraudReasons   []string  `json:"fraud_reasons,omitempty"`
	DeclineReason  string    `json:"decline_reason,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
}
