// Package reviewer is Hagane's built-in reviewer agent
// (docs/design/reviewer-agent.md): a program an agent task's workflow runs
// on an agent runner. It reads the task's pull request through Hagane's
// API with the task's token, asks a model for a review, posts it as a
// comment review with line comments, reports what the model used, and ends
// the task.
//
// It runs as an ordinary agent task, so budgets, the trusted-workflow
// policy, the task's token and approval rules all apply as they do to any
// agent: the reviewer is given nothing an agent isn't.
package reviewer

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// The providers. Anthropic, Bedrock, Vertex and Foundry speak Anthropic's
// Messages API (through the Anthropic SDK's clients for each); OpenAI and
// Azure OpenAI speak OpenAI's Chat Completions (through openai-go).
const (
	Anthropic = "anthropic"
	Bedrock   = "bedrock"
	Vertex    = "vertex"
	Foundry   = "foundry"
	OpenAI    = "openai"
	Azure     = "azure"
)

// Providers are the names REVIEWER_PROVIDER and HAGANE_ALLOWED_MODELS use.
var Providers = []string{Anthropic, Bedrock, Vertex, Foundry, OpenAI, Azure}

// Messages says the provider speaks Anthropic's Messages API.
func Messages(provider string) bool {
	return provider == Anthropic || provider == Bedrock || provider == Vertex || provider == Foundry
}

// Defaults.
const (
	DefaultModel        = "claude-opus-5-5"
	DefaultBedrockModel = "anthropic.claude-opus-5-5"
	DefaultEffort       = "high"
	DefaultMaxFiles     = 100
	DefaultMaxBytes     = 400_000
	DefaultMaxTokens    = 32_000
)

// Config is what a run is told, from its environment.
type Config struct {
	// Hagane.
	URL, Token  string // HAGANE_URL (or GITHUB_SERVER_URL), HAGANE_AGENT_TOKEN
	Owner, Repo string // GITHUB_REPOSITORY, or HAGANE_REPOSITORY
	Task        int64  // REVIEWER_TASK, or github.event.agent_task.number

	// The model.
	Provider  string // REVIEWER_PROVIDER, default anthropic
	Model     string // REVIEWER_MODEL
	Effort    string // REVIEWER_EFFORT: low, medium, high, xhigh, max
	MaxTokens int64  // REVIEWER_MAX_TOKENS: the reply's cap
	Gateway   string // MODEL_GATEWAY_URL: the runner's model gateway, which holds the keys
	Allowed   string // HAGANE_ALLOWED_MODELS: provider/model globs, comma-separated

	// What it reads.
	MaxFiles int // REVIEWER_MAX_FILES: files of the diff given to the model
	MaxBytes int // REVIEWER_MAX_BYTES: bytes of patch given to the model

	// Prices in dollars per million tokens, when the model isn't in the
	// table (REVIEWER_PRICE_INPUT, REVIEWER_PRICE_OUTPUT).
	PriceIn, PriceOut float64
	priced            bool

	// OIDC: an Actions ID token for this audience is written to a file for
	// the cloud SDKs' web identity credentials (REVIEWER_OIDC_AUDIENCE,
	// REVIEWER_OIDC_TOKEN_FILE).
	OIDCAudience, OIDCFile string
}

// FromEnv reads Config from getenv; the event file (GITHUB_EVENT_PATH)
// gives the task's number when REVIEWER_TASK doesn't.
func FromEnv(getenv func(string) string) (Config, error) {
	c := Config{
		URL:          first(getenv("HAGANE_URL"), getenv("GITHUB_SERVER_URL")),
		Token:        getenv("HAGANE_AGENT_TOKEN"),
		Provider:     strings.ToLower(first(getenv("REVIEWER_PROVIDER"), Anthropic)),
		Model:        getenv("REVIEWER_MODEL"),
		Effort:       strings.ToLower(first(getenv("REVIEWER_EFFORT"), DefaultEffort)),
		Gateway:      strings.TrimRight(getenv("MODEL_GATEWAY_URL"), "/"),
		Allowed:      getenv("HAGANE_ALLOWED_MODELS"),
		OIDCAudience: getenv("REVIEWER_OIDC_AUDIENCE"),
		OIDCFile:     getenv("REVIEWER_OIDC_TOKEN_FILE"),
	}
	var errs []error
	repo := first(getenv("HAGANE_REPOSITORY"), getenv("GITHUB_REPOSITORY"))
	if o, r, ok := strings.Cut(repo, "/"); ok && o != "" && r != "" {
		c.Owner, c.Repo = o, r
	} else {
		errs = append(errs, errors.New("GITHUB_REPOSITORY (or HAGANE_REPOSITORY) must be owner/repo"))
	}
	if c.URL == "" {
		errs = append(errs, errors.New("HAGANE_URL (or GITHUB_SERVER_URL) is required"))
	}
	c.URL = strings.TrimRight(c.URL, "/")
	if c.Token == "" {
		errs = append(errs, errors.New("HAGANE_AGENT_TOKEN is required: run the reviewer from an agent_task workflow"))
	}
	if t := getenv("REVIEWER_TASK"); t != "" {
		n, err := strconv.ParseInt(t, 10, 64)
		if err != nil || n < 1 {
			errs = append(errs, fmt.Errorf("REVIEWER_TASK %q is not a task number", t))
		}
		c.Task = n
	} else if p := getenv("GITHUB_EVENT_PATH"); p != "" {
		n, err := taskFromEvent(p)
		if err != nil {
			errs = append(errs, err)
		}
		c.Task = n
	} else {
		errs = append(errs, errors.New("no task: set REVIEWER_TASK, or run from an agent_task workflow (GITHUB_EVENT_PATH)"))
	}
	if !contains(Providers, c.Provider) {
		errs = append(errs, fmt.Errorf("REVIEWER_PROVIDER %q is not one of %s", c.Provider, strings.Join(Providers, ", ")))
	}
	if c.Model == "" {
		switch {
		case c.Provider == Bedrock:
			c.Model = DefaultBedrockModel
		case Messages(c.Provider):
			c.Model = DefaultModel
		default:
			errs = append(errs, fmt.Errorf("REVIEWER_MODEL is required for %s (for Azure, the deployment's name)", c.Provider))
		}
	}
	if !contains([]string{"low", "medium", "high", "xhigh", "max"}, c.Effort) {
		errs = append(errs, fmt.Errorf("REVIEWER_EFFORT %q is not low, medium, high, xhigh or max", c.Effort))
	}
	var err error
	if c.MaxFiles, err = intEnv(getenv, "REVIEWER_MAX_FILES", DefaultMaxFiles); err != nil {
		errs = append(errs, err)
	}
	if c.MaxBytes, err = intEnv(getenv, "REVIEWER_MAX_BYTES", DefaultMaxBytes); err != nil {
		errs = append(errs, err)
	}
	mt, err := intEnv(getenv, "REVIEWER_MAX_TOKENS", DefaultMaxTokens)
	if err != nil {
		errs = append(errs, err)
	}
	c.MaxTokens = int64(mt)
	in, out := getenv("REVIEWER_PRICE_INPUT"), getenv("REVIEWER_PRICE_OUTPUT")
	if in != "" || out != "" {
		pi, e1 := strconv.ParseFloat(in, 64)
		po, e2 := strconv.ParseFloat(out, 64)
		if e1 != nil || e2 != nil || pi < 0 || po < 0 {
			errs = append(errs, errors.New("REVIEWER_PRICE_INPUT and REVIEWER_PRICE_OUTPUT must both be dollars per million tokens"))
		}
		c.PriceIn, c.PriceOut, c.priced = pi, po, true
	}
	return c, errors.Join(errs...)
}

// taskFromEvent is github.event.agent_task.number from the event file.
func taskFromEvent(path string) (int64, error) {
	b, err := os.ReadFile(path) //nolint:gosec // G304: the runner's own event file
	if err != nil {
		return 0, fmt.Errorf("the event file: %w", err)
	}
	var ev struct {
		AgentTask *struct {
			Number int64 `json:"number"`
		} `json:"agent_task"`
	}
	if err := json.Unmarshal(b, &ev); err != nil || ev.AgentTask == nil || ev.AgentTask.Number < 1 {
		return 0, errors.New("the event isn't an agent task's: run the reviewer from a workflow with on: agent_task")
	}
	return ev.AgentTask.Number, nil
}

// Allowed says whether provider/model is in HAGANE_ALLOWED_MODELS, which
// lists provider/model entries with * globs; an empty list allows all.
// What it says when not.
func Allowed(list, provider, model string) (bool, string) {
	if strings.TrimSpace(list) == "" {
		return true, ""
	}
	want := provider + "/" + model
	var entries []string
	for _, e := range strings.Split(list, ",") {
		if e = strings.TrimSpace(e); e == "" {
			continue
		}
		entries = append(entries, e)
		if glob(e).MatchString(want) {
			return true, ""
		}
	}
	return false, fmt.Sprintf("the model %s isn't allowed here: HAGANE_ALLOWED_MODELS allows %s", want, strings.Join(entries, ", "))
}

// glob is an entry as a whole-string match: * is any run of characters,
// / included, and nothing else is special. Case is ignored.
func glob(e string) *regexp.Regexp {
	parts := strings.Split(e, "*")
	for i, p := range parts {
		parts[i] = regexp.QuoteMeta(p)
	}
	return regexp.MustCompile("(?i)^" + strings.Join(parts, ".*") + "$")
}

func intEnv(getenv func(string) string, name string, def int) (int, error) {
	v := getenv(name)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return def, fmt.Errorf("%s %q must be a positive number", name, v)
	}
	return n, nil
}

func first(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if x == y {
			return true
		}
	}
	return false
}
