package calc

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) { os.Exit(m.Run()) }

func TestA(t *testing.T) {}

func BenchmarkA(b *testing.B) {}
