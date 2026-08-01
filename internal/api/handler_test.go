package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/phestplus/payment-idempotency-fraud-api/internal/audit"
	"github.com/phestplus/payment-idempotency-fraud-api/internal/fraud"
	"github.com/phestplus/payment-idempotency-fraud-api/internal/idempotency"
	"github.com/phestplus/payment-idempotency-fraud-api/internal/payment"
	"github.com/phestplus/payment-idempotency-fraud-api/internal/processor"
)

type countingCharger struct {
	calls   int64
	decline bool
}

func (c *countingCharger) Charge(amountCents int64, cardLast4 string) processor.Result {
	atomic.AddInt64(&c.calls, 1)
	if c.decline {
		return processor.Result{Approved: false, DeclineReason: "simulated decline"}
	}
	return processor.Result{Approved: true}
}

func newTestHandler(charger Charger) *Handler {
	var n int64
	idGen := func() string {
		id := atomic.AddInt64(&n, 1)
		return fmt.Sprintf("pay_test_%d", id)
	}
	return NewHandler(idempotency.NewStore(), fraud.NewEngine(time.Minute), charger, audit.NewLog(), idGen)
}

func postPayment(t *testing.T, mux *http.ServeMux, idemKey string, req payment.CreateRequest) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("failed to marshal request: %v", err)
	}
	httpReq := httptest.NewRequest(http.MethodPost, "/payments", bytes.NewReader(body))
	if idemKey != "" {
		httpReq.Header.Set("Idempotency-Key", idemKey)
	}
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httpReq)
	return rr
}

func TestCreatePayment_RequiresIdempotencyKey(t *testing.T) {
	h := newTestHandler(&countingCharger{})
	mux := http.NewServeMux()
	h.Register(mux)

	rr := postPayment(t, mux, "", payment.CreateRequest{CustomerID: "c1", AmountCents: 1000, Currency: "usd"})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without an idempotency key, got %d", rr.Code)
	}
}

func TestCreatePayment_RequiresValidFields(t *testing.T) {
	h := newTestHandler(&countingCharger{})
	mux := http.NewServeMux()
	h.Register(mux)

	rr := postPayment(t, mux, "key-1", payment.CreateRequest{CustomerID: "", AmountCents: 0, Currency: ""})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing required fields, got %d", rr.Code)
	}
}

func TestCreatePayment_ApprovesALegitimatePayment(t *testing.T) {
	h := newTestHandler(&countingCharger{})
	mux := http.NewServeMux()
	h.Register(mux)

	rr := postPayment(t, mux, "key-1", payment.CreateRequest{CustomerID: "c1", AmountCents: 2599, Currency: "usd", CardLast4: "4242"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}
	var p payment.Payment
	json.Unmarshal(rr.Body.Bytes(), &p)
	if p.Status != payment.StatusApproved {
		t.Fatalf("expected status approved, got %q", p.Status)
	}
}

func TestCreatePayment_FraudDenialNeverCallsTheProcessor(t *testing.T) {
	charger := &countingCharger{}
	h := newTestHandler(charger)
	mux := http.NewServeMux()
	h.Register(mux)

	rr := postPayment(t, mux, "key-1", payment.CreateRequest{CustomerID: "c1", AmountCents: 900_000, Currency: "usd", CardLast4: "4242"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201 (the attempt itself is still created), got %d", rr.Code)
	}
	var p payment.Payment
	json.Unmarshal(rr.Body.Bytes(), &p)
	if p.Status != payment.StatusDeclinedFraud {
		t.Fatalf("expected status declined_fraud for a $9,000 charge, got %q", p.Status)
	}
	if atomic.LoadInt64(&charger.calls) != 0 {
		t.Fatalf("expected the processor to never be called for a fraud-denied payment, got %d calls", charger.calls)
	}
}

func TestCreatePayment_ProcessorDeclineIsReflectedInStatus(t *testing.T) {
	h := newTestHandler(&countingCharger{decline: true})
	mux := http.NewServeMux()
	h.Register(mux)

	rr := postPayment(t, mux, "key-1", payment.CreateRequest{CustomerID: "c1", AmountCents: 2599, Currency: "usd", CardLast4: "0002"})
	var p payment.Payment
	json.Unmarshal(rr.Body.Bytes(), &p)
	if p.Status != payment.StatusDeclinedProcessor {
		t.Fatalf("expected status declined_processor, got %q", p.Status)
	}
	if p.DeclineReason == "" {
		t.Fatal("expected a decline reason to be surfaced")
	}
}

func TestCreatePayment_KeyReusedWithDifferentBodyIsConflict(t *testing.T) {
	h := newTestHandler(&countingCharger{})
	mux := http.NewServeMux()
	h.Register(mux)

	postPayment(t, mux, "key-1", payment.CreateRequest{CustomerID: "c1", AmountCents: 1000, Currency: "usd"})
	rr := postPayment(t, mux, "key-1", payment.CreateRequest{CustomerID: "c1", AmountCents: 2000, Currency: "usd"})
	if rr.Code != http.StatusConflict {
		t.Fatalf("expected 409 for the same key with a different body, got %d", rr.Code)
	}
}

func TestCreatePayment_RetryAfterCompletionReplaysTheSameResponse(t *testing.T) {
	charger := &countingCharger{}
	h := newTestHandler(charger)
	mux := http.NewServeMux()
	h.Register(mux)

	req := payment.CreateRequest{CustomerID: "c1", AmountCents: 1000, Currency: "usd", CardLast4: "4242"}
	first := postPayment(t, mux, "key-1", req)
	second := postPayment(t, mux, "key-1", req)

	if second.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatal("expected the second identical request to be marked as a replay")
	}
	if first.Body.String() != second.Body.String() {
		t.Fatalf("expected the exact same response body to be replayed, got:\nfirst:  %s\nsecond: %s", first.Body.String(), second.Body.String())
	}
	if atomic.LoadInt64(&charger.calls) != 1 {
		t.Fatalf("expected the processor to be called exactly once despite the retry, got %d calls", charger.calls)
	}
}

// TestCreatePayment_ConcurrentDuplicatesResultInExactlyOneCharge is the
// core claim of this project at the HTTP layer: many concurrent requests
// carrying the same idempotency key must never result in more than one
// real charge.
func TestCreatePayment_ConcurrentDuplicatesResultInExactlyOneCharge(t *testing.T) {
	charger := &countingCharger{}
	h := newTestHandler(charger)
	mux := http.NewServeMux()
	h.Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	req := payment.CreateRequest{CustomerID: "c1", AmountCents: 1000, Currency: "usd", CardLast4: "4242"}
	body, _ := json.Marshal(req)

	const concurrency = 20
	var wg sync.WaitGroup
	ids := make([]string, concurrency)
	for i := 0; i < concurrency; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			httpReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/payments", bytes.NewReader(body))
			httpReq.Header.Set("Idempotency-Key", "concurrent-key")
			resp, err := http.DefaultClient.Do(httpReq)
			if err != nil {
				t.Errorf("request failed: %v", err)
				return
			}
			defer resp.Body.Close()
			var p payment.Payment
			json.NewDecoder(resp.Body).Decode(&p)
			ids[idx] = p.ID
		}()
	}
	wg.Wait()

	if atomic.LoadInt64(&charger.calls) != 1 {
		t.Fatalf("expected exactly 1 real charge for %d concurrent duplicate requests, got %d", concurrency, charger.calls)
	}
	for i, id := range ids {
		if id != ids[0] {
			t.Fatalf("expected every caller to see the same payment ID, request %d got %q, first got %q", i, id, ids[0])
		}
	}
}

func TestAuditForCustomer_ReturnsRecordedEntries(t *testing.T) {
	h := newTestHandler(&countingCharger{})
	mux := http.NewServeMux()
	h.Register(mux)

	postPayment(t, mux, "key-1", payment.CreateRequest{CustomerID: "c1", AmountCents: 1000, Currency: "usd"})
	postPayment(t, mux, "key-2", payment.CreateRequest{CustomerID: "c1", AmountCents: 2000, Currency: "usd"})

	req := httptest.NewRequest(http.MethodGet, "/audit/c1", nil)
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)

	var entries []audit.Entry
	json.Unmarshal(rr.Body.Bytes(), &entries)
	if len(entries) != 2 {
		t.Fatalf("expected 2 audit entries for c1, got %d", len(entries))
	}
}
