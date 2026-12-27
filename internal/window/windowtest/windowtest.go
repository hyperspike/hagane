// Package windowtest runs a Valkey for a test of the maintenance window.
package windowtest

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"github.com/valkey-io/valkey-go"

	"github.com/hyperspike/hagane/internal/window"
)

// Start runs a Valkey of the test's own (the window's keys are the cell's,
// so tests can't share one) and is a window on it, with its client.
// Without Docker (HAGANE_TEST_NO_DOCKER) the test is skipped.
func Start(t *testing.T) (*window.Window, valkey.Client) {
	t.Helper()
	if os.Getenv("HAGANE_TEST_NO_DOCKER") != "" {
		t.Skip("no Docker")
	}
	ctx := context.Background()
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{Started: true,
		ContainerRequest: testcontainers.ContainerRequest{Image: "valkey/valkey:8.1-alpine", ExposedPorts: []string{"6379/tcp"},
			Cmd:        []string{"valkey-server", "--appendonly", "yes"},
			WaitingFor: wait.ForLog("Ready to accept connections").WithStartupTimeout(60 * time.Second)}})
	if err != nil {
		t.Fatalf("valkey: %v", err)
	}
	t.Cleanup(func() { _ = c.Terminate(context.Background()) })
	ep, err := c.PortEndpoint(ctx, "6379/tcp", "")
	if err != nil {
		t.Fatal(err)
	}
	vc, err := valkey.NewClient(valkey.ClientOption{InitAddress: []string{ep}, DisableCache: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(vc.Close)
	return window.New(vc), vc
}
