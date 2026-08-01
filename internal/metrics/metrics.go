// Package metrics exposes Prometheus instrumentation for the payment API.
package metrics

import "github.com/prometheus/client_golang/prometheus"

var PaymentsProcessed = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Name: "payments_processed_total",
		Help: "Payment attempts processed, labeled by outcome (approved, declined_fraud, declined_processor).",
	},
	[]string{"status"},
)

func NewRegistry() *prometheus.Registry {
	r := prometheus.NewRegistry()
	r.MustRegister(PaymentsProcessed)
	return r
}
