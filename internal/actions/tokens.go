// Package actions is Hagane's Actions engine (S4, docs/design/s4-actions.md):
// the runner protocol forgejo-runner and gitea-runner speak, and the runs,
// jobs and tasks they run.
package actions

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"time"
)

// RegistrationPrefix starts a runner registration token.
const RegistrationPrefix = "hgr_"

// NewRegistrationToken makes a registration token and its hash, the only
// thing stored.
func NewRegistrationToken() (token string, hash []byte) {
	return newToken(RegistrationPrefix)
}

// NewRunnerToken is a runner's own credential and its hash, as Register
// gives one: for a just-in-time runner, made by its scaler.
func NewRunnerToken() (token string, hash []byte) { return newToken("") }

// newToken is prefix and 32 random bytes in hex, and its sha256.
func newToken(prefix string) (string, []byte) {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails
	t := prefix + hex.EncodeToString(b)
	return t, Hash(t)
}

// Hash is a token's sha256.
func Hash(t string) []byte {
	h := sha256.Sum256([]byte(t))
	return h[:]
}

// hashEqual compares a token with a stored hash in constant time.
func hashEqual(token string, hash []byte) bool {
	return subtle.ConstantTimeCompare(Hash(token), hash) == 1
}

// JobTokenPrefix starts a job's token: a Hagane API credential of the
// enterprise's Actions bot, good while its task runs.
const JobTokenPrefix = "hgj_"

// AgentTaskPrefix starts the token an agent task's job is given, and
// AgentTaskTokenLife is how long it lives: the longest a job may run.
const AgentTaskPrefix = "hgagent_"

const AgentTaskTokenLife = MaxTimeout * time.Minute

// JitConfig is the encoded_jit_config of a just-in-time runner: base64 of
// a gitea-runner .runner file (its Registration), ephemeral, so the daemon
// takes one task and exits. forgejo-runner reads the same file, but its
// daemon refuses an ephemeral runner; it runs one with one-job and flags.
func JitConfig(id int64, uuid, name, token, url string, labels []string) string {
	b, _ := json.Marshal(struct { // strings and a slice: never fails
		Warning   string   `json:"WARNING"`
		ID        int64    `json:"id"`
		UUID      string   `json:"uuid"`
		Name      string   `json:"name"`
		Token     string   `json:"token"`
		Address   string   `json:"address"`
		Labels    []string `json:"labels"`
		Ephemeral bool     `json:"ephemeral"`
	}{"Made by Hagane for one job.", id, uuid, name, token, url, labels, true})
	return base64.StdEncoding.EncodeToString(b)
}
