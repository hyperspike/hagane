package actions_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hyperspike/hagane/internal/actions"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/actions/gen/runner/v1/runnerv1connect"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/store/pgtest"
)

var ctx = context.Background()

type env struct {
	t   *testing.T
	d   *pgtest.DB
	st  *store.Store
	svc *actions.Service
	url string
	c   runnerv1connect.RunnerServiceClient
}

func newEnv(t *testing.T) *env { return newEnvWith(t, actions.Options{}) }

// newEnvWith is newEnv with o, whose URL is the test server's.
func newEnvWith(t *testing.T, o actions.Options) *env { return newEnvAt(t, o, nil) }

// newEnvAt is newEnvWith with the URL Hagane gives out (its signed URLs')
// made from the test server's by public, if it's not nil.
func newEnvAt(t *testing.T, o actions.Options, public func(url string) string) *env {
	t.Helper()
	d := pgtest.Shared(t).NewDB(t)
	if err := fixture.Seed(ctx, d.Super, specmeta.Scopes); err != nil {
		t.Fatal(err)
	}
	st := &store.Store{Pool: d.App}
	var handler http.Handler
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(ts.Close)
	o.URL = ts.URL
	if public != nil {
		o.URL = public(ts.URL)
	}
	svc := actions.NewService(st, o)
	mux := http.NewServeMux()
	mux.Handle(actions.Prefix+"/", svc.Handler())
	handler = mux
	return &env{t: t, d: d, st: st, svc: svc, url: ts.URL,
		c: runnerv1connect.NewRunnerServiceClient(ts.Client(), ts.URL+actions.Prefix)}
}

// token makes a registration token as who, for a repo or an org.
func (e *env) token(who string, org, repo *uuid.UUID, class string) (string, error) {
	e.t.Helper()
	tx, q, err := e.st.Tx(ctx, store.Caller{PrincipalID: who}, false)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tok, hash := actions.NewRegistrationToken()
	if _, err := q.CreateRunnerToken(ctx, db.CreateRunnerTokenParams{Org: org, Repo: repo, Class: class, Hash: hash,
		Now: time.Now(), Expires: time.Now().Add(time.Hour)}); err != nil {
		return "", err
	}
	return tok, tx.Commit(ctx)
}

type reg struct {
	*runnerv1.Runner
	c runnerv1connect.RunnerServiceClient
}

func (e *env) register(tok, name string, labels []string, ephemeral bool) reg {
	e.t.Helper()
	r, err := e.c.Register(ctx, connect.NewRequest(&runnerv1.RegisterRequest{Name: name, Token: tok, Labels: labels,
		Version: "test", Ephemeral: ephemeral}))
	if err != nil {
		e.t.Fatalf("register %s: %v", name, err)
	}
	return reg{r.Msg.Runner, e.c}
}

func (r reg) call(req connect.AnyRequest) {
	req.Header().Set("x-runner-uuid", r.Uuid)
	req.Header().Set("x-runner-token", r.Token)
}

func (r reg) fetch(t *testing.T, version int64) *runnerv1.FetchTaskResponse {
	t.Helper()
	req := connect.NewRequest(&runnerv1.FetchTaskRequest{TasksVersion: version})
	r.call(req)
	out, err := r.c.FetchTask(ctx, req)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	return out.Msg
}

func code(err error) connect.Code {
	var ce *connect.Error
	if errors.As(err, &ce) {
		return ce.Code()
	}
	return 0
}

func (e *env) enqueue(runsOn []string, class, trust string) int64 {
	e.t.Helper()
	id, _, err := e.svc.Enqueue(ctx, actions.Run{Repo: uuid.MustParse(fixture.RepoWidgets), Workflow: ".github/workflows/ci.yml",
		Name: "CI", Event: "push", Ref: "refs/heads/main", Sha: "abc123", Source: "abc123", Trust: trust,
		Jobs: []actions.Job{{Key: "build", Name: "build", Payload: []byte("jobs: {build: {runs-on: x, steps: [{run: echo}]}}"),
			RunsOn: runsOn, Class: class}}})
	if err != nil {
		e.t.Fatalf("enqueue: %v", err)
	}
	return id
}

func (e *env) runStatus(id int64) string {
	e.t.Helper()
	var s string
	if err := e.d.Super.QueryRow(ctx, `SELECT status FROM workflow_runs WHERE id = $1`, id).Scan(&s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

// TestRunnerProtocol: registration with a scope's token, authentication,
// taking jobs by scope, class and labels, the tasks version, logs, and a
// result finishing the run.
func TestRunnerProtocol(t *testing.T) {
	e := newEnv(t)
	widgets, acme := uuid.MustParse(fixture.RepoWidgets), uuid.MustParse(fixture.OrgAcme)

	// Only the scope's runners permission makes tokens.
	if _, err := e.token(fixture.Bob, nil, &widgets, "standard"); !store.IsCode(err, "42501") {
		t.Fatalf("bob (write) made a runner token: %v", err)
	}
	if _, err := e.token(fixture.Alice, nil, nil, "agent"); err == nil {
		t.Fatal("an enterprise agent token")
	}
	repoTok, err := e.token(fixture.Alice, nil, &widgets, "standard")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.c.Register(ctx, connect.NewRequest(&runnerv1.RegisterRequest{Name: "x", Token: "hgr_nope"})); code(err) != connect.CodePermissionDenied {
		t.Fatalf("a bad registration token: %v", err)
	}
	r := e.register(repoTok, "repo-runner", []string{"hagane-test:host", "linux"}, false)
	other := e.register(repoTok, "other-runner", []string{"other:host"}, false)

	// A wrong token is refused.
	bad := connect.NewRequest(&runnerv1.FetchTaskRequest{})
	bad.Header().Set("x-runner-uuid", r.Uuid)
	bad.Header().Set("x-runner-token", "nope")
	if _, err := e.c.FetchTask(ctx, bad); code(err) != connect.CodeUnauthenticated {
		t.Fatalf("a bad runner token: %v", err)
	}

	empty := r.fetch(t, 0)
	if empty.Task != nil {
		t.Fatalf("a task with nothing queued: %v", empty.Task)
	}
	run := e.enqueue([]string{"hagane-test"}, "standard", "trusted")
	agentRun := e.enqueue([]string{"hagane-test"}, "agent", "agent")
	if got := other.fetch(t, 0); got.Task != nil {
		t.Fatal("a runner without the label took the job")
	}
	got := r.fetch(t, empty.TasksVersion)
	if got.Task == nil {
		t.Fatal("no task for the matching runner")
	}
	task := got.Task
	c := task.Context.AsMap()
	if c["repository"] != "acme/widgets" || c["sha"] != "abc123" || c["ref_name"] != "main" || c["server_url"] != e.url ||
		c["run_number"] != "1" {
		t.Fatalf("context %v", c)
	}
	// The agent run's job waits for an agent runner, and the version says
	// there's nothing new for this one.
	if again := r.fetch(t, got.TasksVersion); again.Task != nil {
		t.Fatalf("a standard runner took the agent job: %v", again.Task)
	}
	if again := r.fetch(t, 0); again.Task != nil {
		t.Fatalf("a standard runner took the agent job: %v", again.Task)
	}

	// Logs: an ack per stored line, duplicates skipped, a gap stores
	// nothing, and nothing after no_more.
	ul := func(index int64, noMore bool, lines ...string) (int64, error) {
		rows := make([]*runnerv1.LogRow, len(lines))
		for i, l := range lines {
			rows[i] = &runnerv1.LogRow{Time: timestamppb.Now(), Content: l}
		}
		req := connect.NewRequest(&runnerv1.UpdateLogRequest{TaskId: task.Id, Index: index, Rows: rows, NoMore: noMore})
		r.call(req)
		out, err := r.c.UpdateLog(ctx, req)
		if err != nil {
			return 0, err
		}
		return out.Msg.AckIndex, nil
	}
	for _, s := range []struct {
		index  int64
		lines  []string
		noMore bool
		ack    int64
	}{{0, []string{"a", "b", "c"}, false, 3}, {1, []string{"b", "c", "d"}, false, 4}, {9, []string{"z"}, false, 4},
		{4, []string{"e\x00"}, true, 5}} {
		if ack, err := ul(s.index, s.noMore, s.lines...); err != nil || ack != s.ack {
			t.Fatalf("log at %d: %d %v, want %d", s.index, ack, err, s.ack)
		}
	}
	if _, err := ul(5, false, "late"); code(err) != connect.CodeAlreadyExists {
		t.Fatalf("a log after no_more: %v", err)
	}
	lines, err := e.svc.Log(ctx, task.Id, 0, 100)
	if err != nil || len(lines) != 5 || lines[3].Content != "d" || lines[4].Content != "e" {
		t.Fatalf("log %+v: %v", lines, err)
	}
	// Another runner can't write to this one's task.
	foreign := connect.NewRequest(&runnerv1.UpdateTaskRequest{State: &runnerv1.TaskState{Id: task.Id, Result: runnerv1.Result_RESULT_FAILURE}})
	other.call(foreign)
	if _, err := e.c.UpdateTask(ctx, foreign); code(err) != connect.CodeNotFound {
		t.Fatalf("another runner's update: %v", err)
	}

	done := connect.NewRequest(&runnerv1.UpdateTaskRequest{State: &runnerv1.TaskState{Id: task.Id, Result: runnerv1.Result_RESULT_SUCCESS,
		Steps: []*runnerv1.StepState{{Id: 0, Result: runnerv1.Result_RESULT_SUCCESS, LogLength: 5}}}, Outputs: map[string]string{"x": "1"}})
	r.call(done)
	res, err := e.c.UpdateTask(ctx, done)
	if err != nil || res.Msg.State.Result != runnerv1.Result_RESULT_SUCCESS || len(res.Msg.SentOutputs) != 1 {
		t.Fatalf("finish: %v %v", res, err)
	}
	if s := e.runStatus(run); s != "success" {
		t.Fatalf("the run is %s", s)
	}
	if s := e.runStatus(agentRun); s != "queued" {
		t.Fatalf("the agent run is %s", s)
	}

	// An org's agent runner takes the agent job, of a repo in the org; an
	// ephemeral runner takes one task only.
	orgTok, err := e.token(fixture.Alice, &acme, nil, "agent")
	if err != nil {
		t.Fatal(err)
	}
	ag := e.register(orgTok, "agent-runner", []string{"hagane-test"}, true)
	at := ag.fetch(t, 0)
	if at.Task == nil {
		t.Fatal("the agent runner got nothing")
	}
	e.enqueue([]string{"hagane-test"}, "agent", "agent")
	if again := ag.fetch(t, 0); again.Task != nil {
		t.Fatal("an ephemeral runner took a second task")
	}

	// Declare changes the labels the runner is matched on.
	dec := connect.NewRequest(&runnerv1.DeclareRequest{Version: "v2", Labels: []string{"hagane-test:host"}})
	other.call(dec)
	if _, err := e.c.Declare(ctx, dec); err != nil {
		t.Fatal(err)
	}
	e.enqueue([]string{"hagane-test"}, "standard", "trusted")
	if got := other.fetch(t, 0); got.Task == nil {
		t.Fatal("the declared labels didn't take")
	}
}
