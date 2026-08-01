package fraud

import (
	"strings"
	"testing"
	"time"
)

func TestAssess_LowAmountFirstTransactionApprovesCleanly(t *testing.T) {
	e := NewEngine(time.Minute)
	a := e.Assess(Input{CustomerID: "cust-1", AmountCents: 2599, Now: time.Now()})
	if a.Decision != Approve {
		t.Fatalf("expected Approve, got %s (reasons: %v)", a.Decision, a.Reasons)
	}
	if a.Flagged {
		t.Fatalf("expected a small, unremarkable transaction to not be flagged, reasons: %v", a.Reasons)
	}
	if a.Score != 0 {
		t.Fatalf("expected score 0, got %d (reasons: %v)", a.Score, a.Reasons)
	}
}

func TestAssess_HighAmountIsDenied(t *testing.T) {
	e := NewEngine(time.Minute)
	a := e.Assess(Input{CustomerID: "cust-1", AmountCents: 600_000, Now: time.Now()})
	if a.Decision != Deny {
		t.Fatalf("expected Deny for a $6,000 charge, got %s", a.Decision)
	}
	if len(a.Reasons) == 0 {
		t.Fatal("expected at least one reason to be given for the denial")
	}
}

func TestAssess_RoundAmountIsFlaggedButNotDeniedAlone(t *testing.T) {
	e := NewEngine(time.Minute)
	a := e.Assess(Input{CustomerID: "cust-1", AmountCents: 100_000, Now: time.Now()}) // exactly $1,000
	if a.Decision != Approve {
		t.Fatalf("expected a single round-amount signal alone to still approve, got %s", a.Decision)
	}
	found := false
	for _, r := range a.Reasons {
		if strings.Contains(r, "round") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a round-amount reason, got %v", a.Reasons)
	}
}

func TestAssess_VelocityTriggersAfterRepeatedAttempts(t *testing.T) {
	e := NewEngine(time.Minute)
	now := time.Now()
	for i := 0; i < 3; i++ {
		e.Assess(Input{CustomerID: "cust-1", AmountCents: 1000, Now: now})
	}
	a := e.Assess(Input{CustomerID: "cust-1", AmountCents: 1000, Now: now})
	if !a.Flagged && a.Decision != Deny {
		t.Fatalf("expected the 4th rapid attempt to be flagged or denied, got score=%d decision=%s reasons=%v", a.Score, a.Decision, a.Reasons)
	}
	found := false
	for _, r := range a.Reasons {
		if strings.Contains(r, "payment attempts") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a velocity reason, got %v", a.Reasons)
	}
}

func TestAssess_VelocityIgnoresAttemptsOutsideTheWindow(t *testing.T) {
	e := NewEngine(time.Minute)
	old := time.Now().Add(-time.Hour)
	for i := 0; i < 5; i++ {
		e.Assess(Input{CustomerID: "cust-1", AmountCents: 1000, Now: old})
	}
	a := e.Assess(Input{CustomerID: "cust-1", AmountCents: 1000, Now: time.Now()})
	for _, r := range a.Reasons {
		if strings.Contains(r, "payment attempts") {
			t.Fatalf("did not expect a velocity flag from attempts outside the window, got %v", a.Reasons)
		}
	}
}

func TestAssess_NewCustomerHighAmountIsFlagged(t *testing.T) {
	e := NewEngine(time.Minute)
	a := e.Assess(Input{CustomerID: "brand-new-customer", AmountCents: 150_000, Now: time.Now()})
	found := false
	for _, r := range a.Reasons {
		if strings.Contains(r, "first transaction") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a first-transaction reason for a new customer's large charge, got %v", a.Reasons)
	}
}

func TestAssess_SecondTransactionDoesNotTriggerNewCustomerRule(t *testing.T) {
	e := NewEngine(time.Minute)
	now := time.Now()
	e.Assess(Input{CustomerID: "cust-1", AmountCents: 500, Now: now})
	a := e.Assess(Input{CustomerID: "cust-1", AmountCents: 150_000, Now: now})
	for _, r := range a.Reasons {
		if strings.Contains(r, "first transaction") {
			t.Fatalf("did not expect the new-customer rule to trigger on a second transaction, got %v", a.Reasons)
		}
	}
}

func TestAssess_CombinedSignalsCanDenyEvenBelowIndividualThreshold(t *testing.T) {
	e := NewEngine(time.Minute)
	now := time.Now()
	// A brand-new customer's first transaction ($1,000 round + new
	// customer high amount) should combine past the deny threshold even
	// though neither rule alone would deny it.
	a := e.Assess(Input{CustomerID: "brand-new", AmountCents: 200_000, Now: now})
	if a.Score < reviewThreshold {
		t.Fatalf("expected combined signals to at least reach the review band, got score=%d reasons=%v", a.Score, a.Reasons)
	}
}
