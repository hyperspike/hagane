//go:build !linux && !darwin

package client

import (
	"errors"
	"net"
)

// peerUID is unsupported here, so the daemon refuses every connection and
// shims run in process.
func peerUID(*net.UnixConn) (int, error) {
	return -1, errors.New("peer credentials are not supported on this platform")
}
