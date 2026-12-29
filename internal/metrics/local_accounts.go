package metrics

import "github.com/prometheus/client_golang/prometheus"

var pwnedLookups = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "pwned_password_lookups_total",
	Help: "New local-account passwords looked up in the Pwned Passwords range API (HAGANE_PWNED_PASSWORDS_URL), by result: breached, clean, or failed (no answer in time: the bundled list decided alone)."},
	[]string{"result"})

func init() { Registry.MustRegister(pwnedLookups) }

// PwnedLookup counts a lookup in the Pwned Passwords range API.
func PwnedLookup(result string) { pwnedLookups.WithLabelValues(result).Inc() }
