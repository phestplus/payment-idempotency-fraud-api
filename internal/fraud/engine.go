// Package fraud scores a payment attempt using explainable rules rather
// than a trained model.
//
// Rules rather than ML, deliberately. A rule producing "declined: amount
// $12,000 exceeds the $5,000 high-value threshold" is something a support
// agent can read to a customer, a regulator can audit, and anyone can
// reproduce by hand. A model would need labeled fraud data this project doesn't
// have, a training and evaluation pipeline, and a way to explain a score
// nobody can point to a single readable reason for. Rules also run in
// microseconds with no serving infrastructure. The honest trade-off: rules
// only catch patterns someone thought to write down in advance, they won't
// generalize to a genuinely novel fraud pattern the way a trained model
// might.
package fraud

import (
	"fmt"
	"sync"
	"time"
)

type Decision string

const (
	Approve Decision = "approve"
	Deny    Decision = "deny"
)

const (
	reviewThreshold = 30
	denyThreshold   = 70
)

type Input struct {
	CustomerID  string
	AmountCents int64
	Now         time.Time
}

type Assessment struct {
	Score int
	// Decision drives whether the processor actually charges the card:
	// Approve or Deny. Flagged is a softer, informational signal (the
	// score landed in the review band without being high enough to deny
	// outright), the payment still goes through, but it's worth a human
	// looking at.
	Decision Decision
	Flagged  bool
	Reasons  []string
}

// Engine tracks recent attempts per customer so the velocity and
// new-customer rules have something to check against. A single mutex
// guards that history, the same simplicity trade-off documented for the
// rate limiter in api-gateway-circuit-breaker: fine at this scale, would
// need sharding or a shared store to run as multiple replicas.
type Engine struct {
	mu             sync.Mutex
	history        map[string][]time.Time
	velocityWindow time.Duration
}

func NewEngine(velocityWindow time.Duration) *Engine {
	return &Engine{
		history:        make(map[string][]time.Time),
		velocityWindow: velocityWindow,
	}
}

func (e *Engine) Assess(in Input) Assessment {
	var score int
	var reasons []string

	if pts, reason, hit := ruleHighAmount(in); hit {
		score += pts
		reasons = append(reasons, reason)
	}
	if pts, reason, hit := ruleRoundAmount(in); hit {
		score += pts
		reasons = append(reasons, reason)
	}
	if pts, reason, hit := e.ruleVelocity(in); hit {
		score += pts
		reasons = append(reasons, reason)
	}
	if pts, reason, hit := e.ruleNewCustomerHighAmount(in); hit {
		score += pts
		reasons = append(reasons, reason)
	}

	e.recordAttempt(in.CustomerID, in.Now)

	decision := Approve
	flagged := false
	switch {
	case score >= denyThreshold:
		decision = Deny
	case score >= reviewThreshold:
		flagged = true
	}

	return Assessment{Score: score, Decision: decision, Flagged: flagged, Reasons: reasons}
}

func (e *Engine) recordAttempt(customerID string, at time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.history[customerID] = append(e.history[customerID], at)
}

// ruleVelocity flags a customer making unusually many attempts in a short
// window, a classic card-testing pattern (an attacker trying many small
// charges to find a card that works).
func (e *Engine) ruleVelocity(in Input) (points int, reason string, hit bool) {
	e.mu.Lock()
	defer e.mu.Unlock()

	cutoff := in.Now.Add(-e.velocityWindow)
	count := 0
	for _, t := range e.history[in.CustomerID] {
		if t.After(cutoff) {
			count++
		}
	}
	const velocityThreshold = 3
	if count >= velocityThreshold {
		return 35, formatVelocityReason(count, e.velocityWindow), true
	}
	return 0, "", false
}

// ruleNewCustomerHighAmount flags a customer's very first transaction
// being unusually large, a common signal in real fraud systems: a
// legitimate customer's spending usually ramps up, a stolen card is often
// tested with one large purchase.
func (e *Engine) ruleNewCustomerHighAmount(in Input) (points int, reason string, hit bool) {
	e.mu.Lock()
	isFirst := len(e.history[in.CustomerID]) == 0
	e.mu.Unlock()

	const newCustomerAmountThresholdCents = 100_000 // $1,000.00
	if isFirst && in.AmountCents > newCustomerAmountThresholdCents {
		return 25, "first transaction from this customer exceeds $1,000.00", true
	}
	return 0, "", false
}

func formatVelocityReason(count int, window time.Duration) string {
	return fmt.Sprintf("%d payment attempts from this customer in the last %s", count, window)
}

func ruleHighAmount(in Input) (points int, reason string, hit bool) {
	const highAmountThresholdCents = 500_000 // $5,000.00
	if in.AmountCents > highAmountThresholdCents {
		return 50, "amount exceeds the $5,000.00 high-value threshold", true
	}
	return 0, "", false
}

func ruleRoundAmount(in Input) (points int, reason string, hit bool) {
	const oneThousandCents = 100_000
	if in.AmountCents >= oneThousandCents && in.AmountCents%oneThousandCents == 0 {
		return 15, "amount is a suspiciously round number", true
	}
	return 0, "", false
}
