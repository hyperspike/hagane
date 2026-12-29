package reviewer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/bedrock"
	"github.com/anthropics/anthropic-sdk-go/v2/foundry"
	aoption "github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/anthropics/anthropic-sdk-go/v2/vertex"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/azure"
	ooption "github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/shared"
	"golang.org/x/oauth2/google"
)

// Reply is what the model said, and what it used.
type Reply struct {
	Text  string
	Usage Usage
	// Refused says the model declined; Why says what it gave as the reason.
	Refused bool
	Why     string
	// Truncated says it ran out of tokens before it finished.
	Truncated bool
}

// Usage is one model's tokens.
type Usage struct {
	Model                 string
	Input, Output, Cached int64
}

// Model asks a model for a reply to system and user.
type Model interface {
	Ask(ctx context.Context, system, user string) (Reply, error)
}

// Options are what NewModel may be given beside the Config, for tests:
// base URLs of fakes, and an HTTP client.
type Options struct {
	// BaseURL replaces the provider's endpoint (never through a gateway,
	// which has its own).
	BaseURL string
	// HTTPClient is used for the model's requests.
	HTTPClient *http.Client
	// APIKey, for tests, is the provider's key in place of its
	// environment's credential chain.
	APIKey string
	// VertexCredentials, for tests, replaces Google's default credentials.
	VertexCredentials *google.Credentials
	VertexProject     string
	// GatewayTokenFile holds the job's ID token for the gateway
	// (IDTokens, for REVIEWER_GATEWAY_AUDIENCE). Read for each call, as
	// it's refreshed, and sent as Authorization: Bearer.
	GatewayTokenFile string
}

// NewModel makes the model c names. Through a gateway (MODEL_GATEWAY_URL)
// it sends Anthropic-shaped providers' requests to <gateway>/v1/messages
// and OpenAI-shaped ones' to <gateway>/v1/chat/completions, with no key:
// the gateway adds the provider's credentials. With o.GatewayTokenFile,
// each call carries the job's ID token as Authorization: Bearer.
func NewModel(ctx context.Context, c Config, o Options) (Model, error) {
	if c.Gateway != "" {
		if Messages(c.Provider) {
			opts := []aoption.RequestOption{aoption.WithoutEnvironmentDefaults(), aoption.WithBaseURL(c.Gateway + "/")}
			opts = append(opts, httpOpt(o)...)
			if o.GatewayTokenFile != "" {
				opts = append(opts, aoption.WithMiddleware(bearerFrom(o.GatewayTokenFile)))
			}
			return claude{svc: anthropic.NewClient(opts...).Messages, c: c}, nil
		}
		opts := []ooption.RequestOption{ooption.WithBaseURL(c.Gateway + "/v1/"), ooption.WithAPIKey("")}
		if o.HTTPClient != nil {
			opts = append(opts, ooption.WithHTTPClient(o.HTTPClient))
		}
		if o.GatewayTokenFile != "" {
			opts = append(opts, ooption.WithMiddleware(bearerFrom(o.GatewayTokenFile)))
		}
		cl := openai.NewClient(opts...)
		return gpt{svc: cl.Chat.Completions, c: c}, nil
	}
	switch c.Provider {
	case Anthropic:
		// The SDK's own credential chain: ANTHROPIC_API_KEY, or workload
		// identity federation (ANTHROPIC_FEDERATION_RULE_ID and the rest).
		var opts []aoption.RequestOption
		if o.BaseURL != "" {
			opts = append(opts, aoption.WithBaseURL(o.BaseURL))
		}
		if o.APIKey != "" {
			opts = append(opts, aoption.WithAPIKey(o.APIKey))
		}
		opts = append(opts, httpOpt(o)...)
		return claude{svc: anthropic.NewClient(opts...).Messages, c: c}, nil
	case Bedrock:
		// Bedrock's Messages endpoint (Mantle): an API key
		// (AWS_BEARER_TOKEN_BEDROCK), or AWS's credential chain, web
		// identity included (AWS_ROLE_ARN, AWS_WEB_IDENTITY_TOKEN_FILE).
		cfg := bedrock.MantleClientConfig{BaseURL: o.BaseURL, APIKey: o.APIKey}
		cl, err := bedrock.NewMantleClient(ctx, cfg, httpOpt(o)...)
		if err != nil {
			return nil, fmt.Errorf("bedrock: %w", err)
		}
		return claude{svc: cl.Messages, c: c}, nil
	case Vertex:
		region, project := first(os.Getenv("CLOUD_ML_REGION"), "global"), first(o.VertexProject, os.Getenv("ANTHROPIC_VERTEX_PROJECT_ID"))
		cfg := vertex.ClientConfig{Region: region, ProjectID: project, Credentials: o.VertexCredentials}
		var opts []aoption.RequestOption
		if o.BaseURL != "" {
			opts = append(opts, aoption.WithBaseURL(o.BaseURL))
		}
		opts = append(opts, httpOpt(o)...)
		cl, err := vertex.NewClient(ctx, cfg, opts...)
		if err != nil {
			return nil, fmt.Errorf("vertex (ANTHROPIC_VERTEX_PROJECT_ID, CLOUD_ML_REGION): %w", err)
		}
		return claude{svc: cl.Messages, c: c}, nil
	case Foundry:
		// Claude on Microsoft Foundry: ANTHROPIC_FOUNDRY_API_KEY, or an
		// Entra ID token from Azure's credential chain (workload identity
		// included: AZURE_CLIENT_ID, AZURE_TENANT_ID,
		// AZURE_FEDERATED_TOKEN_FILE).
		cfg := foundry.ClientConfig{APIKey: first(o.APIKey, os.Getenv("ANTHROPIC_FOUNDRY_API_KEY")), Resource: os.Getenv("ANTHROPIC_FOUNDRY_RESOURCE"),
			BaseURL: first(o.BaseURL, os.Getenv("ANTHROPIC_FOUNDRY_BASE_URL"))}
		if cfg.BaseURL != "" {
			cfg.Resource = ""
		}
		if cfg.APIKey == "" {
			cred, err := azidentity.NewDefaultAzureCredential(nil)
			if err != nil {
				return nil, fmt.Errorf("foundry: no ANTHROPIC_FOUNDRY_API_KEY, and no Azure credential: %w", err)
			}
			cfg.AzureADTokenProvider = func(ctx context.Context) (string, error) {
				t, err := cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{"https://ai.azure.com/.default"}})
				return t.Token, err
			}
		}
		cl, err := foundry.NewClient(cfg, httpOpt(o)...)
		if err != nil {
			return nil, fmt.Errorf("foundry (ANTHROPIC_FOUNDRY_RESOURCE or ANTHROPIC_FOUNDRY_BASE_URL): %w", err)
		}
		return claude{svc: cl.Messages, c: c}, nil
	case OpenAI:
		// OPENAI_API_KEY (and OPENAI_BASE_URL), as the SDK reads them.
		var opts []ooption.RequestOption
		if o.BaseURL != "" {
			opts = append(opts, ooption.WithBaseURL(o.BaseURL))
		}
		if o.APIKey != "" {
			opts = append(opts, ooption.WithAPIKey(o.APIKey))
		}
		if o.HTTPClient != nil {
			opts = append(opts, ooption.WithHTTPClient(o.HTTPClient))
		}
		cl := openai.NewClient(opts...)
		return gpt{svc: cl.Chat.Completions, c: c}, nil
	case Azure:
		endpoint := first(o.BaseURL, os.Getenv("AZURE_OPENAI_ENDPOINT"))
		if endpoint == "" {
			return nil, errors.New("azure: AZURE_OPENAI_ENDPOINT is required")
		}
		opts := []ooption.RequestOption{azure.WithEndpoint(endpoint, first(os.Getenv("AZURE_OPENAI_API_VERSION"), "2024-10-21"))}
		if o.BaseURL != "" {
			opts = append(opts, azure.WithUnsafeAllowHTTP())
		}
		if k := first(o.APIKey, os.Getenv("AZURE_OPENAI_API_KEY")); k != "" {
			opts = append(opts, azure.WithAPIKey(k))
		} else {
			cred, err := azidentity.NewDefaultAzureCredential(nil)
			if err != nil {
				return nil, fmt.Errorf("azure: no AZURE_OPENAI_API_KEY, and no Azure credential: %w", err)
			}
			opts = append(opts, azure.WithTokenCredential(cred))
		}
		if o.HTTPClient != nil {
			opts = append(opts, ooption.WithHTTPClient(o.HTTPClient))
		}
		cl := openai.NewClient(opts...)
		return gpt{svc: cl.Chat.Completions, c: c}, nil
	}
	return nil, fmt.Errorf("no such provider %q", c.Provider)
}

// bearerFrom sets Authorization: Bearer to the token in file, read for
// each request (it's refreshed while the run lasts), in place of any
// credential header. Both SDKs' middleware have this type.
func bearerFrom(file string) aoption.Middleware {
	return func(req *http.Request, next aoption.MiddlewareNext) (*http.Response, error) {
		b, err := os.ReadFile(file) //nolint:gosec // G304: the token file IDTokens writes
		if err != nil {
			return nil, fmt.Errorf("the gateway's ID token: %w", err)
		}
		req.Header.Del("X-Api-Key")
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(b)))
		return next(req)
	}
}

func httpOpt(o Options) []aoption.RequestOption {
	if o.HTTPClient == nil {
		return nil
	}
	return []aoption.RequestOption{aoption.WithHTTPClient(o.HTTPClient)}
}

// claude asks through Anthropic's Messages API: streamed, with adaptive
// thinking at the configured effort.
type claude struct {
	svc anthropic.MessageService
	c   Config
}

func (m claude) Ask(ctx context.Context, system, user string) (Reply, error) {
	adaptive := anthropic.ThinkingConfigAdaptiveParam{}
	params := anthropic.MessageNewParams{
		Model:        anthropic.Model(m.c.Model),
		MaxTokens:    m.c.MaxTokens,
		System:       []anthropic.TextBlockParam{{Text: system}},
		Thinking:     anthropic.ThinkingConfigParamUnion{OfAdaptive: &adaptive},
		OutputConfig: anthropic.OutputConfigParam{Effort: anthropic.OutputConfigEffort(m.c.Effort)},
		Messages:     []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(user))},
	}
	stream := m.svc.NewStreaming(ctx, params)
	msg := anthropic.Message{}
	for stream.Next() {
		if err := msg.Accumulate(stream.Current()); err != nil {
			return Reply{}, fmt.Errorf("the model's reply: %w", err)
		}
	}
	if err := stream.Err(); err != nil {
		return Reply{}, err
	}
	r := Reply{Usage: Usage{Model: m.c.Model, Input: msg.Usage.InputTokens + msg.Usage.CacheCreationInputTokens,
		Output: msg.Usage.OutputTokens, Cached: msg.Usage.CacheReadInputTokens}}
	switch msg.StopReason {
	case anthropic.StopReasonRefusal:
		r.Refused = true
		r.Why = strings.TrimSpace(string(msg.StopDetails.Category) + " " + msg.StopDetails.Explanation)
		return r, nil
	case anthropic.StopReasonMaxTokens:
		r.Truncated = true
	}
	var b strings.Builder
	for _, block := range msg.Content {
		if t, ok := block.AsAny().(anthropic.TextBlock); ok {
			b.WriteString(t.Text)
		}
	}
	r.Text = b.String()
	return r, nil
}

// gpt asks through OpenAI's Chat Completions.
type gpt struct {
	svc openai.ChatCompletionService
	c   Config
}

func (m gpt) Ask(ctx context.Context, system, user string) (Reply, error) {
	params := openai.ChatCompletionNewParams{
		Model:               shared.ChatModel(m.c.Model),
		Messages:            []openai.ChatCompletionMessageParamUnion{openai.SystemMessage(system), openai.UserMessage(user)},
		MaxCompletionTokens: openai.Int(m.c.MaxTokens),
		ReasoningEffort:     shared.ReasoningEffort(m.c.Effort),
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	res, err := m.svc.New(ctx, params)
	if err != nil {
		return Reply{}, err
	}
	r := Reply{Usage: Usage{Model: first(res.Model, m.c.Model), Input: res.Usage.PromptTokens - res.Usage.PromptTokensDetails.CachedTokens,
		Output: res.Usage.CompletionTokens, Cached: res.Usage.PromptTokensDetails.CachedTokens}}
	if len(res.Choices) == 0 {
		return r, errors.New("the model gave no reply")
	}
	ch := res.Choices[0]
	if ch.Message.Refusal != "" {
		r.Refused, r.Why = true, ch.Message.Refusal
		return r, nil
	}
	if ch.FinishReason == "length" {
		r.Truncated = true
	}
	if ch.FinishReason == "content_filter" {
		r.Refused, r.Why = true, "content_filter"
		return r, nil
	}
	r.Text = ch.Message.Content
	return r, nil
}
