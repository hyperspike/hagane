// Copyright 2026 The Hagane Authors. MIT, as the rest of this package.

package jobparser

import (
	"fmt"
	"strconv"
)

// The few helpers this package took from Gitea's modules/util and
// modules/container.

func parseYamlBool(s string) bool { return s == "true" || s == "True" || s == "TRUE" }

func toFloat64(number any) (float64, error) {
	switch v := number.(type) {
	case int:
		return float64(v), nil
	case int8:
		return float64(v), nil
	case int16:
		return float64(v), nil
	case int32:
		return float64(v), nil
	case int64:
		return float64(v), nil
	case uint:
		return float64(v), nil
	case uint8:
		return float64(v), nil
	case uint16:
		return float64(v), nil
	case uint32:
		return float64(v), nil
	case uint64:
		return float64(v), nil
	case float32:
		return float64(v), nil
	case float64:
		return v, nil
	case string:
		return strconv.ParseFloat(v, 64)
	}
	return 0, fmt.Errorf("unable to convert %v to float64", number)
}

type stringSet map[string]struct{}

func (s stringSet) Add(v string)           { s[v] = struct{}{} }
func (s stringSet) Contains(v string) bool { _, ok := s[v]; return ok }
