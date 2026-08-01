// Package audit keeps an append-only record of every decision the
// payment API makes: approved, declined for fraud, declined by the
// processor, or replayed from an idempotency key. Payment APIs need this
// for real reasons, disputes and chargebacks need a record of why a
// charge went through, and a denied customer needs an answer for why.
package audit

import (
	"sync"
	"time"
)

type Entry struct {
	Timestamp         time.Time `json:"timestamp"`
	PaymentID         string    `json:"payment_id"`
	IdempotencyKey    string    `json:"idempotency_key"`
	CustomerID        string    `json:"customer_id"`
	AmountCents       int64     `json:"amount_cents"`
	Decision          string    `json:"decision"`
	FraudScore        int       `json:"fraud_score"`
	FraudFlagged      bool      `json:"fraud_flagged"`
	FraudReasons      []string  `json:"fraud_reasons,omitempty"`
	Replayed          bool      `json:"replayed"`
	ProcessorDeclined bool      `json:"processor_declined"`
}

// Log is append-only: there is deliberately no method to modify or remove
// an entry once written. A real system would back this with a database
// that enforces the same thing at the storage layer, an in-memory slice is
// enough to demonstrate the API shape.
type Log struct {
	mu      sync.Mutex
	entries []Entry
}

func NewLog() *Log {
	return &Log{}
}

func (l *Log) Record(e Entry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, e)
}

func (l *Log) ForCustomer(customerID string) []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Entry, 0)
	for _, e := range l.entries {
		if e.CustomerID == customerID {
			out = append(out, e)
		}
	}
	return out
}
