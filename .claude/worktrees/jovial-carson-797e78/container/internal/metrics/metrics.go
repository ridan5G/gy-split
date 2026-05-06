// Package metrics defines the Prometheus metrics exported by Gy-tee.
//
// Metric names and labels are load-bearing — they are referenced by name in
// docs/03-grafana-dashboards.md and docs/04-prometheus-alerts.md. Renaming
// any of them requires updating the dashboards and alerts in lockstep.
package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	ForwardRequests = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gy_forward_requests_total",
		Help: "Total CCR-update requests processed by the forward path, labelled by HTTP status code.",
	}, []string{"status"})

	ForwardLatencyMs = promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "gy_forward_latency_ms",
		Help:    "End-to-end latency of the forward path in milliseconds (proxy receive -> CCA written).",
		Buckets: []float64{1, 2, 5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000},
	})

	ForwardErrors = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gy_forward_errors_total",
		Help: "Forward path errors classified by failure mode (dns_error, upstream_timeout, upstream_error, connection_error).",
	}, []string{"error_class"})

	MirrorReceived = promauto.NewCounter(prometheus.CounterOpts{
		Name: "gy_mirror_received_total",
		Help: "Total events accepted into the mirror path before queue admission.",
	})

	MirrorDropped = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gy_mirror_dropped_total",
		Help: "Mirror events dropped, by reason (channel_full, send_error, timeout, non_2xx).",
	}, []string{"reason"})

	MirrorSend = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gy_mirror_send_total",
		Help: "Mirror sends to the customer webhook, labelled by HTTP response status.",
	}, []string{"status"})

	MirrorSendLatencyMs = promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "gy_mirror_send_latency_ms",
		Help:    "Latency of the customer webhook POST in milliseconds.",
		Buckets: []float64{5, 10, 25, 50, 100, 250, 500, 1000, 2000, 5000},
	})

	MirrorQueueDepth = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "gy_mirror_queue_depth",
		Help: "Current depth of the in-memory mirror queue.",
	})

	MirrorQueueCapacity = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "gy_mirror_queue_capacity",
		Help: "Configured capacity of the in-memory mirror queue.",
	})

	MirrorHmacFailures = promauto.NewCounter(prometheus.CounterOpts{
		Name: "gy_mirror_hmac_failures_total",
		Help: "HMAC signing failures. Should always be zero.",
	})
)
