package attest

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// Build types: the shape of a provenance's parameters. Names under the
// project's module path, not pages.
const (
	BuildTypeWorkflow = "https://github.com/hyperspike/hagane/buildtypes/workflow/v1"
	BuildTypePush     = "https://github.com/hyperspike/hagane/buildtypes/push/v1"
)

// Facts are what Hagane knew of a push or a job's request when it was
// made (hagane_attest_facts): copied, as a run may go before its image.
type Facts struct {
	Repository struct {
		ID    string `json:"id"`
		Owner string `json:"owner"`
		Name  string `json:"name"`
	} `json:"repository"`
	PushedBy     *Who   `json:"pushed_by,omitempty"`
	CredentialID string `json:"credential_id,omitempty"`
	Run          *Run   `json:"run,omitempty"`
}

// Who is a principal, and whom it acts for.
type Who struct {
	ID         string `json:"id,omitempty"`
	Login      string `json:"login"`
	Kind       string `json:"kind"`
	OnBehalfOf *Who   `json:"on_behalf_of,omitempty"`
}

// Run is the job's run, task and runner.
type Run struct {
	ID        int64     `json:"id"`
	Number    int64     `json:"number"`
	Attempt   int       `json:"attempt"`
	Workflow  string    `json:"workflow"`
	Event     string    `json:"event"`
	Ref       string    `json:"ref"`
	SHA       string    `json:"sha"`
	SourceSHA string    `json:"source_sha"`
	Trust     string    `json:"trust"`
	Job       string    `json:"job"`
	JobName   string    `json:"job_name"`
	TaskID    int64     `json:"task_id"`
	StartedAt time.Time `json:"started_at"`
	Actor     *Who      `json:"actor,omitempty"`
	Runner    *struct {
		ID     int64    `json:"id"`
		Name   string   `json:"name"`
		Labels []string `json:"labels"`
	} `json:"runner,omitempty"`
}

// Provenance is SLSA v1's predicate.
type Provenance struct {
	BuildDefinition BuildDefinition `json:"buildDefinition"`
	RunDetails      RunDetails      `json:"runDetails"`
}

// BuildDefinition is what was built, and how.
type BuildDefinition struct {
	BuildType            string               `json:"buildType"`
	ExternalParameters   map[string]any       `json:"externalParameters"`
	InternalParameters   map[string]any       `json:"internalParameters,omitempty"`
	ResolvedDependencies []ResourceDescriptor `json:"resolvedDependencies,omitempty"`
}

// ResourceDescriptor is in-toto's.
type ResourceDescriptor struct {
	URI    string            `json:"uri"`
	Digest map[string]string `json:"digest,omitempty"`
}

// RunDetails is who built it, and the run.
type RunDetails struct {
	Builder  Builder        `json:"builder"`
	Metadata *BuildMetadata `json:"metadata,omitempty"`
}

// Builder is the platform that wrote the provenance.
type Builder struct {
	ID string `json:"id"`
}

// BuildMetadata is the run's.
type BuildMetadata struct {
	InvocationID string     `json:"invocationId,omitempty"`
	StartedOn    *time.Time `json:"startedOn,omitempty"`
}

// ParseFacts reads facts' JSON.
func ParseFacts(b []byte) (*Facts, error) {
	var f Facts
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	return &f, nil
}

// NewProvenance is f's provenance, on the Hagane at base (its URL, no
// trailing slash). A job's is a workflow's build; anyone else's (an
// agent's own push) says only who pushed. image names what was pushed,
// for the latter.
func NewProvenance(base string, f *Facts, image string) Provenance {
	base = strings.TrimSuffix(base, "/")
	repoURL := base + "/" + f.Repository.Owner + "/" + f.Repository.Name
	internal := map[string]any{"repository_id": f.Repository.ID}
	if f.PushedBy != nil {
		internal["pushed_by"] = f.PushedBy
	}
	if f.CredentialID != "" {
		internal["credential_id"] = f.CredentialID
	}
	r := f.Run
	if r == nil {
		return Provenance{
			BuildDefinition: BuildDefinition{BuildType: BuildTypePush,
				ExternalParameters: map[string]any{"repository": repoURL, "image": image}, InternalParameters: internal},
			RunDetails: RunDetails{Builder: Builder{ID: base + "/registry"}},
		}
	}
	internal["event"] = r.Event
	internal["run_id"] = r.ID
	internal["run_number"] = r.Number
	internal["run_attempt"] = r.Attempt
	internal["job"] = r.Job
	internal["trust"] = r.Trust
	if r.Actor != nil {
		internal["actor"] = r.Actor
		if r.Actor.OnBehalfOf != nil {
			internal["on_behalf_of"] = r.Actor.OnBehalfOf
		}
	}
	if r.Runner != nil {
		internal["runner"] = r.Runner
	}
	deps := []ResourceDescriptor{{URI: "git+" + repoURL + "@" + r.Ref, Digest: map[string]string{"gitCommit": r.SHA}}}
	if r.SourceSHA != "" && r.SourceSHA != r.SHA {
		deps = append(deps, ResourceDescriptor{URI: "git+" + repoURL + "@" + r.Workflow, Digest: map[string]string{"gitCommit": r.SourceSHA}})
	}
	md := &BuildMetadata{InvocationID: repoURL + "/actions/runs/" + strconv.FormatInt(r.Number, 10) + "/attempts/" + strconv.Itoa(r.Attempt)}
	if !r.StartedAt.IsZero() {
		t := r.StartedAt.UTC()
		md.StartedOn = &t
	}
	return Provenance{
		BuildDefinition: BuildDefinition{BuildType: BuildTypeWorkflow,
			ExternalParameters: map[string]any{"workflow": map[string]any{"repository": repoURL, "path": r.Workflow, "ref": r.Ref}},
			InternalParameters: internal, ResolvedDependencies: deps},
		RunDetails: RunDetails{Builder: Builder{ID: base + "/actions/runner"}, Metadata: md},
	}
}
