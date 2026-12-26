package authz_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/actions"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/actions/gen/runner/v1/runnerv1connect"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestGiteaTools runs a shell command (HAGANE_TEST_GITEA_TOOLS) that drives
// other projects' own clients against the compatible API, with acme/gadgets
// to work on: a commit on main, a tag v1.0.0, a labelled pull request, and
// a running job that may write releases. In its environment:
//
//	COMPAT_URL   Hagane's address with /compat/gitea
//	HOST_URL     the address whose root is the compatible API
//	TOKEN        Alice's API token
//	JOB_TOKEN    the job's
//	SHA          main's commit
func TestGiteaTools(t *testing.T) {
	t.Parallel()
	script := os.Getenv("HAGANE_TEST_GITEA_TOOLS")
	if script == "" {
		t.Skip("HAGANE_TEST_GITEA_TOOLS isn't set")
	}
	ctx := context.Background()
	st := giteaStack(t)
	native := st.client(t, fixture.TokenAlice)
	alice := tool{t, st.ts.URL, fixture.TokenAlice}
	c, _ := native.CreateOrgRepositoryWithResponse(ctx, "acme", nil, client.CreateOrgRepositoryJSONRequestBody{
		Name: "gadgets", AutoInit: ptr(true), Visibility: ptr(client.Private)})
	if c.StatusCode() != 201 {
		t.Fatalf("create: %d %s", c.StatusCode(), c.Body)
	}
	const R = "/repos/acme/gadgets"
	for _, b := range []map[string]any{
		{"branch": "main", "message": "app", "changes": []any{map[string]any{"action": "create", "path": "deploy/app.yaml", "content": "a: 1\n"}}},
		{"branch": "feature", "from": "main", "message": "f", "changes": []any{map[string]any{"action": "create", "path": "f", "content": "f\n"}}},
	} {
		j, _ := json.Marshal(b)
		if r, err := native.CommitFilesWithBodyWithResponse(ctx, "acme", "gadgets", "application/json", bytes.NewReader(j)); err != nil || r.StatusCode() != 201 {
			t.Fatalf("commit: %v %s", err, r.Body)
		}
	}
	if l, err := native.CreateLabelWithResponse(ctx, "acme", "gadgets", client.CreateLabel{Name: "preview", Color: "00ff00"}); err != nil || l.StatusCode() != 201 {
		t.Fatalf("label: %v %s", err, l.Body)
	}
	label := dig(alice.call(200, "GET", R+"/labels", nil), 0, "id")
	alice.call(201, "POST", R+"/pulls", map[string]any{"title": "Feature", "head": "feature", "base": "main", "labels": []any{label}})
	sha := fmt.Sprint(dig(alice.call(200, "GET", R+"/branches/main", nil), "commit", "id"))
	// The tag, by way of a release that's then deleted: the tag stays.
	rel := alice.call(201, "POST", R+"/releases", map[string]any{"tag_name": "v1.0.0", "target_commitish": sha})
	alice.call(204, "DELETE", fmt.Sprintf("%s/releases/%.0f", R, dig(rel, "id")), nil)

	actor := uuid.MustParse(fixture.Alice)
	if _, _, err := st.runs.Enqueue(ctx, actions.Run{Repo: c.JSON201.Id, Workflow: "ci.yml", Name: "CI", Event: "push",
		Ref: "refs/tags/v1.0.0", Sha: sha, Source: sha, Actor: &actor, Trust: "trusted", Jobs: []actions.Job{
			{Key: "release", Name: "release", Payload: []byte("{}"), RunsOn: []string{"linux"}, Class: "standard",
				Permissions: []string{"repo.branches.write", "repo.contents.read", "repo.metadata.read", "repo.releases.write"}}}}); err != nil {
		t.Fatal(err)
	}
	rt, err := native.CreateRepoRunnerTokenWithResponse(ctx, "acme", "gadgets", client.CreateRunnerToken{})
	if err != nil || rt.JSON201 == nil {
		t.Fatalf("a runner token: %v %s", err, rt.Body)
	}
	rc := runnerv1connect.NewRunnerServiceClient(st.ts.Client(), st.ts.URL+actions.Prefix)
	reg, err := rc.Register(ctx, connect.NewRequest(&runnerv1.RegisterRequest{Name: "r", Token: rt.JSON201.Token, Labels: []string{"linux:host"}}))
	if err != nil {
		t.Fatal(err)
	}
	req := connect.NewRequest(&runnerv1.FetchTaskRequest{})
	req.Header().Set("x-runner-uuid", reg.Msg.Runner.Uuid)
	req.Header().Set("x-runner-token", reg.Msg.Runner.Token)
	res, err := rc.FetchTask(ctx, req)
	if err != nil || res.Msg.Task == nil {
		t.Fatalf("fetch: %v %v", res, err)
	}

	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(), "COMPAT_URL="+st.ts.URL+"/compat/gitea", "HOST_URL="+giteaHost(st), "TOKEN="+fixture.TokenAlice,
		"JOB_TOKEN="+res.Msg.Task.Context.Fields["token"].GetStringValue(), "SHA="+sha)
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatal(err)
	}
}
