package audit

import (
	"sync"
	"testing"
	"time"
)

func TestRecordAndForCustomer(t *testing.T) {
	l := NewLog()
	l.Record(Entry{Timestamp: time.Now(), PaymentID: "pay_1", CustomerID: "cust-1", Decision: "approve"})
	l.Record(Entry{Timestamp: time.Now(), PaymentID: "pay_2", CustomerID: "cust-2", Decision: "deny"})
	l.Record(Entry{Timestamp: time.Now(), PaymentID: "pay_3", CustomerID: "cust-1", Decision: "approve"})

	entries := l.ForCustomer("cust-1")
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries for cust-1, got %d", len(entries))
	}
}

func TestForCustomer_UnknownCustomerReturnsEmpty(t *testing.T) {
	l := NewLog()
	entries := l.ForCustomer("nobody")
	if len(entries) != 0 {
		t.Fatalf("expected an empty slice for an unknown customer, got %d entries", len(entries))
	}
}

func TestRecord_SafeForConcurrentUse(t *testing.T) {
	l := NewLog()
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l.Record(Entry{CustomerID: "cust-1"})
		}()
	}
	wg.Wait()
	if got := len(l.ForCustomer("cust-1")); got != 100 {
		t.Fatalf("expected 100 recorded entries, got %d", got)
	}
}
