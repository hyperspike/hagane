package actions

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	resultsv1 "github.com/hyperspike/hagane/internal/actions/gen/results/v1"
	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Artifacts v4 (docs/design/s4-actions.md §8): the results service's
// ArtifactService, which actions/upload-artifact@v4 and download-artifact@v4
// speak over Twirp. The runners set ACTIONS_RESULTS_URL to Hagane's URL,
// so it's served at ArtifactPath, outside Prefix.
//
// A job's calls carry its runtime token. Blocks are uploaded, and
// artifacts downloaded, at signed URLs (the client uses Azure's blob SDK
// on them), HMAC-SHA256 over length-prefixed fields keyed by the hash of
// the task's runtime token: so they stop working when the task ends, as
// the token does.
const ArtifactPath = "/twirp/github.actions.results.api.v1.ArtifactService/"

const (
	// ArtifactURLTTL is how long a signed URL lasts (while its task runs).
	ArtifactURLTTL = 60 * time.Minute
	// ArtifactRetention is how long an artifact is kept, the most a job
	// may ask for (retention-days); ArtifactMinRetention the least.
	ArtifactRetention    = 90 * 24 * time.Hour
	ArtifactMinRetention = 24 * time.Hour
	// DefaultArtifactQuota is an org's artifact bytes, by default.
	DefaultArtifactQuota = 10 << 30
	// maxBlock is the most one uploaded block takes; the client's are 8
	// MiB.
	maxBlock = 64 << 20
	// maxTwirp is the most a Twirp request body or a block list takes.
	maxTwirp = 4 << 20
)

// artifactName is the names the database takes (upload-artifact's own
// rule: no \ / " : < > | * ? or line breaks, no leading or trailing space).
var artifactName = regexp.MustCompile(`^[^\\/":<>|*?\r\n]{1,255}$`)

var mediaType = regexp.MustCompile(`^[a-z0-9.+-]+/[a-z0-9.+-]+$`)

// runtimeToken is a task's ACTIONS_RUNTIME_TOKEN, and its hash, the only
// thing stored. The artifact client reads its run and job from the JWT's
// scp claim (it never checks the signature), and the runners' caches take
// it as a bearer credential; Hagane looks it up by hash. So it's signed
// with a key made for it and thrown away: its signature is 32 random
// bytes, the token's secret.
//
// BuildKit's type=gha cache (go-actions-cache) refuses a token without
// ac, nbf and exp, and one past its exp. Hagane ends the token with its
// task, so exp is only that bound: the longest a task runs, and an hour.
func runtimeToken(task, run, job int64, repo string, now time.Time) (string, []byte) {
	ac, _ := json.Marshal([]map[string]any{{"Scope": repo, "Permission": 2}})
	claims, _ := json.Marshal(map[string]any{
		"scp":    fmt.Sprintf("Actions.Results:%d:%d", run, job),
		"TaskID": task, "RunID": run, "JobID": job,
		"ac":  string(ac),
		"iat": now.Unix(), "nbf": now.Unix(), "exp": now.Add(MaxTimeout*time.Minute + time.Hour).Unix(),
	})
	enc := base64.RawURLEncoding
	signed := enc.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`)) + "." + enc.EncodeToString(claims)
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	m := hmac.New(sha256.New, key)
	m.Write([]byte(signed))
	t := signed + "." + enc.EncodeToString(m.Sum(nil))
	return t, Hash(t)
}

// runtimeTask is the running task a runtime token or signed URL names.
type runtimeTask = db.ActionsRuntimeRow

func (s *Service) runtimeBy(ctx context.Context, hash []byte, task int64) (runtimeTask, bool, error) {
	rows, err := s.q().ActionsRuntime(ctx, db.ActionsRuntimeParams{Hash: hash, Task: task})
	if err != nil || len(rows) != 1 {
		return runtimeTask{}, false, err
	}
	return rows[0], true, nil
}

// twirpError is Twirp's error body.
func twirpError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "msg": msg})
}

// ArtifactHandler serves the ArtifactService at ArtifactPath.
func (s *Service) ArtifactHandler() http.Handler {
	mux := http.NewServeMux()
	for _, m := range []string{"CreateArtifact", "FinalizeArtifact", "ListArtifacts", "GetSignedArtifactURL", "DeleteArtifact"} {
		mux.HandleFunc("POST "+ArtifactPath+m, s.twirp(m))
	}
	mux.HandleFunc("PUT "+ArtifactPath+"UploadArtifact", s.uploadArtifact)
	mux.HandleFunc("GET "+ArtifactPath+"DownloadArtifact", s.downloadArtifact)
	return s.refuseReadOnly(mux)
}

// twirp serves method m: a protojson request, with the runtime token.
func (s *Service) twirp(m string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if s.blobs == nil {
			twirpError(w, http.StatusServiceUnavailable, "unavailable", "artifacts aren't set up on this forge")
			return
		}
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || tok == "" {
			twirpError(w, http.StatusUnauthorized, "unauthenticated", "no runtime token")
			return
		}
		t, ok, err := s.runtimeBy(ctx, Hash(tok), 0)
		if err != nil {
			s.twirpInternal(w, r, "a runtime token", err)
			return
		}
		if !ok {
			twirpError(w, http.StatusUnauthorized, "unauthenticated", "not a running task's runtime token")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxTwirp))
		if err != nil {
			twirpError(w, http.StatusBadRequest, "malformed", "the request's body")
			return
		}
		var resp proto.Message
		var status int
		var code, msg string
		switch m {
		case "CreateArtifact":
			resp, status, code, msg = s.createArtifact(ctx, t, body)
		case "FinalizeArtifact":
			resp, status, code, msg = s.finalizeArtifact(ctx, t, body)
		case "ListArtifacts":
			resp, status, code, msg = s.listArtifacts(ctx, t, body)
		case "GetSignedArtifactURL":
			resp, status, code, msg = s.signedArtifactURL(ctx, t, body)
		case "DeleteArtifact":
			resp, status, code, msg = s.deleteArtifact(ctx, t, body)
		}
		if resp == nil {
			if status == http.StatusInternalServerError {
				slog.ErrorContext(ctx, "actions: artifacts", "method", m, "task", t.TaskID, "err", msg)
				msg = "internal error"
			}
			twirpError(w, status, code, msg)
			return
		}
		out, err := protojson.Marshal(resp)
		if err != nil {
			s.twirpInternal(w, r, "a response", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(out) // #nosec G705 -- protojson output, served as application/json
	}
}

func (s *Service) twirpInternal(w http.ResponseWriter, r *http.Request, what string, err error) {
	slog.ErrorContext(r.Context(), "actions: "+what, "err", err)
	twirpError(w, http.StatusInternalServerError, "internal", "internal error")
}

const (
	badRequest = http.StatusBadRequest
	notFound   = http.StatusNotFound
	internalSt = http.StatusInternalServerError
)

// backend checks a request's run and job ids are the token's: a job
// speaks for itself only.
func backend(t runtimeTask, run, job string) bool {
	return run == strconv.FormatInt(t.RunID, 10) && job == strconv.FormatInt(t.JobID, 10)
}

func (s *Service) createArtifact(ctx context.Context, t runtimeTask, body []byte) (proto.Message, int, string, string) {
	var req resultsv1.CreateArtifactRequest
	if err := protojson.Unmarshal(body, &req); err != nil {
		return nil, badRequest, "malformed", "the request isn't a CreateArtifactRequest"
	}
	if !backend(t, req.WorkflowRunBackendId, req.WorkflowJobRunBackendId) {
		return nil, http.StatusForbidden, "permission_denied", "not this job's run"
	}
	if !artifactName.MatchString(req.Name) || strings.TrimSpace(req.Name) != req.Name {
		return nil, badRequest, "invalid_argument", "the artifact's name may not have \\ / \" : < > | * ? or line breaks, nor start or end with a space"
	}
	ctype := "application/zip"
	if mt, _, err := mime.ParseMediaType(req.GetMimeType().GetValue()); err == nil && mediaType.MatchString(strings.ToLower(mt)) &&
		len(mt) <= 127 {
		ctype = strings.ToLower(mt)
	}
	if full, err := s.orgFull(ctx, t.OrgID, 0); err != nil {
		return nil, internalSt, "internal", err.Error()
	} else if full != "" {
		return nil, http.StatusForbidden, "resource_exhausted", full
	}
	now := s.now()
	expires := now.Add(ArtifactRetention)
	if req.ExpiresAt != nil {
		if e := req.ExpiresAt.AsTime(); e.Before(expires) {
			expires = e
		}
		if lo := now.Add(ArtifactMinRetention); expires.Before(lo) {
			expires = lo
		}
	}
	res, err := s.q().ArtifactCreate(ctx, db.ArtifactCreateParams{Task: t.TaskID, Name: req.Name, ContentType: ctype,
		Expires: expires, Now: now})
	if err != nil {
		return nil, internalSt, "internal", err.Error()
	}
	switch res.Problem {
	case "no_task":
		return nil, http.StatusUnauthorized, "unauthenticated", "the task has ended"
	case "exists":
		return nil, http.StatusConflict, "already_exists", "this run attempt already has an artifact named " + req.Name
	}
	return &resultsv1.CreateArtifactResponse{Ok: true, SignedUploadUrl: s.signedURL("UploadArtifact", t, res.ID, now)}, 0, "", ""
}

func (s *Service) finalizeArtifact(ctx context.Context, t runtimeTask, body []byte) (proto.Message, int, string, string) {
	var req resultsv1.FinalizeArtifactRequest
	if err := protojson.Unmarshal(body, &req); err != nil {
		return nil, badRequest, "malformed", "the request isn't a FinalizeArtifactRequest"
	}
	if !backend(t, req.WorkflowRunBackendId, req.WorkflowJobRunBackendId) {
		return nil, http.StatusForbidden, "permission_denied", "not this job's run"
	}
	id, err := s.q().ArtifactPending(ctx, db.ArtifactPendingParams{Task: t.TaskID, Name: req.Name})
	if err != nil {
		return nil, internalSt, "internal", err.Error()
	}
	if id == 0 {
		return nil, notFound, "not_found", "no artifact " + req.Name + " being uploaded by this job"
	}
	res, err := s.q().ArtifactFinalize(ctx, db.ArtifactFinalizeParams{Task: t.TaskID, Artifact: id, Size: req.Size,
		Hash: req.GetHash().GetValue(), Now: s.now()})
	if err != nil {
		return nil, internalSt, "internal", err.Error()
	}
	switch res.Problem {
	case "no_artifact":
		return nil, notFound, "not_found", "no artifact " + req.Name + " being uploaded by this job"
	case "empty":
		return nil, http.StatusPreconditionFailed, "failed_precondition", "nothing was uploaded"
	case "size":
		return nil, badRequest, "invalid_argument", "the size isn't what was uploaded"
	}
	return &resultsv1.FinalizeArtifactResponse{Ok: true, ArtifactId: id}, 0, "", ""
}

func (s *Service) listArtifacts(ctx context.Context, t runtimeTask, body []byte) (proto.Message, int, string, string) {
	var req resultsv1.ListArtifactsRequest
	if err := protojson.Unmarshal(body, &req); err != nil {
		return nil, badRequest, "malformed", "the request isn't a ListArtifactsRequest"
	}
	if !backend(t, req.WorkflowRunBackendId, req.WorkflowJobRunBackendId) {
		return nil, http.StatusForbidden, "permission_denied", "not this job's run"
	}
	rows, err := s.q().ArtifactList(ctx, db.ArtifactListParams{Task: t.TaskID, Name: req.GetNameFilter().GetValue(),
		ID: req.GetIdFilter().GetValue(), Now: s.now()})
	if err != nil {
		return nil, internalSt, "internal", err.Error()
	}
	out := &resultsv1.ListArtifactsResponse{Artifacts: []*resultsv1.ListArtifactsResponse_MonolithArtifact{}}
	for _, a := range rows {
		out.Artifacts = append(out.Artifacts, &resultsv1.ListArtifactsResponse_MonolithArtifact{
			WorkflowRunBackendId:    strconv.FormatInt(a.RunID, 10),
			WorkflowJobRunBackendId: strconv.FormatInt(a.JobID, 10),
			DatabaseId:              a.ID, Name: a.Name, Size: a.Size, CreatedAt: timestamppb.New(a.CreatedAt)})
	}
	return out, 0, "", ""
}

func (s *Service) signedArtifactURL(ctx context.Context, t runtimeTask, body []byte) (proto.Message, int, string, string) {
	var req resultsv1.GetSignedArtifactURLRequest
	if err := protojson.Unmarshal(body, &req); err != nil {
		return nil, badRequest, "malformed", "the request isn't a GetSignedArtifactURLRequest"
	}
	if !backend(t, req.WorkflowRunBackendId, req.WorkflowJobRunBackendId) {
		return nil, http.StatusForbidden, "permission_denied", "not this job's run"
	}
	rows, err := s.q().ArtifactList(ctx, db.ArtifactListParams{Task: t.TaskID, Name: req.Name, Now: s.now()})
	if err != nil {
		return nil, internalSt, "internal", err.Error()
	}
	if len(rows) != 1 || req.Name == "" {
		return nil, notFound, "not_found", "no artifact " + req.Name + " in this run"
	}
	return &resultsv1.GetSignedArtifactURLResponse{SignedUrl: s.signedURL("DownloadArtifact", t, rows[0].ID, s.now())}, 0, "", ""
}

func (s *Service) deleteArtifact(ctx context.Context, t runtimeTask, body []byte) (proto.Message, int, string, string) {
	var req resultsv1.DeleteArtifactRequest
	if err := protojson.Unmarshal(body, &req); err != nil {
		return nil, badRequest, "malformed", "the request isn't a DeleteArtifactRequest"
	}
	if !backend(t, req.WorkflowRunBackendId, req.WorkflowJobRunBackendId) {
		return nil, http.StatusForbidden, "permission_denied", "not this job's run"
	}
	rows, err := s.q().ArtifactDelete(ctx, db.ArtifactDeleteParams{Task: t.TaskID, Name: req.Name})
	if err != nil {
		return nil, internalSt, "internal", err.Error()
	}
	if len(rows) != 1 {
		return nil, notFound, "not_found", "no artifact " + req.Name + " in this run"
	}
	return &resultsv1.DeleteArtifactResponse{Ok: true, ArtifactId: rows[0].ID}, 0, "", ""
}

// signature is the HMAC of a signed URL's fields, keyed by its task's
// runtime-token hash.
func signature(key []byte, endpoint string, task, artifact, expires int64) []byte {
	m := hmac.New(sha256.New, key)
	for _, f := range []string{endpoint, strconv.FormatInt(task, 10), strconv.FormatInt(artifact, 10), strconv.FormatInt(expires, 10)} {
		_ = binary.Write(m, binary.BigEndian, uint32(len(f))) // #nosec G115 -- an endpoint path or a formatted int64: far under 4 GiB
		m.Write([]byte(f))
	}
	return m.Sum(nil)
}

func (s *Service) signedURL(endpoint string, t runtimeTask, artifact int64, now time.Time) string {
	exp := now.Add(ArtifactURLTTL).Unix()
	v := url.Values{
		"task":       {strconv.FormatInt(t.TaskID, 10)},
		"artifactID": {strconv.FormatInt(artifact, 10)},
		"expires":    {strconv.FormatInt(exp, 10)},
		"sig":        {base64.RawURLEncoding.EncodeToString(signature(t.Key, endpoint, t.TaskID, artifact, exp))},
	}
	return s.url + ArtifactPath + endpoint + "?" + v.Encode()
}

// verify checks a signed URL: its task, and the artifact it names.
func (s *Service) verify(w http.ResponseWriter, r *http.Request, endpoint string) (runtimeTask, int64, bool) {
	q := r.URL.Query()
	task, err1 := strconv.ParseInt(q.Get("task"), 10, 64)
	artifact, err2 := strconv.ParseInt(q.Get("artifactID"), 10, 64)
	exp, err3 := strconv.ParseInt(q.Get("expires"), 10, 64)
	sig, err4 := base64.RawURLEncoding.DecodeString(q.Get("sig"))
	if s.blobs == nil || errors.Join(err1, err2, err3, err4) != nil || task <= 0 || artifact <= 0 {
		http.Error(w, "not a signed URL", http.StatusForbidden)
		return runtimeTask{}, 0, false
	}
	if s.now().Unix() > exp {
		http.Error(w, "the URL has expired", http.StatusForbidden)
		return runtimeTask{}, 0, false
	}
	t, ok, err := s.runtimeBy(r.Context(), nil, task)
	if err != nil {
		slog.ErrorContext(r.Context(), "actions: a signed URL", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return runtimeTask{}, 0, false
	}
	if !ok || !hmac.Equal(sig, signature(t.Key, endpoint, task, artifact, exp)) {
		http.Error(w, "not a signed URL, or its task has ended", http.StatusForbidden)
		return runtimeTask{}, 0, false
	}
	return t, artifact, true
}

// blockList is Azure's Put Block List body: block ids, in order.
type blockList struct {
	IDs []struct {
		ID string `xml:",chardata"`
	} `xml:",any"`
}

// uploadArtifact takes a block (comp=block&blockid=), an appended block
// (comp=appendBlock), or the block list (comp=blocklist), as Azure's blob
// service does.
func (s *Service) uploadArtifact(w http.ResponseWriter, r *http.Request) {
	t, artifact, ok := s.verify(w, r, "UploadArtifact")
	if !ok {
		return
	}
	ctx := r.Context()
	switch comp := r.URL.Query().Get("comp"); comp {
	case "block", "appendBlock", "appendblock":
		id := r.URL.Query().Get("blockid")
		if comp == "block" && (id == "" || len(id) > 128) {
			http.Error(w, "a block needs a block id", http.StatusBadRequest)
			return
		}
		if comp != "block" {
			id = ""
		}
		if r.ContentLength < 0 {
			http.Error(w, "a block needs its Content-Length", http.StatusLengthRequired)
			return
		}
		if r.ContentLength > maxBlock {
			http.Error(w, "a block is at most 64 MiB", http.StatusRequestEntityTooLarge)
			return
		}
		if full, err := s.orgFull(ctx, t.OrgID, r.ContentLength); err != nil {
			slog.ErrorContext(ctx, "actions: the org's storage", "artifact", artifact, "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		} else if full != "" {
			http.Error(w, full, http.StatusRequestEntityTooLarge)
			return
		}
		rnd := make([]byte, 16)
		_, _ = rand.Read(rnd)
		key := fmt.Sprintf("artifacts/%d/%d/%s", t.RunID, artifact, hex.EncodeToString(rnd))
		if err := s.blobs.Put(secrets.ForOrg(ctx, t.OrgID), key, r.Body, r.ContentLength); err != nil {
			slog.ErrorContext(ctx, "actions: storing a block", "artifact", artifact, "err", err)
			http.Error(w, "the block wasn't stored", http.StatusInternalServerError)
			return
		}
		res, err := s.q().ArtifactBlock(ctx, db.ArtifactBlockParams{Task: t.TaskID, Artifact: artifact, BlockID: id,
			Size: r.ContentLength, BlobKey: key, Quota: s.quota})
		if err != nil || res.Problem != "" {
			s.dropBlobs(ctx, []string{key})
		}
		switch {
		case err != nil:
			slog.ErrorContext(ctx, "actions: recording a block", "artifact", artifact, "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		case res.Problem == "quota":
			http.Error(w, "the org's artifacts are at their quota", http.StatusRequestEntityTooLarge)
			return
		case res.Problem != "":
			http.Error(w, "no artifact being uploaded by this task", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusCreated)
	case "blocklist", "blockList":
		var bl blockList
		if err := xml.NewDecoder(http.MaxBytesReader(w, r.Body, maxTwirp)).Decode(&bl); err != nil {
			http.Error(w, "not a block list", http.StatusBadRequest)
			return
		}
		ids := make([]string, 0, len(bl.IDs))
		for _, b := range bl.IDs {
			ids = append(ids, b.ID)
		}
		ok, err := s.q().ArtifactBlocklist(ctx, db.ArtifactBlocklistParams{Task: t.TaskID, Artifact: artifact, Ids: ids})
		if err != nil {
			slog.ErrorContext(ctx, "actions: a block list", "artifact", artifact, "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Error(w, "the block list names a block that wasn't uploaded", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
	default:
		http.Error(w, "comp must be block, appendBlock or blocklist", http.StatusBadRequest)
	}
}

// downloadArtifact streams an uploaded artifact of the URL's task's run.
func (s *Service) downloadArtifact(w http.ResponseWriter, r *http.Request) {
	t, artifact, ok := s.verify(w, r, "DownloadArtifact")
	if !ok {
		return
	}
	ctx := r.Context()
	rows, err := s.q().ArtifactList(ctx, db.ArtifactListParams{Task: t.TaskID, ID: artifact, Now: s.now()})
	if err != nil {
		slog.ErrorContext(ctx, "actions: an artifact", "artifact", artifact, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if len(rows) != 1 {
		http.Error(w, "no such artifact", http.StatusNotFound)
		return
	}
	a := rows[0]
	w.Header().Set("Content-Type", a.ContentType)
	w.Header().Set("Content-Length", strconv.FormatInt(a.Size, 10))
	w.Header().Set("Content-Disposition", "attachment")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if err := StreamBlobs(ctx, s.blobs, w, a.Keys); err != nil {
		slog.ErrorContext(ctx, "actions: streaming an artifact", "artifact", artifact, "err", err)
	}
}

// StreamBlobs writes keys' blobs to w, in order.
func StreamBlobs(ctx context.Context, b blobstore.Store, w io.Writer, keys []string) error {
	for _, k := range keys {
		rc, err := b.Get(ctx, k)
		if err != nil {
			return err
		}
		_, err = io.Copy(w, rc)
		_ = rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// dropBlobs deletes blobs no row ever named (a block the database
// refused). A row's blob goes through blob_garbage when the row goes.
func (s *Service) dropBlobs(ctx context.Context, keys []string) {
	for _, k := range keys {
		if err := s.blobs.Delete(context.WithoutCancel(ctx), k); err != nil {
			slog.WarnContext(ctx, "actions: dropping a blob", "key", k, "err", err)
		}
	}
}
