package observability

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"net/http"
)

type Metrics struct {
	Requests       *prometheus.CounterVec
	Duration       *prometheus.HistogramVec
	Inflight       prometheus.Gauge
	Mirror         *prometheus.CounterVec
	Bytes          prometheus.Counter
	Buffer         prometheus.Gauge
	Queue          prometheus.Gauge
	Reload         *prometheus.CounterVec
	Last           prometheus.Gauge
	Registry       *prometheus.Registry
	UpstreamErrors *prometheus.CounterVec
	MirrorDuration prometheus.Histogram
}

func New() *Metrics {
	r := prometheus.NewRegistry()
	m := &Metrics{Registry: r, Requests: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "proxylight_requests_total", Help: "Primary responses"}, []string{"route_id", "status_class"}), Duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "proxylight_request_duration_seconds", Help: "Primary handler duration", Buckets: prometheus.ExponentialBuckets(.0001, 2, 18)}, []string{"route_id"}), Inflight: prometheus.NewGauge(prometheus.GaugeOpts{Name: "proxylight_inflight_requests", Help: "Primary requests"}), Mirror: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "proxylight_mirror_events_total", Help: "Mirror lifecycle events"}, []string{"event", "reason"}), Bytes: prometheus.NewCounter(prometheus.CounterOpts{Name: "proxylight_mirror_body_bytes_total", Help: "Sent shadow body bytes"}), Buffer: prometheus.NewGauge(prometheus.GaugeOpts{Name: "proxylight_mirror_buffer_bytes", Help: "Reserved capture bytes"}), Queue: prometheus.NewGauge(prometheus.GaugeOpts{Name: "proxylight_mirror_queue_depth", Help: "Queued tasks"}), Reload: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "proxylight_config_reload_total", Help: "Reload attempts"}, []string{"outcome"}), Last: prometheus.NewGauge(prometheus.GaugeOpts{Name: "proxylight_config_last_success_timestamp_seconds", Help: "Last successful publish"})}
	r.MustRegister(m.Requests, m.Duration, m.Inflight, m.Mirror, m.Bytes, m.Buffer, m.Queue, m.Reload, m.Last, prometheus.NewGoCollector(), prometheus.NewProcessCollector(prometheus.ProcessCollectorOpts{}))
	m.UpstreamErrors = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "proxylight_upstream_errors_total", Help: "Primary transport errors"}, []string{"reason"})
	m.MirrorDuration = prometheus.NewHistogram(prometheus.HistogramOpts{Name: "proxylight_mirror_duration_seconds", Help: "Shadow send and bounded response read duration, excluding capture and queue", Buckets: prometheus.ExponentialBuckets(.0001, 2, 18)})
	r.MustRegister(m.UpstreamErrors, m.MirrorDuration)
	return m
}
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{})
}
