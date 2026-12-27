package main

import (
	"context"
	"os"
	"strings"
	"testing"
)

func TestOutboundHosts(t *testing.T) {
	t.Setenv("HAGANE_AIRGAPPED", "")
	got := outboundHosts([]string{"HAGANE_BASE_URL=https://forge.acme.internal", "HAGANE_SMTP_URL=smtp://10.0.0.5:25",
		"HAGANE_GRAPH_REFERENCE_REGISTRIES=go=https://goproxy.acme.corp,npm=https://registry.npmjs.org"})
	var b strings.Builder
	for _, h := range got {
		b.WriteString(h.setting + " " + h.host)
		if h.public {
			b.WriteString(" public")
		}
		b.WriteString("\n")
	}
	s := b.String()
	for _, want := range []string{
		"HAGANE_BASE_URL forge.acme.internal\n",
		"HAGANE_SMTP_URL 10.0.0.5:25\n",
		"HAGANE_GRAPH_REFERENCE_REGISTRIES goproxy.acme.corp\n",
		"HAGANE_GRAPH_REFERENCE_REGISTRIES registry.npmjs.org public\n",
		"(default) HAGANE_GRAPH_ADVISORIES_URL osv-vulnerabilities.storage.googleapis.com public\n",
		"(default) HAGANE_ACTIONS_DEFAULT_URL github.com public\n",
		"(default) HAGANE_GRAPH_REFERENCE_GOSUMDB sum.golang.org public\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in\n%s", want, s)
		}
	}
	// Air-gapped, the public defaults are off.
	t.Setenv("HAGANE_AIRGAPPED", "1")
	for _, h := range outboundHosts([]string{"HAGANE_BASE_URL=https://forge.acme.internal"}) {
		if h.public {
			t.Errorf("air-gapped default: %+v", h)
		}
	}
	if got := defaultActionsURL("https://forge.acme.internal"); got != "https://forge.acme.internal" {
		t.Errorf("air-gapped actions: %q", got)
	}
	t.Setenv("HAGANE_ACTIONS_DEFAULT_URL", "https://mirror.acme.internal")
	if got := defaultActionsURL("https://forge.acme.internal"); got != "https://mirror.acme.internal" {
		t.Errorf("set actions: %q", got)
	}
}

func TestIsPublic(t *testing.T) {
	for host, want := range map[string]bool{"github.com": true, "8.8.8.8": true, "10.1.2.3": false, "localhost": false,
		"db": false, "svc.ns.svc.cluster.local": false, "forge.acme.internal": false, "192.168.1.1": false, "::1": false} {
		if isPublic(host) != want {
			t.Errorf("%s: %v", host, !want)
		}
	}
}

// Air-gapped, the dependency worker fetches nothing and imports no
// advisories unless mirrors are named, and a Go mirror needs its checksum
// database named too.
func TestReferenceWorkerAirgapped(t *testing.T) {
	ctx := context.Background()
	for _, k := range []string{"HAGANE_GRAPH_REFERENCE_REGISTRIES", "HAGANE_GRAPH_REFERENCE_FETCH", "HAGANE_GRAPH_ADVISORIES",
		"HAGANE_GRAPH_ADVISORIES_URL", "HAGANE_GRAPH_REFERENCE_GOSUMDB"} {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
	t.Setenv("HAGANE_AIRGAPPED", "1")
	w, err := referenceWorker(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if w.Fetcher != nil || len(w.Packages) != 0 || w.Advisories != nil {
		t.Fatalf("air-gapped defaults: %+v", w)
	}
	t.Setenv("HAGANE_GRAPH_REFERENCE_REGISTRIES", "npm=https://npm.acme.internal")
	t.Setenv("HAGANE_GRAPH_ADVISORIES_URL", "https://osv.acme.internal")
	if w, err = referenceWorker(ctx, nil); err != nil || len(w.Packages) != 1 || w.Advisories == nil || w.Advisories.Base != "https://osv.acme.internal" {
		t.Fatalf("mirrors: %+v %v", w, err)
	}
	t.Setenv("HAGANE_GRAPH_REFERENCE_REGISTRIES", "go=https://goproxy.acme.internal")
	if _, err = referenceWorker(ctx, nil); err == nil || !strings.Contains(err.Error(), "GOSUMDB") {
		t.Fatalf("a Go mirror without a checksum database: %v", err)
	}
}
