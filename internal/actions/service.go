package actions

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/hyperspike/hagane/internal/maintenance"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/structpb"

	pingv1 "github.com/hyperspike/hagane/internal/actions/gen/ping/v1"
	"github.com/hyperspike/hagane/internal/actions/gen/ping/v1/pingv1connect"
	runnerv1 "github.com/hyperspike/hagane/internal/actions/gen/runner/v1"
	"github.com/hyperspike/hagane/internal/actions/gen/runner/v1/runnerv1connect"
	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/orgstorage"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Prefix is where the runner protocol is served: a runner's instance URL
// is Hagane's, and it calls <url>/api/actions/runner.v1.RunnerService/....
const Prefix = "/api/actions"

// Limits on what a runner sends.
const (
	maxTasksPerFetch = 8
	maxOutputKey     = 255
	maxOutputValue   = 1 << 20
	maxSummary       = 1 << 20
	maxLogRows       = 5000
	maxRequest       = 16 << 20
)

// Service serves the runner protocol.
type Service struct {
	store *store.Store
	// URL is Hagane's public URL, the runners' server_url.
	url string
	// actionsURL is where a step's uses: is fetched from when it names no
	// host: https://github.com, or a mirror (an air-gapped cell's own URL).
	actionsURL string
	now        func() time.Time
	seal       secrets.Sealer
	oidc       *issuer.Issuer
	// blobs keeps artifacts; without it there are none. quota is an
	// org's artifact bytes.
	blobs blobstore.Store
	quota int64
	// cacheQuota is a repo's cache bytes.
	cacheQuota int64
	// orgStorageQuota is the instance's default org storage limit, under
	// the enterprise's and the org's own (docs/design/org-quotas-and-health.md).
	orgStorageQuota int64
	// blobWindow is how long a blob is garbage before it's deleted.
	blobWindow time.Duration
	// masks are each running task's secret values, which its log lines
	// are masked of before they're stored (the runner masks them first).
	mu    sync.Mutex
	masks map[int64][]string

	maint *maintenance.Watcher
}

// Options configure a Service.
type Options struct {
	// URL is Hagane's public URL.
	URL string
	// DefaultActionsURL is where uses: without a host is fetched from;
	// https://github.com when empty (docs/design/shipping.md, §5).
	DefaultActionsURL string
	// Now is the clock; time.Now by default.
	Now func() time.Time
	// Secrets opens Actions secrets; without one, tasks get none.
	Secrets secrets.Sealer
	// OIDC is the Actions issuer (NewOIDCIssuer); without one, no job
	// gets OIDC tokens.
	OIDC *issuer.Issuer
	// Blobs keeps artifacts (ArtifactHandler); without one, jobs can't
	// upload any.
	Blobs blobstore.Store
	// ArtifactQuota is an org's artifact bytes; DefaultArtifactQuota by
	// default.
	ArtifactQuota int64
	// CacheQuota is a repo's cache bytes; DefaultCacheQuota by default.
	CacheQuota int64
	// OrgStorageQuota is the instance's default limit on what an org
	// stores, HAGANE_ORG_STORAGE_QUOTA; 0 is none. A full org's jobs may
	// upload no artifact and save no cache.
	OrgStorageQuota int64
	// BlobWindow is how long a deleted blob stays in the store, so that a
	// database restored to any point inside it finds the blobs it names
	// (docs/design/backup-restore.md §4). Zero deletes at once; the
	// Actions cache's are always deleted at once.
	BlobWindow time.Duration
	// Maintenance is the cell's maintenance mode; nil is always off. While
	// draining, runners get no new task and running ones report; while
	// read-only, every call is Unavailable, which runners retry.
	Maintenance *maintenance.Watcher
}

// NewService serves the runner protocol on st (as hagane_app, with no
// principal: its functions are workers').
func NewService(st *store.Store, o Options) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Secrets == nil {
		o.Secrets = secrets.None{}
	}
	if o.ArtifactQuota <= 0 {
		o.ArtifactQuota = DefaultArtifactQuota
	}
	if o.CacheQuota <= 0 {
		o.CacheQuota = DefaultCacheQuota
	}
	if o.DefaultActionsURL == "" {
		o.DefaultActionsURL = "https://github.com"
	}
	return &Service{store: st, url: strings.TrimSuffix(o.URL, "/"), actionsURL: strings.TrimSuffix(o.DefaultActionsURL, "/"), now: o.Now, seal: o.Secrets, oidc: o.OIDC,
		blobs: o.Blobs, quota: o.ArtifactQuota, cacheQuota: o.CacheQuota, orgStorageQuota: max(o.OrgStorageQuota, 0), blobWindow: o.BlobWindow, masks: map[int64][]string{},
		maint: o.Maintenance}
}

// Handler serves the runner and ping services under Prefix.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	limit := connect.WithReadMaxBytes(maxRequest)
	mux.Handle(runnerv1connect.NewRunnerServiceHandler(s, limit, connect.WithInterceptors(maintenanceInterceptor{s})))
	mux.Handle(pingv1connect.NewPingServiceHandler(ping{}, limit))
	mux.HandleFunc("GET /_apis/pipelines/workflows/{run}/idtoken", s.idToken)
	s.cacheRoutes(mux) // ACTIONS_CACHE_URL is CacheURL
	if s.oidc != nil {
		s.oidc.Register(mux) // its discovery and JWKS, under Prefix
	}
	return s.refuseReadOnly(http.StripPrefix(Prefix, mux))
}

// refuseReadOnly answers every request but a GET with 503 while the cell is
// read-only: the cache's and artifacts' uploads, and the runner calls
// (which the interceptor answers first, in the protocol's terms).
func (s *Service) refuseReadOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if st := s.maint.State(); st.Mode == maintenance.ReadOnly && r.Method != http.MethodGet && r.Method != http.MethodHead &&
			!strings.HasPrefix(r.URL.Path, Prefix+"/runner.v1.") {
			w.Header().Set("Retry-After", strconv.Itoa(int(st.RetryAfter(s.now()).Seconds())))
			http.Error(w, st.Message(), http.StatusServiceUnavailable)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// maintenanceInterceptor applies the maintenance mode to the runner
// protocol: draining hands out no new task (the runner asks again, and
// finishes what it runs); read-only refuses every call as Unavailable.
type maintenanceInterceptor struct{ s *Service }

func (m maintenanceInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		st := m.s.maint.State()
		switch {
		case st.Mode == maintenance.ReadOnly:
			return nil, connect.NewError(connect.CodeUnavailable, errors.New(st.Message()))
		case st.Mode == maintenance.Draining:
			switch req.Spec().Procedure {
			case runnerv1connect.RunnerServiceFetchTaskProcedure:
				v := req.Any().(*runnerv1.FetchTaskRequest).GetTasksVersion()
				return connect.NewResponse(&runnerv1.FetchTaskResponse{TasksVersion: v}), nil
			case runnerv1connect.RunnerServiceFetchSingleTaskProcedure:
				return connect.NewResponse(&runnerv1.FetchSingleTaskResponse{}), nil
			case runnerv1connect.RunnerServiceRegisterProcedure:
				return nil, connect.NewError(connect.CodeUnavailable, errors.New(st.Message()))
			}
		}
		return next(ctx, req)
	}
}

func (maintenanceInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (m maintenanceInterceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		if st := m.s.maint.State(); st.Mode == maintenance.ReadOnly {
			return connect.NewError(connect.CodeUnavailable, errors.New(st.Message()))
		}
		return next(ctx, conn)
	}
}

type ping struct{}

func (ping) Ping(_ context.Context, req *connect.Request[pingv1.PingRequest]) (*connect.Response[pingv1.PingResponse], error) {
	return connect.NewResponse(&pingv1.PingResponse{Data: "Hello, " + req.Msg.GetData() + "!"}), nil
}

var _ runnerv1connect.RunnerServiceHandler = (*Service)(nil)

func (s *Service) q() *db.Queries { return s.store.Queries() }

// labelNames are a runner's labels' names: forgejo-runner sends
// "ubuntu-latest:docker://node:20", and a job's runs-on names the part
// before the first colon.
func labelNames(ls []string) []string {
	out := make([]string, 0, len(ls))
	for _, l := range ls {
		name, _, _ := strings.Cut(l, ":")
		if name = strings.TrimSpace(name); name != "" && len(name) <= 255 {
			out = append(out, name)
		}
	}
	return out
}

func internal(ctx context.Context, what string, err error) error {
	slog.ErrorContext(ctx, "actions: "+what, "err", err)
	return connect.NewError(connect.CodeInternal, errors.New("internal error"))
}

func (s *Service) Register(ctx context.Context, req *connect.Request[runnerv1.RegisterRequest]) (*connect.Response[runnerv1.RegisterResponse], error) {
	m := req.Msg
	name := strings.TrimSpace(m.GetName())
	if name == "" || len(name) > 255 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("a runner needs a name of up to 255 characters"))
	}
	labels := labelNames(append(m.GetLabels(), append(m.GetAgentLabels(), m.GetCustomLabels()...)...))
	if len(labels) > 64 || len(m.GetCapabilities()) > 64 || len(m.GetVersion()) > 64 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("too many labels or capabilities"))
	}
	tok, hash := newToken("")
	r, err := s.q().RunnerRegister(ctx, db.RunnerRegisterParams{Reg: Hash(m.GetToken()), Name: name, Labels: labels,
		Version: m.GetVersion(), Capabilities: orEmpty(m.GetCapabilities()), Ephemeral: m.GetEphemeral(), TokenHash: hash, Now: s.now()})
	switch {
	case store.IsCode(err, "P0002"):
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("the registration token isn't valid, or has expired"))
	case err != nil:
		return nil, internal(ctx, "register", err)
	}
	slog.InfoContext(ctx, "actions: runner registered", "runner", r.ID, "name", name)
	return connect.NewResponse(&runnerv1.RegisterResponse{Runner: &runnerv1.Runner{Id: r.ID, Uuid: r.Uuid.String(), Token: tok,
		Name: name, Version: m.GetVersion(), Labels: m.GetLabels(), Ephemeral: m.GetEphemeral()}}), nil
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// runner is an authenticated runner.
type runner = db.RunnerByUUIDRow

// auth authenticates a runner by its x-runner-uuid and x-runner-token.
func (s *Service) auth(ctx context.Context, h http.Header) (runner, error) {
	deny := connect.NewError(connect.CodeUnauthenticated, errors.New("unknown runner"))
	u, err := uuid.Parse(h.Get("x-runner-uuid"))
	if err != nil {
		return runner{}, deny
	}
	r, err := s.q().RunnerByUUID(ctx, db.RunnerByUUIDParams{Uuid: u, Now: s.now()})
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && r.Late:
		// Late: a just-in-time runner that didn't connect by its start_by.
		return runner{}, deny
	case err != nil:
		return runner{}, internal(ctx, "authenticating a runner", err)
	}
	if !hashEqual(h.Get("x-runner-token"), r.TokenHash) {
		return runner{}, deny
	}
	if err := s.q().RunnerSeen(ctx, db.RunnerSeenParams{Runner: r.ID, Now: s.now()}); err != nil {
		return runner{}, internal(ctx, "a runner seen", err)
	}
	return r, nil
}

func (s *Service) Declare(ctx context.Context, req *connect.Request[runnerv1.DeclareRequest]) (*connect.Response[runnerv1.DeclareResponse], error) {
	r, err := s.auth(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	labels := labelNames(req.Msg.GetLabels())
	if len(labels) > 64 || len(req.Msg.GetCapabilities()) > 64 || len(req.Msg.GetVersion()) > 64 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("too many labels or capabilities"))
	}
	if err := s.q().RunnerDeclare(ctx, db.RunnerDeclareParams{Runner: r.ID, Version: req.Msg.GetVersion(), Labels: labels,
		Capabilities: orEmpty(req.Msg.GetCapabilities())}); err != nil {
		return nil, internal(ctx, "declare", err)
	}
	return connect.NewResponse(&runnerv1.DeclareResponse{Runner: &runnerv1.Runner{Id: r.ID, Uuid: req.Header().Get("x-runner-uuid"),
		Name: r.Name, Version: req.Msg.GetVersion(), Labels: req.Msg.GetLabels(), Ephemeral: r.Ephemeral}}), nil
}

// fetch gives the runner up to n tasks, when the tasks version moved since
// the one it last saw. The version is read before taking, so a job queued
// meanwhile moves it again and the runner asks once more.
func (s *Service) fetch(ctx context.Context, r runner, seen int64, n int) ([]*runnerv1.Task, int64, error) {
	v, err := s.q().ActionsVersion(ctx, r.EnterpriseID)
	if err != nil {
		return nil, 0, internal(ctx, "tasks version", err)
	}
	if seen == v {
		return nil, v, nil
	}
	var tasks []*runnerv1.Task
	for range n {
		took, err := s.q().RunnerTake(ctx, db.RunnerTakeParams{Runner: r.ID, Now: s.now()})
		if err != nil {
			return nil, 0, internal(ctx, "taking a job", err)
		}
		if len(took) == 0 {
			break
		}
		t, err := s.task(ctx, r, took[0].TaskID)
		if err != nil {
			return nil, 0, err
		}
		tasks = append(tasks, t)
		if r.Ephemeral {
			break
		}
	}
	return tasks, v, nil
}

func (s *Service) FetchTask(ctx context.Context, req *connect.Request[runnerv1.FetchTaskRequest]) (*connect.Response[runnerv1.FetchTaskResponse], error) {
	r, err := s.auth(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	n := int(min(max(req.Msg.GetTaskCapacity(), 1), maxTasksPerFetch))
	tasks, v, err := s.fetch(ctx, r, req.Msg.GetTasksVersion(), n)
	if err != nil {
		return nil, err
	}
	out := &runnerv1.FetchTaskResponse{TasksVersion: v}
	if len(tasks) > 0 {
		out.Task, out.AdditionalTasks = tasks[0], tasks[1:]
	}
	return connect.NewResponse(out), nil
}

// FetchSingleTask gives at most one task. Asking for one attempt by its
// handle comes with reruns; until then a handle gets nothing.
func (s *Service) FetchSingleTask(ctx context.Context, req *connect.Request[runnerv1.FetchSingleTaskRequest]) (*connect.Response[runnerv1.FetchSingleTaskResponse], error) {
	r, err := s.auth(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	if req.Msg.GetHandle() != "" {
		v, err := s.q().ActionsVersion(ctx, r.EnterpriseID)
		if err != nil {
			return nil, internal(ctx, "tasks version", err)
		}
		return connect.NewResponse(&runnerv1.FetchSingleTaskResponse{TasksVersion: v}), nil
	}
	tasks, v, err := s.fetch(ctx, r, req.Msg.GetTasksVersion(), 1)
	if err != nil {
		return nil, err
	}
	out := &runnerv1.FetchSingleTaskResponse{TasksVersion: v}
	if len(tasks) > 0 {
		out.Task = tasks[0]
	}
	return connect.NewResponse(out), nil
}

// task is a taken task as the runner is given it.
func (s *Service) task(ctx context.Context, r runner, id int64) (*runnerv1.Task, error) {
	t, err := s.q().RunnerTask(ctx, db.RunnerTaskParams{Runner: r.ID, Task: id})
	if err != nil {
		return nil, internal(ctx, "reading a task", err)
	}
	// The job's token, good while the task runs (JobPermissions).
	token, hash := newToken(JobTokenPrefix)
	if _, err := s.q().ActionsJobToken(ctx, db.ActionsJobTokenParams{Runner: r.ID, Task: id, Secret: hash, Now: s.now()}); err != nil {
		return nil, internal(ctx, "a job token", err)
	}
	// The runtime token, for artifacts and the runners' caches.
	job, err := s.q().RunnerTaskJob(ctx, db.RunnerTaskJobParams{Runner: r.ID, Task: id})
	if err != nil {
		return nil, internal(ctx, "a task's job", err)
	}
	runtime, rhash := runtimeToken(id, t.RunID, job, t.OrgLogin+"/"+t.RepoName, s.now())
	if err := s.q().ActionsRuntimeSet(ctx, db.ActionsRuntimeSetParams{Runner: r.ID, Task: id, Hash: rhash}); err != nil {
		return nil, internal(ctx, "a runtime token", err)
	}
	refName, refType := strings.TrimPrefix(t.Ref, "refs/heads/"), "branch"
	if strings.HasPrefix(t.Ref, "refs/tags/") {
		refName, refType = strings.TrimPrefix(t.Ref, "refs/tags/"), "tag"
	} else if n, ok := strings.CutPrefix(t.Ref, "refs/pull/"); ok {
		refName, refType = n, "" // N/head, as GitHub's N/merge
	}
	workflow := t.RunName
	if workflow == "" {
		workflow = t.Workflow
	}
	event := map[string]any{}
	if p, err := s.q().TaskEvent(ctx, db.TaskEventParams{Runner: r.ID, Task: id}); err != nil {
		return nil, internal(ctx, "a task's event", err)
	} else if err := json.Unmarshal(p, &event); err != nil {
		return nil, internal(ctx, "a task's event", err)
	}
	// A pull request's branches, as GitHub has them for pull_request and
	// pull_request_target: the event's (the trigger's pullPayload).
	var headRef, baseRef string
	if t.Event == "pull_request" || t.Event == "pull_request_target" {
		if pr, ok := event["pull_request"].(map[string]any); ok {
			head, _ := pr["head"].(map[string]any)
			base, _ := pr["base"].(map[string]any)
			headRef, _ = head["ref"].(string)
			baseRef, _ = base["ref"].(string)
		}
	}
	gh := map[string]any{
		"event":                       event,
		"event_name":                  t.Event,
		"repository":                  t.OrgLogin + "/" + t.RepoName,
		"repository_owner":            t.OrgLogin,
		"repositoryUrl":               s.url + "/" + t.OrgLogin + "/" + t.RepoName + ".git",
		"sha":                         t.Sha,
		"ref":                         t.Ref,
		"ref_name":                    refName,
		"ref_type":                    refType,
		"head_ref":                    headRef,
		"base_ref":                    baseRef,
		"run_id":                      strconv.FormatInt(t.RunID, 10),
		"run_number":                  strconv.FormatInt(t.RunNumber, 10),
		"run_attempt":                 strconv.Itoa(int(t.Attempt)),
		"job":                         t.JobKey,
		"workflow":                    workflow,
		"actor":                       t.ActorLogin,
		"triggering_actor":            t.ActorLogin,
		"server_url":                  s.url,
		"api_url":                     s.url + "/api/v1",
		"token":                       token,
		"retention_days":              "90",
		"gitea_default_actions_url":   s.actionsURL,
		"forgejo_default_actions_url": s.actionsURL,
		"gitea_runtime_token":         runtime,
		"forgejo_runtime_token":       runtime,
		"secret_source":               "None",
	}
	if err := s.taskIDToken(ctx, r, id, t.RunID, token, gh); err != nil {
		return nil, internal(ctx, "a task's OIDC", err)
	}
	c, err := structpb.NewStruct(gh)
	if err != nil {
		return nil, internal(ctx, "a task's context", err)
	}
	ns, err := s.q().TaskNeeds(ctx, db.TaskNeedsParams{Runner: r.ID, Task: id})
	if err != nil {
		return nil, internal(ctx, "a task's needs", err)
	}
	needs := map[string]*runnerv1.TaskNeed{}
	for k, n := range needResults(ns) {
		needs[k] = &runnerv1.TaskNeed{Outputs: n.Outputs, Result: resultOf(n.Result)}
	}
	given, vars, names, err := s.inputs(ctx, r, id, true)
	if err != nil {
		return nil, err
	}
	for alias, source := range names {
		if isJobToken(source) {
			given[alias] = token
		}
	}
	given["GITHUB_TOKEN"], given["GITEA_TOKEN"], given["FORGEJO_TOKEN"] = token, token, token
	// An agent task's run: its first job started holds the task's token
	// (00155), to report usage, end the task and push its branch with.
	if t.Event == "agent_task" {
		secret, hash := newToken(AgentTaskPrefix)
		cid, err := s.q().AgentTaskJobToken(ctx, db.AgentTaskJobTokenParams{Run: t.RunID, SecretHash: hash,
			ExpiresAt: s.now().Add(AgentTaskTokenLife), At: s.now()})
		if err != nil {
			return nil, internal(ctx, "an agent task's token", err)
		}
		if cid != uuid.Nil {
			given["HAGANE_AGENT_TOKEN"] = secret
		}
	}
	payload := t.Payload
	if t.Event == "agent_task" {
		// Every job of a task's run is told the models it may use
		// (00450), in its workflow's env: HAGANE_ALLOWED_MODELS.
		if payload, err = s.agentTaskEnv(ctx, t.RunID, payload); err != nil {
			return nil, internal(ctx, "an agent task's models", err)
		}
	}
	return &runnerv1.Task{Id: t.TaskID, WorkflowPayload: payload, Context: c, Secrets: given,
		Needs: needs, Vars: vars}, nil
}

var results = map[runnerv1.Result]string{
	runnerv1.Result_RESULT_UNSPECIFIED: "",
	runnerv1.Result_RESULT_SUCCESS:     "success",
	runnerv1.Result_RESULT_FAILURE:     "failure",
	runnerv1.Result_RESULT_CANCELLED:   "cancelled",
	runnerv1.Result_RESULT_SKIPPED:     "skipped",
}

func resultOf(status string) runnerv1.Result {
	for r, s := range results {
		if s == status {
			return r
		}
	}
	return runnerv1.Result_RESULT_UNSPECIFIED
}

type stepJSON struct {
	ID        int64      `json:"id"`
	Result    string     `json:"result,omitempty"`
	StartedAt *time.Time `json:"started_at,omitempty"`
	StoppedAt *time.Time `json:"stopped_at,omitempty"`
	LogIndex  int64      `json:"log_index"`
	LogLength int64      `json:"log_length"`
}

func (s *Service) UpdateTask(ctx context.Context, req *connect.Request[runnerv1.UpdateTaskRequest]) (*connect.Response[runnerv1.UpdateTaskResponse], error) {
	r, err := s.auth(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	st := req.Msg.GetState()
	if st == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("state is required"))
	}
	result, ok := results[st.GetResult()]
	if !ok {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("an unknown result"))
	}
	steps := make([]stepJSON, 0, len(st.GetSteps()))
	for _, p := range st.GetSteps() {
		j := stepJSON{ID: p.GetId(), Result: results[p.GetResult()], LogIndex: p.GetLogIndex(), LogLength: p.GetLogLength()}
		if p.GetStartedAt() != nil {
			j.StartedAt = new(p.GetStartedAt().AsTime())
		}
		if p.GetStoppedAt() != nil {
			j.StoppedAt = new(p.GetStoppedAt().AsTime())
		}
		steps = append(steps, j)
	}
	masks, err := s.masksOf(ctx, r, st.GetId())
	if err != nil {
		return nil, err
	}
	outputs := map[string]string{}
	sent := []string{}
	for k, v := range req.Msg.GetOutputs() {
		// An output holding a secret isn't passed on, as on GitHub.
		if len(k) <= maxOutputKey && len(v) <= maxOutputValue && mask(v, masks) == v {
			outputs[k] = v
		}
		sent = append(sent, k) // dropped ones too: sending them again won't help
	}
	sj, _ := json.Marshal(steps)
	oj, _ := json.Marshal(outputs)
	status, err := s.q().RunnerUpdateTask(ctx, db.RunnerUpdateTaskParams{Runner: r.ID, Task: st.GetId(), Result: result,
		Steps: sj, Outputs: oj, Now: s.now()})
	switch {
	case store.IsCode(err, "P0002"):
		return nil, connect.NewError(connect.CodeNotFound, errors.New("no such task"))
	case err != nil:
		return nil, internal(ctx, "updating a task", err)
	}
	s.notifyLog(ctx, st.GetId())
	return connect.NewResponse(&runnerv1.UpdateTaskResponse{State: &runnerv1.TaskState{Id: st.GetId(), Result: resultOf(status)},
		SentOutputs: sent}), nil
}

func (s *Service) UpdateLog(ctx context.Context, req *connect.Request[runnerv1.UpdateLogRequest]) (*connect.Response[runnerv1.UpdateLogResponse], error) {
	r, err := s.auth(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	m := req.Msg
	if m.GetIndex() < 0 || len(m.GetRows()) > maxLogRows {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("a bad log index, or too many rows"))
	}
	masks, err := s.masksOf(ctx, r, m.GetTaskId())
	if err != nil {
		return nil, err
	}
	ats := make([]time.Time, len(m.GetRows()))
	lines := make([]string, len(m.GetRows()))
	for i, row := range m.GetRows() {
		ats[i], lines[i] = s.now(), mask(strings.ToValidUTF8(strings.ReplaceAll(row.GetContent(), "\x00", ""), "\uFFFD"), masks)
		if row.GetTime() != nil {
			ats[i] = row.GetTime().AsTime()
		}
	}
	ack, err := s.q().RunnerLog(ctx, db.RunnerLogParams{Runner: r.ID, Task: m.GetTaskId(), Idx: m.GetIndex(), Ats: ats, Lines: lines,
		NoMore: m.GetNoMore()})
	switch {
	case store.IsCode(err, "P0002"):
		return nil, connect.NewError(connect.CodeNotFound, errors.New("no such task"))
	case err != nil:
		return nil, internal(ctx, "a task's log", err)
	case ack < 0:
		return nil, connect.NewError(connect.CodeAlreadyExists, errors.New("the log is complete"))
	}
	if as := annotationsIn(m.GetIndex(), lines); len(as) > 0 {
		if err := s.annotate(ctx, r.ID, m.GetTaskId(), as); err != nil {
			return nil, internal(ctx, "a task's annotations", err)
		}
	}
	if m.GetNoMore() {
		s.dropMasks(m.GetTaskId())
	}
	s.notifyLog(ctx, m.GetTaskId())
	return connect.NewResponse(&runnerv1.UpdateLogResponse{AckIndex: ack}), nil
}

// annotate adds the workflow commands in a task's log to its job's check
// run; a line already added (a batch sent again) is skipped.
func (s *Service) annotate(ctx context.Context, runner, task int64, as []annotation) error {
	p := db.RunnerAnnotateParams{Runner: runner, Task: task}
	for _, a := range as {
		p.Lines = append(p.Lines, a.line)
		p.Levels = append(p.Levels, a.level)
		p.Paths = append(p.Paths, a.path)
		p.StartLines = append(p.StartLines, int32(a.start))  // #nosec G115 -- annotate.go's num keeps these from 0 to MaxInt32
		p.EndLines = append(p.EndLines, int32(a.end))        // #nosec G115 -- annotate.go's num keeps these from 0 to MaxInt32
		p.StartCols = append(p.StartCols, int32(a.startCol)) // #nosec G115 -- annotate.go's num keeps these from 0 to MaxInt32
		p.EndCols = append(p.EndCols, int32(a.endCol))       // #nosec G115 -- annotate.go's num keeps these from 0 to MaxInt32
		p.Titles = append(p.Titles, a.title)
		p.Messages = append(p.Messages, a.message)
	}
	_, err := s.q().RunnerAnnotate(ctx, p)
	return err
}

// notifyLog tells whoever follows task's log (streamJobLogs) to read it
// again: it has lines, or its task changed. Missing one only delays them.
func (s *Service) notifyLog(ctx context.Context, task int64) {
	if err := s.q().NotifyJobLog(ctx, task); err != nil {
		slog.WarnContext(ctx, "actions: notifying a log's followers", "task", task, "err", err)
	}
}

func (s *Service) UpdateStepSummary(ctx context.Context, req *connect.Request[runnerv1.UpdateStepSummaryRequest]) (*connect.Response[runnerv1.UpdateStepSummaryResponse], error) {
	r, err := s.auth(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	masks, err := s.masksOf(ctx, r, req.Msg.GetTaskId())
	if err != nil {
		return nil, err
	}
	for _, sm := range req.Msg.GetSummaries() {
		if len(sm.GetContent()) > maxSummary || sm.GetStepNumber() < 0 || sm.GetStepNumber() > 1<<20 {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("a step summary is over 1 MiB"))
		}
		err := s.q().RunnerSummary(ctx, db.RunnerSummaryParams{Runner: r.ID, Task: req.Msg.GetTaskId(), Step: int32(sm.GetStepNumber()), // #nosec G115 -- the step number is checked from 0 to 1<<20 above
			Content: summaryText(sm.GetContent(), masks)})
		switch {
		case store.IsCode(err, "P0002"):
			return nil, connect.NewError(connect.CodeNotFound, errors.New("no such task"))
		case err != nil:
			return nil, internal(ctx, "a step summary", err)
		}
	}
	return connect.NewResponse(&runnerv1.UpdateStepSummaryResponse{}), nil
}

// summaryText is a step summary as it's stored: valid, masked, and still
// within the limit when masking made it longer.
func summaryText(c string, masks []string) string {
	c = mask(strings.ToValidUTF8(strings.ReplaceAll(c, "\x00", ""), "\uFFFD"), masks)
	if len(c) > maxSummary {
		c = strings.ToValidUTF8(c[:maxSummary], "")
	}
	return c
}

// orgFull is the refusal of size more bytes (0: unknown) in org, whose
// storage is full; "" when they fit.
func (s *Service) orgFull(ctx context.Context, org uuid.UUID, size int64) (string, error) {
	st, err := s.q().OrgStorageState(ctx, db.OrgStorageStateParams{Org: org, InstanceQuota: s.orgStorageQuota})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if orgstorage.Refuses(st.Used, st.Quota, size) {
		return orgstorage.Message(st.Used, st.Quota), nil
	}
	return "", nil
}
