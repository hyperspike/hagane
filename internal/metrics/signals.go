package metrics

import (
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

var (
	signalsWritten = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "signals_written_total",
		Help: "Security signals written to the signals database, by class."}, []string{"class"})
	signalsDropped = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "signals_dropped_total",
		Help: "Security signals lost: the writer's queue was full or a batch failed to write, by class."}, []string{"class"})
	signalsEnabled = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: "signals_enabled",
		Help: "1 when this process records security signals; 0 when it has no signals database."})
)

func init() { Registry.MustRegister(signalsWritten, signalsDropped, signalsEnabled) }

// SignalsWritten counts n signals of class written.
func SignalsWritten(class string, n int) { signalsWritten.WithLabelValues(class).Add(float64(n)) }

// SignalsDropped counts n signals of class lost.
func SignalsDropped(class string, n int) { signalsDropped.WithLabelValues(class).Add(float64(n)) }

// SignalsEnabled says whether this process records signals.
func SignalsEnabled(on bool) {
	if on {
		signalsEnabled.Set(1)
	} else {
		signalsEnabled.Set(0)
	}
}

var (
	findingsRaised = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "findings_raised_total",
		Help: "Security findings the detector raised, by rule and severity."}, []string{"rule", "severity"})
	securityFreezes = prometheus.NewCounter(prometheus.CounterOpts{Namespace: ns, Name: "security_freezes_total",
		Help: "Credentials and principals an enforcing detection rule froze."})
	securityRefused = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "security_refused_total",
		Help: "Requests refused for security, by reason (frozen)."}, []string{"reason"})
	detectLag = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: "detect_lag_seconds",
		Help: "How long after it was recorded the detector read the last signal it read."})
)

func init() { Registry.MustRegister(findingsRaised, securityFreezes, securityRefused, detectLag) }

// FindingRaised counts a finding raised by rule.
func FindingRaised(rule, severity string) { findingsRaised.WithLabelValues(rule, severity).Inc() }

// Frozen counts a freeze an enforcing rule made.
func Frozen() { securityFreezes.Inc() }

// SecurityRefused counts a request refused for reason.
func SecurityRefused(reason string) { securityRefused.WithLabelValues(reason).Inc() }

// DetectLag sets the detector's lag.
func DetectLag(d time.Duration) { detectLag.Set(d.Seconds()) }

var ssfEvents = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "ssf_events_total",
	Help: "Security Event Tokens pushed to the Shared Signals receiver, by event (the type's last part) and outcome."},
	[]string{"event", "outcome"})

func init() { Registry.MustRegister(ssfEvents) }

// SSFEvent counts a SET of event type (a URI) taken or refused, with what came of it.
func SSFEvent(event, outcome string) {
	short := event
	if i := strings.LastIndexByte(event, '/'); i >= 0 {
		short = event[i+1:]
	}
	switch short {
	case "", "session-revoked", "sessions-revoked", "credential-change", "assurance-level-change", "credential-compromise",
		"account-disabled", "account-purged", "account-enabled", "verification":
	default:
		short = "other"
	}
	ssfEvents.WithLabelValues(short, outcome).Inc()
}

var ssfSent = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "ssf_sets_sent_total",
	Help: "Security Event Tokens the Shared Signals transmitter delivered (pushed or polled), refused or dropped, by outcome."},
	[]string{"outcome"})

func init() { Registry.MustRegister(ssfSent) }

// SSFSent counts n SETs the transmitter delivered, or that a receiver
// refused (refused), or that waited too long (expired).
func SSFSent(outcome string, n int) { ssfSent.WithLabelValues(outcome).Add(float64(n)) }
