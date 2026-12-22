//go:build integration || e2e

package calc_test

import (
	"testing"

	"example.com/tags/calc"
)

func TestExternal(t *testing.T) { _ = calc.Mode() }
