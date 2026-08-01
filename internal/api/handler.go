// Package api wires the idempotency store, fraud engine, mock processor,
// and audit log together into the HTTP surface: POST /payments and
// GET /audit/{customer_id}.
package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/phestplus/payment-idempotency-fraud-api/internal/audit"
	"github.com/phestplus/payment-idempotency-fraud-api/internal/fraud"
	"github.com/phestplus/payment-idempotency-fraud-api/internal/idempotency"
	"github.com/phestplus/payment-idempotency-fraud-api/internal/metrics"
	"github.com/phestplus/payment-idempotency-fraud-api/internal/payment"
	"github.com/phestplus/payment-idempotency-fraud-api/internal/processor"
)

// Charger is the subset of processor.Processor the handler depends on.
// Defining it here lets tests substitute a call-counting fake to prove a
// duplicate request never triggers a second real charge, without
// reimplementing or bypassing the actual processor logic.
type Charger interface {
	Charge(amountCents int64, cardLast4 string) processor.Result
}

type Handler struct {
	idem      *idempotency.Store
	fraud     *fraud.Engine
	processor Charger
	audit     *audit.Log
	idGen     func() string
}

func NewHandler(idem *idempotency.Store, fraudEngine *fraud.Engine, proc Charger, auditLog *audit.Log, idGen func() string) *Handler {
	return &Handler{idem: idem, fraud: fraudEngine, processor: proc, audit: auditLog, idGen: idGen}
}

func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /payments", h.createPayment)
	mux.HandleFunc("GET /audit/{customerID}", h.auditForCustomer)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}

func (h *Handler) createPayment(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		writeError(w, http.StatusBadRequest, "Idempotency-Key header is required")
		return
	}

	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "failed to read request body")
		return
	}

	var req payment.CreateRequest
	if err := json.Unmarshal(rawBody, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.CustomerID == "" || req.AmountCents <= 0 || req.Currency == "" {
		writeError(w, http.StatusBadRequest, "customer_id, a positive amount_cents, and currency are required")
		return
	}

	requestHash := hashRequest(rawBody)
	rec, isNew, err := h.idem.Begin(key, requestHash)
	if err == idempotency.ErrKeyReusedWithDifferentBody {
		writeError(w, http.StatusConflict, "Idempotency-Key was already used with a different request body")
		return
	}

	if !isNew {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		if err := rec.Wait(ctx); err != nil {
			writeError(w, http.StatusGatewayTimeout, "timed out waiting for the in-flight duplicate request to complete")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Idempotent-Replayed", "true")
		w.WriteHeader(rec.StatusCode)
		_, _ = w.Write(rec.Body)
		h.recordReplay(key, req, rec.Body)
		return
	}

	httpStatus, body := h.process(key, req)
	rec.Complete(httpStatus, body)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(httpStatus)
	_, _ = w.Write(body)
}

func (h *Handler) process(key string, req payment.CreateRequest) (httpStatus int, body []byte) {
	now := time.Now().UTC()
	assessment := h.fraud.Assess(fraud.Input{CustomerID: req.CustomerID, AmountCents: req.AmountCents, Now: now})

	var status string
	var processorDeclined bool
	var declineReason string
	switch {
	case assessment.Decision == fraud.Deny:
		status = payment.StatusDeclinedFraud
	default:
		result := h.processor.Charge(req.AmountCents, req.CardLast4)
		if result.Approved {
			status = payment.StatusApproved
		} else {
			status = payment.StatusDeclinedProcessor
			processorDeclined = true
			declineReason = result.DeclineReason
		}
	}

	p := payment.Payment{
		ID:             h.idGen(),
		IdempotencyKey: key,
		CustomerID:     req.CustomerID,
		AmountCents:    req.AmountCents,
		Currency:       req.Currency,
		Status:         status,
		FraudScore:     assessment.Score,
		FraudFlagged:   assessment.Flagged,
		FraudReasons:   assessment.Reasons,
		DeclineReason:  declineReason,
		CreatedAt:      now,
	}

	metrics.PaymentsProcessed.WithLabelValues(status).Inc()

	h.audit.Record(audit.Entry{
		Timestamp:         now,
		PaymentID:         p.ID,
		IdempotencyKey:    key,
		CustomerID:        req.CustomerID,
		AmountCents:       req.AmountCents,
		Decision:          status,
		FraudScore:        assessment.Score,
		FraudFlagged:      assessment.Flagged,
		FraudReasons:      assessment.Reasons,
		Replayed:          false,
		ProcessorDeclined: processorDeclined,
	})

	respBody, _ := json.Marshal(p)
	// A payment *attempt* resource is created whether it was approved or
	// declined, the decline itself isn't a request error, so this always
	// returns 201, with p.Status carrying the real outcome. A 4xx here is
	// reserved for a malformed or unauthorized request, not a business
	// decision about whether to charge the card.
	return http.StatusCreated, respBody
}

func (h *Handler) recordReplay(key string, req payment.CreateRequest, storedBody []byte) {
	var p payment.Payment
	_ = json.Unmarshal(storedBody, &p)
	h.audit.Record(audit.Entry{
		Timestamp:      time.Now().UTC(),
		PaymentID:      p.ID,
		IdempotencyKey: key,
		CustomerID:     req.CustomerID,
		AmountCents:    req.AmountCents,
		Decision:       p.Status,
		FraudScore:     p.FraudScore,
		FraudFlagged:   p.FraudFlagged,
		FraudReasons:   p.FraudReasons,
		Replayed:       true,
	})
}

func (h *Handler) auditForCustomer(w http.ResponseWriter, r *http.Request) {
	customerID := r.PathValue("customerID")
	writeJSON(w, http.StatusOK, h.audit.ForCustomer(customerID))
}

func hashRequest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
