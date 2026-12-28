// Package cvss works out a CVSS 3.0 or 3.1 base score from its vector
// (https://www.first.org/cvss/v3.1/specification-document §7), for the
// security advisories (docs/design/security-advisories.md).
package cvss

import (
	"errors"
	"fmt"
	"math"
	"strings"
)

// ErrVector is a vector that isn't a CVSS 3.0 or 3.1 base vector.
var ErrVector = errors.New("cvss: not a CVSS 3.0 or 3.1 base vector")

var weights = map[string]map[string]float64{
	"AV": {"N": 0.85, "A": 0.62, "L": 0.55, "P": 0.2},
	"AC": {"L": 0.77, "H": 0.44},
	"PR": {"N": 0.85, "L": 0.62, "H": 0.27},
	"UI": {"N": 0.85, "R": 0.62},
	"S":  {"U": 0, "C": 0},
	"C":  {"H": 0.56, "L": 0.22, "N": 0},
	"I":  {"H": 0.56, "L": 0.22, "N": 0},
	"A":  {"H": 0.56, "L": 0.22, "N": 0},
}

// Score is vector's base score, and its severity: critical, high, medium,
// low, or "" for 0.0 (none). The vector is CVSS:3.0/ or CVSS:3.1/ and the
// eight base metrics, each once, in any order; nothing else.
func Score(vector string) (float64, string, error) {
	rest, ok := strings.CutPrefix(vector, "CVSS:3.1/")
	if !ok {
		if rest, ok = strings.CutPrefix(vector, "CVSS:3.0/"); !ok {
			return 0, "", ErrVector
		}
	}
	m := map[string]string{}
	for _, part := range strings.Split(rest, "/") {
		k, v, ok := strings.Cut(part, ":")
		w, known := weights[k]
		if !ok || !known {
			return 0, "", fmt.Errorf("%w: %q", ErrVector, part)
		}
		if _, valid := w[v]; !valid {
			return 0, "", fmt.Errorf("%w: %q", ErrVector, part)
		}
		if _, dup := m[k]; dup {
			return 0, "", fmt.Errorf("%w: %s twice", ErrVector, k)
		}
		m[k] = v
	}
	if len(m) != len(weights) {
		return 0, "", fmt.Errorf("%w: it needs all of AV, AC, PR, UI, S, C, I and A", ErrVector)
	}
	changed := m["S"] == "C"
	pr := weights["PR"][m["PR"]]
	if changed {
		switch m["PR"] {
		case "L":
			pr = 0.68
		case "H":
			pr = 0.5
		}
	}
	iss := 1 - (1-weights["C"][m["C"]])*(1-weights["I"][m["I"]])*(1-weights["A"][m["A"]])
	impact := 6.42 * iss
	if changed {
		impact = 7.52*(iss-0.029) - 3.25*math.Pow(iss-0.02, 15)
	}
	exploit := 8.22 * weights["AV"][m["AV"]] * weights["AC"][m["AC"]] * pr * weights["UI"][m["UI"]]
	var score float64
	switch {
	case impact <= 0:
		score = 0
	case changed:
		score = roundUp(math.Min(1.08*(impact+exploit), 10))
	default:
		score = roundUp(math.Min(impact+exploit, 10))
	}
	return score, Severity(score), nil
}

// Severity is a score's qualitative rating: "" for 0.0.
func Severity(score float64) string {
	switch {
	case score >= 9:
		return "critical"
	case score >= 7:
		return "high"
	case score >= 4:
		return "medium"
	case score > 0:
		return "low"
	}
	return ""
}

// roundUp is the specification's Roundup: the smallest number of one
// decimal place at least x, without floating point's near misses.
func roundUp(x float64) float64 {
	i := int64(math.Round(x * 100000))
	if i%10000 == 0 {
		return float64(i) / 100000
	}
	return float64(i/10000+1) / 10
}
