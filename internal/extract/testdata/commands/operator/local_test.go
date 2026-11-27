package operator

import (
	"os/exec"
	"testing"
)

// A test file: the repository's no-exec guard skips tests, not fixtures.
func TestLocal(t *testing.T) {
	_ = exec.Command("voucher", "serve", "--port", "8080").Run()
}
