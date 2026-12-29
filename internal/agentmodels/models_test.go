package agentmodels

import (
	"regexp"
	"slices"
	"testing"
)

func TestNormalise(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"claude-sonnet-4-5":                             "/claude-sonnet-4-5",
		"anthropic/claude-sonnet-4-5-20250929":          "anthropic/claude-sonnet-4-5-20250929",
		"Anthropic/Claude-Opus-4-1":                     "anthropic/claude-opus-4-1",
		"anthropic.claude-sonnet-4-5-20250929-v1:0":     "bedrock/claude-sonnet-4-5-20250929",
		"us.anthropic.claude-sonnet-4-5-20250929-v1:0":  "bedrock/claude-sonnet-4-5-20250929",
		"global.anthropic.claude-haiku-4-5-20251001-v1": "bedrock/claude-haiku-4-5-20251001",
		"bedrock/us.anthropic.claude-opus-4-1-v1:0":     "bedrock/claude-opus-4-1",
		"aws/meta.llama3-70b-instruct-v1:0":             "bedrock/llama3-70b-instruct",
		"claude-sonnet-4-5@20250929":                    "vertex/claude-sonnet-4-5-20250929",
		"google/claude-opus-4-1@latest":                 "vertex/claude-opus-4-1",
		"vertex/gemini-2.5-pro":                         "vertex/gemini-2.5-pro",
		"openai/gpt-4.1":                                "openai/gpt-4.1",
		"gpt-4.1":                                       "/gpt-4.1",
		"azure-openai/gpt-4o":                           "azure/gpt-4o",
		"foundry/claude-sonnet-4-5":                     "foundry/claude-sonnet-4-5",
		"azure-foundry/claude-opus-4-1":                 "foundry/claude-opus-4-1",
		"openai.gpt-oss-120b-1:0":                       "bedrock/gpt-oss-120b-1:0",
	} {
		got, err := Normalise(in)
		if err != nil || got != want {
			t.Errorf("Normalise(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "mystery/gpt-4", "anthropic/claude-*", "a/b/c", "claude sonnet"} {
		if got, err := Normalise(bad); err == nil {
			t.Errorf("Normalise(%q) = %q, want an error", bad, got)
		}
	}
}

func TestEntries(t *testing.T) {
	t.Parallel()
	got, err := Entries([]string{" Anthropic/claude-* ", "aws/claude-sonnet-4-5*", "*/gpt-4.1", "anthropic/claude-*"})
	if err != nil || !slices.Equal(got, []string{"anthropic/claude-*", "bedrock/claude-sonnet-4-5*", "*/gpt-4.1"}) {
		t.Fatalf("Entries = %q, %v", got, err)
	}
	for _, bad := range []string{"claude-*", "mystery/x", "anthropic/", "anthropic/claude sonnet", "anthropic/a%b"} {
		if _, err := Entries([]string{bad}); err == nil {
			t.Errorf("Entries(%q): want an error", bad)
		}
	}
}

func TestMatchAndWithin(t *testing.T) {
	t.Parallel()
	list := []string{"anthropic/claude-*", "bedrock/claude-sonnet-4-5*", "*/gpt-4.1"}
	for model, want := range map[string]bool{
		"anthropic/claude-opus-4-1":          true,
		"bedrock/claude-sonnet-4-5-20250929": true,
		"bedrock/claude-opus-4-1":            false,
		"vertex/claude-opus-4-1":             false,
		"openai/gpt-4.1":                     true,
		"/gpt-4.1":                           true,
		"/claude-opus-4-1":                   false, // no provider: only a * entry
		"openai/gpt-4.10":                    false,
		"openai/gpt-4x1":                     false, // . is a dot
	} {
		if got := Allowed(list, model); got != want {
			t.Errorf("Allowed(%q) = %v, want %v", model, got, want)
		}
	}
	if !Allowed(nil, "openai/anything") || Allowed([]string{}, "openai/anything") {
		t.Error("nil is no restriction, empty is nothing")
	}
	if err := Within([]string{"anthropic/claude-sonnet-*", "bedrock/claude-sonnet-4-5-2025*"}, list); err != nil {
		t.Error(err)
	}
	if err := Within([]string{"anthropic/*"}, list); err == nil {
		t.Error("anthropic/* is wider than anthropic/claude-*")
	}
	if err := Within([]string{"*/claude-*"}, list); err == nil {
		t.Error("*/claude-* is wider than any one provider's")
	}
	if err := Within([]string{"openai/gpt-5"}, nil); err != nil {
		t.Error("an empty org list is everything")
	}
}

func TestRegex(t *testing.T) {
	t.Parallel()
	re := regexp.MustCompile(Regex([]string{"anthropic/claude-sonnet-4-5*", "openai/gpt-4.1"}))
	for model, want := range map[string]bool{
		"claude-sonnet-4-5":                            true,
		"claude-sonnet-4-5-20250929":                   true,
		"us.anthropic.claude-sonnet-4-5-20250929-v1:0": true,
		"claude-sonnet-4-5@20250929":                   true,
		"claude-opus-4-1":                              false,
		"gpt-4.1":                                      true,
		"gpt-4x1":                                      false,
		"gpt-4.1-mini":                                 false,
		"x-claude-sonnet-4-5":                          false,
		// A provider in front, as a gateway's model names may have it.
		"anthropic/claude-sonnet-4-5":                          true,
		"bedrock/us.anthropic.claude-sonnet-4-5-20250929-v1:0": true,
		"openai/gpt-4.1": true,
		"a/b/gpt-4.1":    false,
		"/gpt-4.1":       false,
	} {
		if got := re.MatchString(model); got != want {
			t.Errorf("Regex matches %q = %v, want %v", model, got, want)
		}
	}
	if !regexp.MustCompile(Regex(nil)).MatchString("anything") {
		t.Error("nil is no restriction")
	}
	if none := regexp.MustCompile(Regex([]string{})); none.MatchString("") || none.MatchString("gpt-4.1") {
		t.Error("an empty list matches nothing")
	}
	if Env(nil) != Unrestricted || Env([]string{}) != "" || Env([]string{"a/b", "c/d"}) != "a/b,c/d" {
		t.Error("Env")
	}
}
