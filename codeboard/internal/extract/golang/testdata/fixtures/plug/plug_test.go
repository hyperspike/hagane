package plug

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFile(t *testing.T) { _, _ = os.ReadFile("testdata/golden.json") }

func TestJoin(t *testing.T) { _, _ = os.ReadFile(filepath.Join("testdata", "cases", "a.txt")) }

func TestDir(t *testing.T) { _, _ = os.ReadDir("testdata/cases") }

func TestComputed(t *testing.T) {
	for _, name := range []string{"golden.json"} {
		_, _ = os.ReadFile(filepath.Join("testdata", name))
	}
}

func TestMissing(t *testing.T) { _, _ = os.ReadFile("testdata/nope.json") }
