// Package metrics is used to log the metrics
package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

type Metrics struct {
	PingCounter            prometheus.Counter
	RequestDuration        *prometheus.HistogramVec
	KafkaFetchLoopDuration *prometheus.HistogramVec
	KafkaPerPacketDuration *prometheus.HistogramVec
}

func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		PingCounter: promauto.With(reg).NewCounter(
			prometheus.CounterOpts{
				Name: "ping_request_count",
				Help: "Number of requests handled by the ping handler",
			},
		),
		RequestDuration: promauto.With(reg).NewHistogramVec(
			prometheus.HistogramOpts{
				Name:    "http_request_duration_seconds",
				Help:    "Duration of HTTP requests",
				Buckets: prometheus.DefBuckets,
			},
			[]string{"path"},
		),
		KafkaFetchLoopDuration: promauto.With(reg).NewHistogramVec(
			prometheus.HistogramOpts{
				Name:    "kafka_fetch_loop_duration_seconds",
				Help:    "Duration of fetch loop of kafka",
				Buckets: []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.25, 0.5},
			},
			[]string{"packet"},
		),
		KafkaPerPacketDuration: promauto.With(reg).NewHistogramVec(
			prometheus.HistogramOpts{
				Name:    "kafka_per_packet_duration_seconds",
				Help:    "Duration of per packet processing of kafka of kafka",
				Buckets: []float64{0.001, 0.005, 0.01, 0.02, 0.03, 0.04, 0.05, 0.1},
			},
			[]string{"packet"},
		),
	}

	return m
}
