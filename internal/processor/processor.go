// Package processor simulates the actual card network call a real payment
// API would make. It never talks to a real processor and never touches
// real card data, see the project README for the mock-data-only
// disclaimer.
package processor

import "time"

type Result struct {
	Approved      bool
	DeclineReason string
}

type Processor struct{}

func New() *Processor {
	return &Processor{}
}

// Charge simulates the latency and possible outcomes of a real card
// network call. cardLast4 "0002" always declines, mirroring the
// well-known convention real processors like Stripe use for test cards
// ending in specific digits, so a decline path is reachable
// deterministically in tests and the simulation instead of only by chance.
func (p *Processor) Charge(amountCents int64, cardLast4 string) Result {
	time.Sleep(20 * time.Millisecond)

	if cardLast4 == "0002" {
		return Result{Approved: false, DeclineReason: "processor_declined: insufficient funds (simulated)"}
	}
	return Result{Approved: true}
}
