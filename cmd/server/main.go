// Command server runs the payment API: idempotency-safe processing, a
// rule-based fraud check, a mock processor, and an audit log.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/phestplus/payment-idempotency-fraud-api/internal/api"
	"github.com/phestplus/payment-idempotency-fraud-api/internal/audit"
	"github.com/phestplus/payment-idempotency-fraud-api/internal/fraud"
	"github.com/phestplus/payment-idempotency-fraud-api/internal/idempotency"
	"github.com/phestplus/payment-idempotency-fraud-api/internal/metrics"
	"github.com/phestplus/payment-idempotency-fraud-api/internal/processor"
)

func main() {
	port := envOr("PORT", "8080")
	velocityWindowSeconds := envIntOr("VELOCITY_WINDOW_SECONDS", 60)

	idem := idempotency.NewStore()
	fraudEngine := fraud.NewEngine(time.Duration(velocityWindowSeconds) * time.Second)
	proc := processor.New()
	auditLog := audit.NewLog()

	handler := api.NewHandler(idem, fraudEngine, proc, auditLog, newPaymentID)
	promRegistry := metrics.NewRegistry()

	mux := http.NewServeMux()
	handler.Register(mux)
	mux.Handle("GET /metrics", promhttp.HandlerFor(promRegistry, promhttp.HandlerOpts{}))

	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		log.Printf("payment-idempotency-fraud-api listening on :%s (velocity window %ds)", port, velocityWindowSeconds)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server error: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	log.Println("shutting down")
	_ = srv.Shutdown(shutdownCtx)
}

func newPaymentID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "pay_" + hex.EncodeToString(b)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envIntOr(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}
