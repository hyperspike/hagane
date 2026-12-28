package metrics

import "github.com/prometheus/client_golang/prometheus"

var (
	tenantKeys = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "tenant_keys",
		Help: "Enterprises with a key of their own (customer-kms.md), by its state: available or unavailable. An unavailable enterprise's data can't be read until access to its key is restored."}, []string{"state"})
	tenantKeyUnwraps = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "tenant_key_unwraps_total",
		Help: "DEKs unwrapped by an enterprise's own key, by result: ok, refused (the KMS said no) or error (it didn't answer). Cached DEKs aren't counted."}, []string{"result"})
)

func init() { Registry.MustRegister(tenantKeys, tenantKeyUnwraps) }

// TenantKeys sets how many enterprises' keys are available and unavailable.
func TenantKeys(available, unavailable int) {
	tenantKeys.WithLabelValues("available").Set(float64(available))
	tenantKeys.WithLabelValues("unavailable").Set(float64(unavailable))
}

// TenantKeyUnwrap counts an unwrap by an enterprise's key.
func TenantKeyUnwrap(result string) { tenantKeyUnwraps.WithLabelValues(result).Inc() }
