// Package version holds the build's version, set at link time:
//
//	go build -ldflags "-X github.com/hyperspike/hagane/internal/codeboard/version.Version=1.2.3"
//
// Every process reports it (the MCP server, the portal, the client's
// User-Agent, telemetry), so it lives here rather than in any one of them.
// It imports nothing, so any package can depend on it.
package version

// Version is this build's version; "0.1.0-dev" when not set at link time.
var Version = "0.1.0-dev"
