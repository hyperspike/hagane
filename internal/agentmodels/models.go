// Package agentmodels is the allowlist of models and providers for agent
// tasks (docs/design/agent-models.md): its entries, how a model's name is
// normalised before it is matched, and the forms the allowlist is given to
// a task's job in (HAGANE_ALLOWED_MODELS and the OIDC token's claims).
//
// An entry is provider/model, where provider is one of Providers or *,
// and model may hold * for any run of characters: anthropic/claude-*,
// bedrock/claude-sonnet-4-5*, */gpt-4.1. Matching is done in the store
// (hagane_agent_model_allowed), the same way as Match here.
package agentmodels

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Providers are the providers an entry or a report may name.
// Foundry (Microsoft Foundry, Claude on Azure) is its own: its API is
// Anthropic's, not Azure OpenAI's.
var Providers = []string{"anthropic", "bedrock", "vertex", "foundry", "openai", "azure"}

// aliases are other names for Providers, as reports and tools spell them.
var aliases = map[string]string{
	"anthropic": "anthropic", "claude": "anthropic",
	"bedrock": "bedrock", "aws": "bedrock", "amazon": "bedrock", "amazon-bedrock": "bedrock", "aws-bedrock": "bedrock",
	"openai": "openai",
	"vertex": "vertex", "vertex-ai": "vertex", "vertexai": "vertex", "google": "vertex", "gcp": "vertex",
	"google-vertex": "vertex", "gemini": "vertex",
	"azure": "azure", "azure-openai": "azure", "azureopenai": "azure", "azure-ai": "azure",
	"foundry": "foundry", "azure-foundry": "foundry", "azure-ai-foundry": "foundry", "microsoft-foundry": "foundry",
}

// Bedrock's model IDs: an optional cross-region inference profile's
// prefix, the model's maker, the model, and a version: us.anthropic.
// claude-sonnet-4-5-20250929-v1:0.
var (
	bedrockRegions = []string{"us", "eu", "apac", "global", "us-gov", "jp", "au", "ca"}
	bedrockMakers  = []string{"anthropic", "amazon", "meta", "mistral", "cohere", "ai21", "deepseek", "openai", "qwen",
		"writer", "stability", "twelvelabs", "luma"}
	bedrockVersion = regexp.MustCompile(`-v[0-9]+(:[0-9]+)?$`)
	vertexDate     = regexp.MustCompile(`^[0-9]{8}$`)
)

// Unrestricted is the allowlist given to a job when nothing restricts it.
const Unrestricted = "*/*"

// MaxEntries is the longest list an org or an agent may set.
const MaxEntries = 100

var entryRe = regexp.MustCompile(`^(\*|[a-z]+)/[a-z0-9._:*-]{1,200}$`)
var modelRe = regexp.MustCompile(`^[a-z0-9._:-]{1,200}$`)

// Entries are a list as set: each trimmed and lowercased, its provider's
// alias resolved, duplicates dropped, in order. An error says which entry
// is wrong and why.
func Entries(in []string) ([]string, error) {
	if len(in) > MaxEntries {
		return nil, fmt.Errorf("at most %d entries", MaxEntries)
	}
	out := make([]string, 0, len(in))
	for _, e := range in {
		e = strings.ToLower(strings.TrimSpace(e))
		p, m, ok := strings.Cut(e, "/")
		if !ok {
			return nil, fmt.Errorf("%q isn't provider/model, such as anthropic/claude-*", e)
		}
		if p != "*" {
			c, known := aliases[p]
			if !known {
				return nil, fmt.Errorf("%q: the provider is one of %s, or *", e, strings.Join(Providers, ", "))
			}
			p = c
		}
		e = p + "/" + m
		if !entryRe.MatchString(e) {
			return nil, fmt.Errorf("%q: a model is letters, digits and . _ : - , with * for any run of them", e)
		}
		if !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	return out, nil
}

// Normalise is a reported model's name as the allowlist matches it:
// provider/model, lowercased, with
//   - a provider's alias resolved (aws/... is bedrock/...);
//   - Bedrock's region and maker prefixes and its -vN:M version taken off
//     (us.anthropic.claude-sonnet-4-5-20250929-v1:0 is
//     bedrock/claude-sonnet-4-5-20250929);
//   - Vertex's @date made -date, and any other @version taken off
//     (claude-sonnet-4-5@20250929 is vertex/claude-sonnet-4-5-20250929).
//
// A name without a provider is Bedrock's when it has Bedrock's shape,
// Vertex's when it has an @, and otherwise has none: "/model", which only
// an entry whose provider is * matches. An error is a name nothing could
// match.
func Normalise(name string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(name))
	provider := ""
	if p, m, ok := strings.Cut(s, "/"); ok {
		c, known := aliases[p]
		if !known {
			return "", fmt.Errorf("%q: the provider is one of %s", name, strings.Join(Providers, ", "))
		}
		provider, s = c, m
	}
	if strings.ContainsAny(s, "*/") || s == "" {
		return "", fmt.Errorf("%q isn't a model's name", name)
	}
	// Bedrock's shape: a known maker's prefix, after a region's maybe.
	bedrock := false
	if r, rest, ok := strings.Cut(s, "."); ok && slices.Contains(bedrockRegions, r) {
		if mk, _, ok := strings.Cut(rest, "."); ok && slices.Contains(bedrockMakers, mk) {
			s = rest
		}
	}
	if mk, rest, ok := strings.Cut(s, "."); ok && slices.Contains(bedrockMakers, mk) && rest != "" {
		s, bedrock = rest, true
	}
	if bedrock || provider == "bedrock" {
		if v := bedrockVersion.FindString(s); v != "" && v != s {
			s, bedrock = strings.TrimSuffix(s, v), true
		}
	}
	vertex := false
	if m, v, ok := strings.Cut(s, "@"); ok {
		vertex = true
		if vertexDate.MatchString(v) {
			s = m + "-" + v
		} else {
			s = m
		}
	}
	if provider == "" {
		switch {
		case bedrock:
			provider = "bedrock"
		case vertex:
			provider = "vertex"
		}
	}
	if !modelRe.MatchString(s) {
		return "", fmt.Errorf("%q isn't a model's name", name)
	}
	return provider + "/" + s, nil
}

// glob is pattern's regular expression, anchored, for a model part.
func glob(pattern string) string {
	parts := strings.Split(pattern, "*")
	for i, p := range parts {
		parts[i] = regexp.QuoteMeta(p)
	}
	return strings.Join(parts, ".*")
}

// Match says whether model (as Normalise gives it) is matched by entry.
func Match(entry, model string) bool {
	ep, em, _ := strings.Cut(entry, "/")
	mp, mm, _ := strings.Cut(model, "/")
	if ep != "*" && ep != mp {
		return false
	}
	ok, _ := regexp.MatchString("^"+glob(em)+"$", mm)
	return ok
}

// Allowed says whether model is matched by an entry of list; a nil list
// is no restriction.
func Allowed(list []string, model string) bool {
	if list == nil {
		return true
	}
	return slices.ContainsFunc(list, func(e string) bool { return Match(e, model) })
}

// Within says whether each entry of narrow is within an entry of wide:
// read as a model's name, it is matched by one. So anything it matches,
// that one matches. An empty wide is everything.
func Within(narrow, wide []string) error {
	if len(wide) == 0 {
		return nil
	}
	for _, n := range narrow {
		if !Allowed(wide, n) {
			return fmt.Errorf("%s isn't within the org's allowlist", n)
		}
	}
	return nil
}

// Env is the list as HAGANE_ALLOWED_MODELS has it: entries joined by
// commas; Unrestricted for no restriction (nil), and empty for nothing
// allowed.
func Env(list []string) string {
	if list == nil {
		return Unrestricted
	}
	return strings.Join(list, ",")
}

// Claim is the list as the hagane_models claim has it: [*/*] for no
// restriction.
func Claim(list []string) []string {
	if list == nil {
		return []string{Unrestricted}
	}
	return append([]string{}, list...)
}

// makers' prefixes, as a regular expression's alternatives.
func alts(xs []string) string {
	q := make([]string, len(xs))
	for i, x := range xs {
		q[i] = regexp.QuoteMeta(x)
	}
	return strings.Join(q, "|")
}

// Regex is the list as the hagane_model_regex claim has it: an RE2
// expression, for CEL's matches(), that a model a gateway is asked for
// (llm.requestModel) matches when some entry's model part would match it
// once normalised. It ignores providers: a gateway's routes choose those,
// so a name may start with any one provider/ (as agentgateway's own
// examples name models anthropic/*). It takes Bedrock's prefixes and
// version, and Vertex's @.
func Regex(list []string) string {
	if list == nil {
		return "^.*$"
	}
	var ms []string
	for _, e := range list {
		_, m, _ := strings.Cut(e, "/")
		// A Vertex @date stands where the entry has -date.
		ms = append(ms, strings.ReplaceAll(glob(m), "-", "[-@]"))
	}
	if len(ms) == 0 {
		return "^[^\\s\\S]$" // matches nothing
	}
	return "(?i)^(?:[a-z0-9._-]+/)?(?:(?:" + alts(bedrockRegions) + ")\\.)?(?:(?:" + alts(bedrockMakers) + ")\\.)?(?:" + strings.Join(ms, "|") +
		")(?:-v[0-9]+(?::[0-9]+)?)?(?:@[a-z0-9._-]+)?$"
}
