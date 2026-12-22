package client

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"

	"github.com/hyperspike/hagane/internal/codeboard/shim"
)

// Getenv reads one setting. An in-process client reads its own
// environment (os.Getenv); a daemon session reads the shim's, falling back
// to the daemon's defaults (DaemonEnv).
type Getenv func(string) string

// SessionEnv is every variable a session's behavior depends on
// (shim.SessionEnv).
var SessionEnv = shim.SessionEnv

// defaultable are the SessionEnv variables the daemon's own configuration
// may supply when a shim leaves them out: where and as whom to connect.
// What identifies a session or its agent (the repository name, the agent
// variables, the host's session id) never comes from another session.
var defaultable = []string{
	"CODEBOARD_SERVER", "CODEBOARD_SCOPE", "CODEBOARD_TOKEN", "CODEBOARD_CA_FILE", "CODEBOARD_CLIENT_SOURCE", "CODEBOARD_CLIENT_REPORT", "CODEBOARD_CLIENT_DECISIONS",
	localGraphEnv, "GH_TOKEN", "GITHUB_TOKEN", "GITHUB_API_URL",
}

// CaptureEnv is the SessionEnv variables set in this process's environment.
func CaptureEnv() map[string]string { return shim.CaptureEnv() }

// FilterEnv keeps the SessionEnv variables of env.
func FilterEnv(env map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range env {
		if slices.Contains(SessionEnv, k) {
			out[k] = v
		}
	}
	return out
}

// LayerEnv reads env, then, for defaultable variables env leaves out,
// defaults.
func LayerEnv(env, defaults map[string]string) Getenv {
	return func(k string) string {
		if v, ok := env[k]; ok {
			return v
		}
		if slices.Contains(defaultable, k) {
			return defaults[k]
		}
		return ""
	}
}

// fingerprint identifies a secret in logs and map keys without revealing
// it.
func fingerprint(secret string) string {
	if secret == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:6])
}
