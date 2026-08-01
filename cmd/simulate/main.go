// Command simulate drives real traffic through the running payment API to
// prove, end to end, that concurrent duplicate requests never double
// charge, idempotency key reuse with a different body is rejected, and
// the fraud engine actually denies/flags what it claims to. All amounts
// and card numbers here are mock values, see the project README.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/phestplus/payment-idempotency-fraud-api/internal/audit"
	"github.com/phestplus/payment-idempotency-fraud-api/internal/payment"
)

const baseURL = "http://localhost:8080"

func main() {
	fmt.Println("== 1. Waiting for the service to become healthy ==")
	if err := waitHealthy(baseURL+"/healthz", 30*time.Second); err != nil {
		fatalf("service never became healthy: %v", err)
	}
	fmt.Println("service is up")

	fmt.Println("\n== 2. A legitimate payment is approved ==")
	status, p := postPayment("key-legit-1", "sim-customer-approve", 2599, "4242")
	if status != http.StatusCreated || p.Status != payment.StatusApproved {
		fatalf("expected an approved payment, got http=%d status=%q", status, p.Status)
	}
	fmt.Printf("approved: id=%s score=%d\n", p.ID, p.FraudScore)

	fmt.Println("\n== 3. Concurrent requests with the same idempotency key result in exactly one charge ==")
	const concurrency = 20
	customer := "sim-customer-concurrent"
	body, _ := json.Marshal(payment.CreateRequest{CustomerID: customer, AmountCents: 1500, Currency: "usd", CardLast4: "4242"})
	ids := make([]string, concurrency)
	var wg sync.WaitGroup
	for i := 0; i < concurrency; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, respBody := doRequest(http.MethodPost, baseURL+"/payments", map[string]string{"Idempotency-Key": "key-concurrent-1"}, body)
			var p payment.Payment
			json.Unmarshal(respBody, &p)
			ids[idx] = p.ID
		}()
	}
	wg.Wait()
	for i, id := range ids {
		if id == "" || id != ids[0] {
			fatalf("expected every concurrent caller to see the same payment ID, request %d got %q, first got %q", i, id, ids[0])
		}
	}
	entries := fetchAudit(customer)
	replayed, notReplayed := 0, 0
	for _, e := range entries {
		if e.Replayed {
			replayed++
		} else {
			notReplayed++
		}
	}
	if notReplayed != 1 {
		fatalf("expected exactly 1 non-replayed audit entry for %d concurrent duplicates, got %d", concurrency, notReplayed)
	}
	if replayed != concurrency-1 {
		fatalf("expected %d replayed audit entries, got %d", concurrency-1, replayed)
	}
	fmt.Printf("all %d concurrent requests returned payment id %s (1 real charge, %d replays)\n", concurrency, ids[0], replayed)

	fmt.Println("\n== 4. A retry after completion replays the exact same response ==")
	httpStatus, replayBody := doRequest(http.MethodPost, baseURL+"/payments", map[string]string{"Idempotency-Key": "key-legit-1"}, mustMarshal(payment.CreateRequest{CustomerID: "sim-customer-approve", AmountCents: 2599, Currency: "usd", CardLast4: "4242"}))
	var replayed2 payment.Payment
	json.Unmarshal(replayBody, &replayed2)
	if httpStatus != http.StatusCreated || replayed2.ID != p.ID {
		fatalf("expected the retry to replay the original payment id %s, got %s", p.ID, replayed2.ID)
	}
	fmt.Println("retry correctly replayed the original payment instead of charging again")

	fmt.Println("\n== 5. Reusing an idempotency key with a different request body is rejected ==")
	status, _ = postPaymentRaw("key-legit-1", "sim-customer-approve", 999999, "4242")
	if status != http.StatusConflict {
		fatalf("expected 409 for a reused key with a different body, got %d", status)
	}
	fmt.Println("409 as expected")

	fmt.Println("\n== 6. A high-amount payment is denied for fraud ==")
	status, p = postPayment("key-fraud-1", "sim-customer-fraud", 900_000, "4242")
	if p.Status != payment.StatusDeclinedFraud {
		fatalf("expected declined_fraud for a $9,000 charge, got %q", p.Status)
	}
	fmt.Printf("declined_fraud: score=%d reasons=%v\n", p.FraudScore, p.FraudReasons)

	fmt.Println("\n== 7. The processor can decline a fraud-approved payment ==")
	status, p = postPayment("key-decline-1", "sim-customer-decline", 2599, "0002")
	if p.Status != payment.StatusDeclinedProcessor {
		fatalf("expected declined_processor for the 0002 test card, got %q", p.Status)
	}
	fmt.Printf("declined_processor: reason=%q\n", p.DeclineReason)

	fmt.Println("\n== 8. Rapid repeated attempts from one customer trigger the velocity rule ==")
	customer = "sim-customer-velocity"
	var last payment.Payment
	for i := 0; i < 4; i++ {
		_, last = postPayment(fmt.Sprintf("key-velocity-%d", i), customer, 500, "4242")
	}
	foundVelocity := false
	for _, r := range last.FraudReasons {
		if strings.Contains(r, "payment attempts") {
			foundVelocity = true
		}
	}
	if !foundVelocity {
		fatalf("expected the 4th rapid attempt to carry a velocity reason, got %v", last.FraudReasons)
	}
	fmt.Printf("4th rapid attempt flagged: score=%d flagged=%v reasons=%v\n", last.FraudScore, last.FraudFlagged, last.FraudReasons)

	fmt.Println("\nAll simulation phases completed successfully.")
}

func postPayment(idemKey, customerID string, amountCents int64, cardLast4 string) (int, payment.Payment) {
	status, body := postPaymentRaw(idemKey, customerID, amountCents, cardLast4)
	var p payment.Payment
	if err := json.Unmarshal(body, &p); err != nil {
		fatalf("failed to parse payment response: %v (body: %s)", err, body)
	}
	return status, p
}

func postPaymentRaw(idemKey, customerID string, amountCents int64, cardLast4 string) (int, []byte) {
	body := mustMarshal(payment.CreateRequest{CustomerID: customerID, AmountCents: amountCents, Currency: "usd", CardLast4: cardLast4})
	return doRequest(http.MethodPost, baseURL+"/payments", map[string]string{"Idempotency-Key": idemKey}, body)
}

func mustMarshal(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		fatalf("failed to marshal request: %v", err)
	}
	return b
}

func fetchAudit(customerID string) []audit.Entry {
	_, body := doRequest(http.MethodGet, baseURL+"/audit/"+customerID, nil, nil)
	var entries []audit.Entry
	if err := json.Unmarshal(body, &entries); err != nil {
		fatalf("failed to parse audit response: %v", err)
	}
	return entries
}

func doRequest(method, url string, headers map[string]string, body []byte) (int, []byte) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		fatalf("failed to build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fatalf("request to %s failed: %v", url, err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, respBody
}

func waitHealthy(url string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		resp, err := http.Get(url)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		} else {
			lastErr = err
		}
		time.Sleep(500 * time.Millisecond)
	}
	return fmt.Errorf("timed out, last error: %v", lastErr)
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
