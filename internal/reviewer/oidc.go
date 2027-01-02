package reviewer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

// The token-file variables of the SDKs' web identity credentials. Each is
// set to the file of Actions ID tokens, unless set already, when the rest
// of its provider's settings are there.
var tokenFiles = []struct{ file, needs string }{
	{"ANTHROPIC_IDENTITY_TOKEN_FILE", "ANTHROPIC_FEDERATION_RULE_ID"}, // Anthropic's workload identity federation
	{"AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ROLE_ARN"},                   // Bedrock
	{"AZURE_FEDERATED_TOKEN_FILE", "AZURE_CLIENT_ID"},                 // Foundry and Azure OpenAI, by Entra ID
}

// OIDC writes an Actions ID token for audience to a file and keeps it
// fresh until ctx ends, for the providers' web identity credentials.
// Hagane gives agent runs ID tokens only where the org's Actions policy
// sets agent_oidc, and only to a job whose permissions grant id-token:
// write. Tokens last 10 minutes, so it fetches one every 4.
func OIDC(ctx context.Context, audience, file string, hc *http.Client) (string, error) {
	file, err := IDTokens(ctx, "REVIEWER_OIDC_AUDIENCE", audience, file, hc)
	if err != nil {
		return "", err
	}
	for _, t := range tokenFiles {
		if os.Getenv(t.file) == "" && os.Getenv(t.needs) != "" {
			_ = os.Setenv(t.file, file)
		}
	}
	return file, nil
}

// IDTokens writes an Actions ID token for audience to file (a temporary
// one when empty) and keeps it fresh until ctx ends, fetching one every 4
// minutes. setting names the variable that asked for it, for the error.
func IDTokens(ctx context.Context, setting, audience, file string, hc *http.Client) (string, error) {
	reqURL, reqTok := os.Getenv("ACTIONS_ID_TOKEN_REQUEST_URL"), os.Getenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN")
	if reqURL == "" || reqTok == "" {
		return "", errors.New(setting + " is set but the job has no ID token: give it permissions id-token: write, " +
			"and set agent_oidc in the org's Actions policy for this repo")
	}
	if file == "" {
		dir, err := os.MkdirTemp("", "hagane-reviewer-oidc")
		if err != nil {
			return "", err
		}
		file = filepath.Join(dir, "token")
	}
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	fetch := func() error {
		u, err := url.Parse(reqURL)
		if err != nil {
			return err
		}
		q := u.Query()
		q.Set("audience", audience)
		u.RawQuery = q.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil) // #nosec G704 -- the runner's ACTIONS_ID_TOKEN_REQUEST_URL
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+reqTok)
		res, err := hc.Do(req) // #nosec G704 -- the runner's ACTIONS_ID_TOKEN_REQUEST_URL
		if err != nil {
			return err
		}
		defer func() { _ = res.Body.Close() }()
		b, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		var v struct {
			Value string `json:"value"`
		}
		if res.StatusCode != http.StatusOK || json.Unmarshal(b, &v) != nil || v.Value == "" {
			return fmt.Errorf("an ID token: %s", res.Status)
		}
		tmp := file + ".new"
		if err := os.WriteFile(tmp, []byte(v.Value), 0o600); err != nil {
			return err
		}
		return os.Rename(tmp, file)
	}
	if err := fetch(); err != nil {
		return "", err
	}
	go func() {
		tick := time.NewTicker(4 * time.Minute)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if err := fetch(); err != nil {
					slog.Warn("refreshing the ID token", "err", err)
				}
			}
		}
	}()
	return file, nil
}
