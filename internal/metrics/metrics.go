// Package metrics defines Prometheus metrics for Turnstile.
package metrics

import "github.com/prometheus/client_golang/prometheus"

// Metrics holds every turnstile_* Prometheus collector (§6.12).
type Metrics struct {
	Registry *prometheus.Registry

	RequestsTotal         *prometheus.CounterVec
	UpstreamRTT           prometheus.Histogram
	GateLimit             prometheus.Gauge
	GateInflight          prometheus.Gauge
	GateWaiters           prometheus.Gauge
	GateShedsTotal        prometheus.Counter
	GateDropsTotal        prometheus.Counter
	RoomActive            prometheus.Gauge
	RoomWaiting           prometheus.Gauge
	RoomServedUpto        prometheus.Gauge
	RoomSeq               prometheus.Gauge
	RoomAdmitRate         prometheus.Gauge
	RoomTicketsPerSec     prometheus.Gauge
	RoomRedeemRatio       prometheus.Gauge
	RoomActiveUsers       prometheus.Gauge
	JoinsTotal            *prometheus.CounterVec
	StatusRequestsTotal   *prometheus.CounterVec
	RedeemsTotal          *prometheus.CounterVec
	TokenInvalidTotal     *prometheus.CounterVec
	PoWDifficultyBits     prometheus.Gauge
	Leader                prometheus.Gauge
	LeaderChangesTotal    prometheus.Counter
	StoreErrorsTotal      *prometheus.CounterVec
	StateRefreshAgeSecond prometheus.Gauge
}

// New constructs and registers all Turnstile metrics on a dedicated Prometheus registry.
func New() *Metrics {
	reg := prometheus.NewRegistry()
	m := &Metrics{
		Registry: reg,
		RequestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "turnstile_requests_total",
			Help: "Total proxied and room HTTP requests by outcome.",
		}, []string{"outcome"}),
		UpstreamRTT: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "turnstile_upstream_rtt_seconds",
			Help:    "Upstream response-header RTT in seconds.",
			Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30},
		}),
		GateLimit: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "turnstile_gate_limit",
			Help: "Current gate concurrency limit.",
		}),
		GateInflight: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "turnstile_gate_inflight",
			Help: "Current inflight upstream requests inside the gate.",
		}),
		GateWaiters: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "turnstile_gate_waiters",
			Help: "Current requests waiting in the gate FIFO queue.",
		}),
		GateShedsTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "turnstile_gate_sheds_total",
			Help: "Total requests shed by the gate.",
		}),
		GateDropsTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "turnstile_gate_drops_total",
			Help: "Total upstream requests classified as drops.",
		}),
		RoomActive: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "turnstile_room_active",
			Help: "1 if the waiting room is active, else 0.",
		}),
		RoomWaiting: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "turnstile_room_waiting",
			Help: "Current estimated waiting tickets (seq - served_upto).",
		}),
		RoomServedUpto: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "turnstile_room_served_upto",
			Help: "Highest admitted ticket sequence.",
		}),
		RoomSeq: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "turnstile_room_seq",
			Help: "Highest issued ticket sequence.",
		}),
		RoomAdmitRate: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "turnstile_room_admit_rate",
			Help: "Controller target admission rate (users/s).",
		}),
		RoomTicketsPerSec: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "turnstile_room_tickets_per_sec",
			Help: "Measured ticket advancement rate (tickets/s).",
		}),
		RoomRedeemRatio: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "turnstile_room_redeem_ratio",
			Help: "Fraction of released tickets redeemed.",
		}),
		RoomActiveUsers: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "turnstile_room_active_users",
			Help: "Approximate active pass holders from Redis HLL.",
		}),
		JoinsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "turnstile_joins_total",
			Help: "Total join attempts by result.",
		}, []string{"result"}),
		StatusRequestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "turnstile_status_requests_total",
			Help: "Total status poll requests by state.",
		}, []string{"state"}),
		RedeemsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "turnstile_redeems_total",
			Help: "Total ticket redemption attempts by result.",
		}, []string{"result"}),
		TokenInvalidTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "turnstile_token_invalid_total",
			Help: "Total invalid tokens by type and reason.",
		}, []string{"type", "reason"}),
		PoWDifficultyBits: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "turnstile_pow_difficulty_bits",
			Help: "Current adaptive proof-of-work difficulty in bits.",
		}),
		Leader: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "turnstile_leader",
			Help: "1 if this node currently holds the leader lease, else 0.",
		}),
		LeaderChangesTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "turnstile_leader_changes_total",
			Help: "Total leadership transitions observed on this node.",
		}),
		StoreErrorsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "turnstile_store_errors_total",
			Help: "Total Redis store errors by operation.",
		}, []string{"op"}),
		StateRefreshAgeSecond: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "turnstile_state_refresh_age_seconds",
			Help: "Age in seconds since last successful Redis state refresh.",
		}),
	}
	reg.MustRegister(
		m.RequestsTotal,
		m.UpstreamRTT,
		m.GateLimit,
		m.GateInflight,
		m.GateWaiters,
		m.GateShedsTotal,
		m.GateDropsTotal,
		m.RoomActive,
		m.RoomWaiting,
		m.RoomServedUpto,
		m.RoomSeq,
		m.RoomAdmitRate,
		m.RoomTicketsPerSec,
		m.RoomRedeemRatio,
		m.RoomActiveUsers,
		m.JoinsTotal,
		m.StatusRequestsTotal,
		m.RedeemsTotal,
		m.TokenInvalidTotal,
		m.PoWDifficultyBits,
		m.Leader,
		m.LeaderChangesTotal,
		m.StoreErrorsTotal,
		m.StateRefreshAgeSecond,
	)
	return m
}
