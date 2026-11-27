package operator

import "os/exec"

// Container is a pod's container, as an operator builds it.
type Container struct {
	Image   string
	Command []string
	Args    []string
}

// RotateJob runs the rotation through the image's entrypoint.
func RotateJob() Container {
	return Container{Image: "voucher", Args: []string{"admin", "rotate", "--dry-run"}}
}

// Local runs the server directly.
func Local() error { return exec.Command("voucher", "serve", "--port", "8080").Run() }
