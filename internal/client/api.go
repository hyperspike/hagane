package client

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/graphapi"
)

// API talks to a Codeboard server.
type API struct {
	// Base is the server's URL, e.g. https://codeboard.example.com.
	Base  string
	Token string
	HTTP  *http.Client
	// UserAgent identifies the client in the server's attribution.
	UserAgent string
}

// IngestConflict is a 409 from the ingest endpoint.
type IngestConflict struct {
	CurrentHead      string
	CurrentExtractor string
	Message          string
}

func (e *IngestConflict) Error() string { return e.Message }

// APIError is any other refusal.
type APIError struct {
	Status     int
	Code       string
	Message    string
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	return fmt.Sprintf("codeboard server: %d %s: %s", e.Status, e.Code, e.Message)
}

// Ingest posts one ingest, gzip-compressed.
func (a *API) Ingest(ctx context.Context, in codegraph.IngestInput) (codegraph.IngestResult, error) {
	var body bytes.Buffer
	zw := gzip.NewWriter(&body)
	if err := json.NewEncoder(zw).Encode(in); err != nil {
		return codegraph.IngestResult{}, err
	}
	if err := zw.Close(); err != nil {
		return codegraph.IngestResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(a.Base, "/")+graphapi.Path, &body)
	if err != nil {
		return codegraph.IngestResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+a.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	if a.UserAgent != "" {
		req.Header.Set("User-Agent", a.UserAgent)
	}
	hc := a.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 5 * time.Minute}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return codegraph.IngestResult{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return codegraph.IngestResult{}, err
	}
	if resp.StatusCode == http.StatusOK {
		var res codegraph.IngestResult
		if err := json.Unmarshal(raw, &res); err != nil {
			return res, fmt.Errorf("codeboard server: unreadable ingest result: %w", err)
		}
		return res, nil
	}
	var body2 struct {
		Error struct {
			Code             string `json:"code"`
			Message          string `json:"message"`
			CurrentHead      string `json:"current_head"`
			CurrentExtractor string `json:"current_extractor"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &body2)
	if resp.StatusCode == http.StatusConflict {
		return codegraph.IngestResult{}, &IngestConflict{CurrentHead: body2.Error.CurrentHead,
			CurrentExtractor: body2.Error.CurrentExtractor, Message: body2.Error.Message}
	}
	e := &APIError{Status: resp.StatusCode, Code: body2.Error.Code, Message: body2.Error.Message}
	if e.Code == "" {
		e.Code, e.Message = http.StatusText(resp.StatusCode), strings.TrimSpace(string(raw))
	}
	if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil {
		e.RetryAfter = time.Duration(s) * time.Second
	}
	return codegraph.IngestResult{}, e
}
