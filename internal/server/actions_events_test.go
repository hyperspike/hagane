package server_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/webhook"
)

// TestActionsWebhookEvents (S4 A8): a run's and its job's status changes
// reach webhooks as workflow_run and workflow_job events, GitHub-shaped.
func TestActionsWebhookEvents(t *testing.T) {
	t.Parallel()
	r := newActionsRig(t)
	h, git := r.h, r.h.srv.Git
	if _, err := h.srv.DB.Super.Exec(ctx, `UPDATE principals SET gitdb_id = 42 WHERE id = $1`, fixture.Bob); err != nil {
		t.Fatal(err)
	}
	git.UserIDs = map[string]int64{"bob": 42}
	r.drain(t)
	rcv := newReceiver(t)
	w := webhook.New(h.srv.DB.App, webhook.Options{HTTP: rcv.Client(), Secrets: h.srv.Secrets, Now: func() time.Time { return fixture.Now }})
	hk, err := h.as(fixture.TokenAlice).CreateRepoWebhookWithResponse(ctx, "acme", "widgets", client.CreateWebhook{Url: rcv.URL + "/ci",
		Events: []string{"workflow_run.*", "workflow_job.*"}})
	want(t, "a hook", hk, err, 201)

	git.PushAs(fixture.RepoWidgets, "main", "CI", map[string]string{".github/workflows/ci.yml": pushOnly}, 42)
	r.drain(t)
	run := r.runner(t, "widgets", client.RunnerStandard)
	task := run.fetch(t)
	if task == nil {
		t.Fatal("no task")
	}
	run.finish(t, task)
	if _, err := w.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	type payload struct {
		Run struct {
			RunNumber   int64 `json:"run_number"`
			Path, Event string
			Status      string
			Conclusion  *string
			HeadBranch  string `json:"head_branch"`
			Actor       string
		} `json:"workflow_run"`
		Job struct {
			Name, Status string
			Conclusion   *string
			Labels       []string
			RunnerName   *string `json:"runner_name"`
		} `json:"workflow_job"`
	}
	var types []string
	var last map[string]payload = map[string]payload{}
	for _, d := range rcv.take("/ci") {
		var e struct {
			Type    string
			Payload payload
		}
		if err := json.Unmarshal(d.body, &e); err != nil {
			t.Fatal(err)
		}
		if d.header.Get("X-Hagane-Event") != e.Type {
			t.Errorf("header %q, type %q", d.header.Get("X-Hagane-Event"), e.Type)
		}
		types = append(types, e.Type)
		last[e.Type] = e.Payload
	}
	slices.Sort(types)
	if wantTypes := []string{"workflow_job.completed", "workflow_job.in_progress", "workflow_job.queued",
		"workflow_run.completed", "workflow_run.in_progress", "workflow_run.requested"}; !slices.Equal(types, wantTypes) {
		t.Fatalf("events: %v, want %v", types, wantTypes)
	}
	rc := last["workflow_run.completed"].Run
	if rc.Status != "completed" || rc.Conclusion == nil || *rc.Conclusion != "success" || rc.Path != ".github/workflows/ci.yml" ||
		rc.Event != "push" || rc.HeadBranch != "main" || rc.Actor != "bob" || rc.RunNumber != 1 {
		t.Errorf("run completed: %+v", rc)
	}
	if rq := last["workflow_run.requested"].Run; rq.Status != "queued" || rq.Conclusion != nil {
		t.Errorf("run requested: %+v", rq)
	}
	jc := last["workflow_job.completed"].Job
	if jc.Name != "test" || jc.Status != "completed" || jc.Conclusion == nil || *jc.Conclusion != "success" ||
		!slices.Equal(jc.Labels, []string{"linux"}) || jc.RunnerName == nil || *jc.RunnerName != "standard" {
		t.Errorf("job completed: %+v", jc)
	}
	if jq := last["workflow_job.queued"].Job; jq.Status != "queued" || jq.RunnerName != nil {
		t.Errorf("job queued: %+v", jq)
	}
}
