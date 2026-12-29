package webhook

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// The github and gitea formats (00098): Hagane's events as GitHub's and
// Gitea's webhooks, for the tools that read those. An event becomes one
// message, or several: a branch or tag made or deleted is a push and a
// create or delete, and a merge queue's batch a merge group for each
// candidate.
//
// What the event's payload has comes from it; the rest is as things are
// now (hagane_webhook_context). Known differences from the originals:
// ids are numbers derived from Hagane's; people's emails are noreply
// addresses; and a push's commits don't list their files, which Argo CD
// takes as "anything may have changed".

// Payload formats.
const (
	formatHagane = "hagane"
	formatGitHub = "github"
	formatGitea  = "gitea"
)

// errNoRetry marks failures that trying again won't mend.
var errNoRetry = errors.New("not retried")

// translated are the event types the formats have equivalents of, and
// whether Gitea does too: GitHub has them all. hagane_webhook_translates is
// the same list.
var translated = map[string]bool{
	"push.created": true, "push.updated": true, "push.deleted": true,
	"pull.opened": true, "pull.edited": true, "pull.closed": true, "pull.reopened": true, "pull.merged": true,
	"pull.synchronize": true, "pull.converted_to_draft": true, "pull.ready_for_review": true,
	"pull.review_requested": true, "pull.review_request_removed": true,
	"pull.enqueued": false, "pull.dequeued": false, "pull.automerge.enabled": false, "pull.automerge.disabled": false,
	"issue.opened": true, "issue.edited": true, "issue.closed": true, "issue.reopened": true, "issue.deleted": true,
	"issue.labeled": true, "issue.unlabeled": true, "issue.assigned": true, "issue.unassigned": true,
	"issue.milestoned": true, "issue.demilestoned": true, "issue.locked": false, "issue.unlocked": false,
	"issue.parent_changed": false, "issue.sub_issues_changed": false, "issue.links_changed": false,
	"issue.typed": false, "issue.untyped": false,
	"issue_comment.created": true, "issue_comment.edited": true, "issue_comment.deleted": true,
	"pull_review.submitted": true, "pull_review.dismissed": false,
	"pull_review_comment.created": false, "pull_review_comment.edited": false, "pull_review_comment.deleted": false,
	"status.created": true, "merge_group.checks_requested": true,
	"workflow_run.requested": true, "workflow_run.in_progress": true, "workflow_run.completed": true,
	"release.published": true, "release.edited": true, "release.deleted": true,
	"workflow_job.waiting": true, "workflow_job.queued": true, "workflow_job.in_progress": true, "workflow_job.completed": true,
	"project.created": false, "project.edited": false, "project.closed": false, "project.reopened": false, "project.deleted": false,
	"project_item.created": false, "project_item.edited": false, "project_item.archived": false, "project_item.restored": false,
	"project_item.deleted": false, "project_item.converted": false, "project_item.reordered": false,
	"deployment.created": false, "deployment_status.created": false, "deployment_protection_rule.requested": false,
	"issue.evidence.created": false, "issue.evidence.versioned": false, "issue.evidence.deleted": false,
	"pull.evidence.created": false, "pull.evidence.versioned": false, "pull.evidence.deleted": false,
}

// Translates says whether format has an equivalent of event type typ.
func Translates(format, typ string) bool {
	if format == formatSlack {
		return slackEvents[typ]
	}
	gitea, ok := translated[typ]
	return format == formatHagane || ok && (format == formatGitHub || gitea)
}

// Translated are the event types a format besides hagane has.
func Translated() iter.Seq[string] { return maps.Keys(translated) }

type obj = map[string]any

// message is one request a delivery makes.
type message struct {
	event string // GitHub's or Gitea's name for it
	typ   string // Gitea's X-Gitea-Event-Type, when it isn't event
	body  obj
	// companion: sent beside the message that matters. A receiver that
	// turns it down (4xx, as Argo CD does events it doesn't take)
	// doesn't fail the delivery.
	companion bool
}

// repoInfo is a repo as hagane_webhook_repo_json has it.
type repoInfo struct {
	ID            string
	Name          string
	Description   string
	Visibility    string
	DefaultBranch string `json:"default_branch"`
	Archived      bool
	Fork          bool
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
	Owner         struct {
		Login, Name string
		User        bool
	}
}

func (r *repoInfo) fullName() string { return r.Owner.Login + "/" + r.Name }

// translation is one event being put in another forge's terms.
type translation struct {
	gitea bool
	base  string // Hagane's URL, without a trailing slash
	d     db.WebhookDueRow

	ctx struct { // hagane_webhook_context
		Repo     *repoInfo
		IsPull   bool `json:"is_pull"`
		Issue    json.RawMessage
		Pull     json.RawMessage
		HeadRepo *repoInfo `json:"head_repo"`
		// Project is set on a project's event that has no repo.
		Project bool
	}
	payload map[string]json.RawMessage
	issue   api.Issue
	pull    api.Pull
}

// translate puts delivery d in format, given its context.
func translate(format, base string, d db.WebhookDueRow, context []byte) ([]message, error) {
	if !Translates(format, d.Type) {
		return nil, fmt.Errorf("%s has no equivalent of %s: %w", format, d.Type, errNoRetry)
	}
	t := &translation{gitea: format == formatGitea, base: strings.TrimSuffix(base, "/"), d: d}
	if err := json.Unmarshal(context, &t.ctx); err != nil {
		return nil, err
	}
	family, action, _ := strings.Cut(d.Type, ".")
	if (family == "project" || family == "project_item") && (t.ctx.Project || t.ctx.Repo != nil) {
		if err := json.Unmarshal(d.Payload, &t.payload); err != nil {
			return nil, err
		}
		return t.project(family, action)
	}
	if t.ctx.Repo == nil {
		return nil, fmt.Errorf("the hook's creator may no longer read this event: %w", errNoRetry)
	}
	if err := json.Unmarshal(d.Payload, &t.payload); err != nil {
		return nil, err
	}
	if err := t.load(); err != nil {
		return nil, err
	}
	if format == formatSlack {
		return t.slack()
	}
	switch d.Type {
	case "issue.parent_changed", "issue.sub_issues_changed", "issue.links_changed":
		return t.relation()
	case "issue.evidence.created", "issue.evidence.versioned", "issue.evidence.deleted",
		"pull.evidence.created", "pull.evidence.versioned", "pull.evidence.deleted":
		return t.artifact(d.Type[strings.LastIndex(d.Type, ".")+1:])
	}
	switch family {
	case "push":
		return t.push()
	case "pull":
		return t.pullRequest(action)
	case "issue":
		return t.issueEvent(action)
	case "issue_comment":
		return t.comment(action)
	case "pull_review":
		return t.review(action)
	case "pull_review_comment":
		return t.reviewComment(action)
	case "status":
		return t.status()
	case "merge_group":
		return t.mergeGroup()
	case "release":
		return t.release(action)
	case "deployment", "deployment_status", "deployment_protection_rule":
		return t.deploymentEvent(family)
	default:
		return t.workflow(family)
	}
}

// load fills issue and pull: the payload's when it has the whole thing,
// else as they are now with what the payload has over it.
func (t *translation) load() error {
	pay := func(k string) json.RawMessage { return t.payload[k] }
	var full struct {
		Issue json.RawMessage
		State string
	}
	if raw := pay("pull"); raw != nil {
		if err := json.Unmarshal(raw, &full); err != nil {
			return err
		}
	}
	issue, pull := pay("issue"), pay("pull")
	if full.Issue != nil {
		issue = full.Issue
	} else if err := unmarshal(t.ctx.Pull, &t.pull); err != nil {
		return err
	}
	full.State = ""
	if err := unmarshal(issue, &full); err != nil {
		return err
	}
	if full.State == "" {
		if err := unmarshal(t.ctx.Issue, &t.issue); err != nil {
			return err
		}
	}
	if err := unmarshal(issue, &t.issue); err != nil {
		return err
	}
	return unmarshal(pull, &t.pull)
}

func unmarshal(raw json.RawMessage, v any) error {
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, v)
}

// field reads the payload's k into v.
func (t *translation) field(k string, v any) error { return unmarshal(t.payload[k], v) }

// str is the payload's string k.
func (t *translation) str(k string) string {
	var s string
	_ = t.field(k, &s)
	return s
}

// numID is a positive number that stands for Hagane's id s: GitHub's and
// Gitea's ids are integers. 52 bits, so a JavaScript number holds it.
func numID(s string) int64 {
	sum := sha256.Sum256([]byte(s))
	return int64(binary.BigEndian.Uint64(sum[:8])>>12) | 1
}

func optTime(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return at.UTC().Format(time.RFC3339)
}

// --- people and repos ---

func (t *translation) noreply(login string) string {
	host := "hagane"
	if u, err := url.Parse(t.base); err == nil && u.Hostname() != "" {
		host = u.Hostname()
	}
	return strings.ToLower(login) + "@noreply." + host
}

// owner is a user, bot, agent or org. Its id comes from its login, which
// all of them share one namespace of.
func (t *translation) owner(login, name, kind string) obj {
	if login == "" {
		login = "ghost"
	}
	o := obj{"id": numID("login:" + strings.ToLower(login)), "login": login, "avatar_url": "", "html_url": t.base + "/" + login}
	if t.gitea {
		o["username"], o["full_name"], o["email"] = login, name, t.noreply(login)
		o["visibility"], o["active"] = "public", true
		return o
	}
	typ := map[string]string{"bot": "Bot", "agent": "Bot", "org": "Organization"}[kind]
	if typ == "" {
		typ = "User"
	}
	o["node_id"], o["type"], o["site_admin"], o["url"] = "", typ, false, t.base+"/api/v1/users/"+login
	return o
}

func (t *translation) person(p api.PrincipalRef) obj {
	return t.owner(p.Login, p.DisplayName, string(p.Kind))
}

// optPerson is null for no one.
func (t *translation) optPerson(p api.PrincipalRef) any {
	if p.Login == "" {
		return nil
	}
	return t.person(p)
}

func (t *translation) people(ps []api.PrincipalRef) []obj {
	out := make([]obj, len(ps))
	for i, p := range ps {
		out[i] = t.person(p)
	}
	return out
}

func (t *translation) sender() obj { return t.owner(t.d.ActorLogin, "", t.d.ActorKind) }

func (t *translation) web(path string) string {
	return t.base + "/" + t.ctx.Repo.fullName() + path
}

func (t *translation) api(path string) string {
	if t.gitea {
		return t.base + GiteaPath + "/api/v1/repos/" + t.ctx.Repo.fullName() + path
	}
	return t.base + "/api/v1/repos/" + t.ctx.Repo.fullName() + path
}

func (t *translation) repo(r *repoInfo) obj {
	html := t.base + "/" + r.fullName()
	kind := "org"
	if r.Owner.User {
		kind = "user"
	}
	private := r.Visibility != "public"
	api := t.base
	if t.gitea {
		api += GiteaPath
	}
	o := obj{"id": numID(r.ID), "name": r.Name, "full_name": r.fullName(), "owner": t.owner(r.Owner.Login, r.Owner.Name, kind),
		"private": private, "description": r.Description, "fork": r.Fork, "html_url": html,
		"url": api + "/api/v1/repos/" + r.fullName(), "clone_url": html + ".git", "default_branch": r.DefaultBranch,
		"archived": r.Archived, "created_at": optTime(r.CreatedAt), "updated_at": optTime(r.UpdatedAt)}
	if t.gitea {
		o["internal"], o["empty"], o["mirror"], o["template"] = r.Visibility == "internal", false, false, false
		o["ssh_url"], o["has_issues"], o["has_pull_requests"], o["has_actions"] = "", true, true, true
		o["permissions"] = obj{"admin": false, "push": false, "pull": true}
		return o
	}
	o["node_id"], o["visibility"], o["git_url"], o["ssh_url"] = "", r.Visibility, html+".git", ""
	o["pushed_at"], o["has_issues"], o["disabled"], o["topics"] = optTime(r.UpdatedAt), true, false, []string{}
	return o
}

// event is a message about the repo by the actor, with extra's fields.
func (t *translation) event(name, typ string, extra obj) message {
	b := obj{"repository": t.repo(t.ctx.Repo), "sender": t.sender()}
	if !t.gitea && !t.ctx.Repo.Owner.User {
		o := t.ctx.Repo.Owner
		b["organization"] = obj{"login": o.Login, "id": numID("login:" + strings.ToLower(o.Login)), "node_id": "", "description": nil,
			"url": t.base + "/api/v1/orgs/" + o.Login, "avatar_url": ""}
	}
	for k, v := range extra {
		b[k] = v
	}
	return message{event: name, typ: typ, body: b}
}

// --- push, create, delete ---

type pushCommit struct {
	ID, Message string
	Timestamp   time.Time
	Author      struct{ Name, Email string }
	Committer   struct{ Name, Email string }
}

func (t *translation) commit(c pushCommit) obj {
	files := []string{} // not known
	o := obj{"id": c.ID, "message": c.Message, "url": t.web("/commit/" + c.ID), "timestamp": c.Timestamp.Format(time.RFC3339),
		"author":    obj{"name": c.Author.Name, "email": c.Author.Email, "username": ""},
		"committer": obj{"name": c.Committer.Name, "email": c.Committer.Email, "username": ""},
		"added":     files, "removed": files, "modified": files}
	if !t.gitea {
		o["tree_id"], o["distinct"] = "", true
	}
	return o
}

func (t *translation) push() ([]message, error) {
	ref, before, after := t.str("ref"), t.str("before"), t.str("after")
	var forced bool
	var total int
	var cs []pushCommit
	if err := errors.Join(t.field("forced", &forced), t.field("total_commits", &total), t.field("commits", &cs)); err != nil {
		return nil, err
	}
	created, deleted := before == "", after == ""
	zero := strings.Repeat("0", max(len(before), len(after)))
	if created {
		before = zero
	}
	if deleted {
		after = zero
	}
	compare := t.web("/compare?base=" + url.QueryEscape(before) + "&head=" + url.QueryEscape(after))
	switch {
	case deleted:
		compare = t.web("")
	case created:
		compare = t.web("/commit/" + after)
	}
	var head any
	if !deleted {
		// The push's own newest commit, when it lists it; else just which.
		c := pushCommit{ID: after, Timestamp: t.d.EventAt}
		if n := len(cs); n > 0 && cs[n-1].ID == after {
			c = cs[n-1]
		}
		head = t.commit(c)
	}
	if t.gitea {
		slices.Reverse(cs) // Gitea's are newest first
	}
	commits := make([]obj, len(cs))
	for i, c := range cs {
		commits[i] = t.commit(c)
	}
	body := obj{"ref": ref, "before": before, "after": after, "commits": commits, "head_commit": head}
	if t.gitea {
		body["compare_url"], body["total_commits"], body["pusher"] = compare, total, t.sender()
	} else {
		body["compare"], body["created"], body["deleted"], body["forced"], body["base_ref"] = compare, created, deleted, forced, nil
		body["pusher"] = obj{"name": t.d.ActorLogin, "email": t.noreply(t.d.ActorLogin)}
	}
	m := t.event("push", "", body)
	if !t.gitea {
		// Unix times, in this event alone.
		r := m.body["repository"].(obj)
		r["created_at"], r["pushed_at"] = t.ctx.Repo.CreatedAt.Unix(), t.d.EventAt.Unix()
		r["master_branch"] = t.ctx.Repo.DefaultBranch
		r["owner"].(obj)["name"] = t.ctx.Repo.Owner.Login
	}
	out := []message{m}
	if created || deleted {
		kind, name := "branch", strings.TrimPrefix(ref, "refs/heads/")
		if n, ok := strings.CutPrefix(ref, "refs/tags/"); ok {
			kind, name = "tag", n
		}
		b := obj{"ref": name, "ref_type": kind, "pusher_type": "user"}
		event := "delete"
		if created {
			event = "create"
			if t.gitea {
				b["sha"] = after
			} else {
				b["master_branch"], b["description"] = t.ctx.Repo.DefaultBranch, t.ctx.Repo.Description
			}
		}
		c := t.event(event, "", b)
		c.companion = true
		out = append(out, c)
	}
	return out, nil
}

// --- releases ---

func (t *translation) release(action string) ([]message, error) {
	var r api.Release
	if err := t.field("release", &r); err != nil {
		return nil, err
	}
	if t.gitea && action == "edited" {
		action = "updated"
	}
	return []message{t.event("release", "", obj{"action": action, "release": t.releaseObj(r)})}, nil
}

// --- projects_v2, projects_v2_item ---

// projectEvent is how Hagane's project events name a project and item.
type projectEvent struct {
	Project struct {
		ID               string
		Number           int64
		Title            string
		ShortDescription string `json:"short_description"`
		Public           bool
		ClosedAt         *time.Time `json:"closed_at"`
		CreatedAt        time.Time  `json:"created_at"`
		UpdatedAt        time.Time  `json:"updated_at"`
		Owner            struct{ Login, Kind string }
	}
	Item struct {
		ID          string
		ContentType string     `json:"content_type"`
		ContentID   string     `json:"content_id"`
		ArchivedAt  *time.Time `json:"archived_at"`
		CreatedAt   time.Time  `json:"created_at"`
		UpdatedAt   time.Time  `json:"updated_at"`
	}
	DeletedAt *time.Time `json:"deleted_at"`
	Changes   struct {
		FieldValue *struct {
			FieldID   string `json:"field_id"`
			FieldName string `json:"field_name"`
			FieldType string `json:"field_type"`
		} `json:"field_value"`
		Title, ShortDescription, Public json.RawMessage
	}
}

func optTimeP(at *time.Time) any {
	if at == nil {
		return nil
	}
	return optTime(*at)
}

// project is GitHub's projects_v2 or projects_v2_item: the project, or the
// item, by id, as GitHub's has it; an item's content only by its node id,
// as GitHub's does.
func (t *translation) project(family, action string) ([]message, error) {
	var e projectEvent
	raw, err := json.Marshal(t.payload)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil, err
	}
	owner, kind := e.Project.Owner.Login, "org"
	if e.Project.Owner.Kind == "user" {
		kind = "user"
	}
	b := obj{"action": action, "sender": t.sender()}
	if kind == "org" {
		b["organization"] = obj{"login": owner, "id": numID("login:" + strings.ToLower(owner)), "node_id": "", "description": nil,
			"url": t.base + "/api/v1/orgs/" + owner, "avatar_url": ""}
	}
	node := "PVT_" + e.Project.ID
	if family == "project" {
		p := obj{"id": numID(e.Project.ID), "node_id": node, "number": e.Project.Number, "title": e.Project.Title,
			"short_description": e.Project.ShortDescription, "description": nil, "public": e.Project.Public,
			"closed_at": optTimeP(e.Project.ClosedAt), "created_at": optTime(e.Project.CreatedAt), "updated_at": optTime(e.Project.UpdatedAt),
			"deleted_at": optTimeP(e.DeletedAt), "owner": t.owner(owner, "", kind),
			"creator": nil}
		b["projects_v2"] = p
		ch := obj{}
		for k, v := range map[string]json.RawMessage{"title": e.Changes.Title, "short_description": e.Changes.ShortDescription,
			"public": e.Changes.Public} {
			if v != nil {
				var from struct{ From any }
				_ = json.Unmarshal(v, &from)
				ch[k] = obj{"from": from.From}
			}
		}
		if len(ch) > 0 {
			b["changes"] = ch
		}
		return []message{{event: "projects_v2", body: b}}, nil
	}
	item := obj{"id": numID(e.Item.ID), "node_id": "PVTI_" + e.Item.ID, "project_node_id": node, "content_type": e.Item.ContentType,
		"creator": nil, "created_at": optTime(e.Item.CreatedAt), "updated_at": optTime(e.Item.UpdatedAt),
		"archived_at": optTimeP(e.Item.ArchivedAt)}
	if e.Item.ContentID != "" {
		prefix := "I_"
		if e.Item.ContentType == "PullRequest" {
			prefix = "PR_"
		}
		item["content_node_id"] = prefix + e.Item.ContentID
	} else {
		item["content_node_id"] = "DI_" + e.Item.ID
	}
	b["projects_v2_item"] = item
	if f := e.Changes.FieldValue; f != nil {
		b["changes"] = obj{"field_value": obj{"field_node_id": "PVTF_" + f.FieldID, "field_type": f.FieldType, "field_name": f.FieldName}}
	}
	return []message{{event: "projects_v2_item", body: b}}, nil
}

func (t *translation) releaseObj(r api.Release) obj {
	name, target := r.Title, r.Target
	if name == "" {
		name = r.Tag
	}
	if target == "" {
		target = t.ctx.Repo.DefaultBranch
	}
	tag := url.PathEscape(r.Tag)
	assets := make([]obj, len(r.Assets))
	for i, a := range r.Assets {
		assets[i] = obj{"id": numID(a.Id.String()), "name": a.Name, "size": a.Size, "download_count": 0, "created_at": optTime(a.CreatedAt),
			"browser_download_url": t.api("/tags/" + tag + "/release/assets/" + url.PathEscape(a.Name))}
		if t.gitea {
			assets[i]["uuid"] = a.Id.String()
			assets[i]["browser_download_url"] = t.base + GiteaPath + "/" + t.ctx.Repo.fullName() + "/releases/download/" + tag + "/" + url.PathEscape(a.Name)
		} else {
			assets[i]["digest"], assets[i]["state"] = "sha256:"+a.Sha256, "uploaded"
			assets[i]["content_type"], assets[i]["uploader"] = "application/octet-stream", t.person(a.Uploader)
		}
	}
	o := obj{"id": numID(r.Id.String()), "tag_name": r.Tag, "target_commitish": target, "name": name, "body": r.Body, "draft": r.Draft,
		"prerelease": r.Prerelease, "created_at": optTime(r.CreatedAt), "published_at": optTime(r.PublishedAt), "author": t.person(r.Author),
		"url": t.api("/releases/" + r.Id.String()), "html_url": t.web("/releases/tag/" + tag), "assets": assets,
		"tarball_url": nil, "zipball_url": nil}
	if !r.Draft {
		src := t.base + "/api/v1/repos/" + t.ctx.Repo.fullName() + "/archive?ref=" + url.QueryEscape("refs/tags/"+r.Tag) + "&format="
		o["tarball_url"], o["zipball_url"] = src+"tar.gz", src+"zip"
	}
	return o
}

// --- issues and pull requests ---

func (t *translation) label(l api.Label) obj {
	o := obj{"id": numID(l.Id.String()), "name": l.Name, "color": strings.TrimPrefix(l.Color, "#"), "description": l.Description}
	if t.gitea {
		o["exclusive"], o["is_archived"] = l.Exclusive, l.Archived
	} else {
		o["default"] = false
	}
	return o
}

func (t *translation) labels(ls []api.Label) []obj {
	out := make([]obj, len(ls))
	for i, l := range ls {
		out[i] = t.label(l)
	}
	return out
}

// issueType is a type as GitHub's issue_type, or nil for none.
func (t *translation) issueType(it api.IssueType) any {
	if it.Id == uuid.Nil {
		return nil
	}
	return obj{"id": numID(it.Id.String()), "node_id": "", "name": it.Name, "description": it.Description,
		"color": string(it.Color), "is_enabled": it.IsEnabled, "created_at": optTime(it.CreatedAt), "updated_at": optTime(it.UpdatedAt)}
}

// fieldValues are an issue's values as GitHub's issue_field_values.
func (t *translation) fieldValues(vs []api.IssueFieldValue) []obj {
	out := make([]obj, len(vs))
	for i, v := range vs {
		o := obj{"issue_field_id": numID(v.IssueFieldId.String()), "node_id": "", "data_type": string(v.DataType), "value": v.Value}
		if v.SingleSelectOption.Id != uuid.Nil {
			o["single_select_option"] = obj{"id": numID(v.SingleSelectOption.Id.String()), "name": v.SingleSelectOption.Name,
				"color": string(v.SingleSelectOption.Color)}
		}
		out[i] = o
	}
	return out
}

func (t *translation) milestone(m api.Milestone) any {
	if m.Id == uuid.Nil {
		return nil
	}
	return obj{"id": numID(m.Id.String()), "title": m.Title, "description": m.Description, "state": string(m.State),
		"open_issues": m.OpenIssues, "closed_issues": m.ClosedIssues, "created_at": optTime(m.CreatedAt),
		"updated_at": optTime(m.UpdatedAt), "closed_at": optTime(m.ClosedAt), "due_on": optTime(m.DueOn.Time)}
}

// common are the fields an issue and a pull request share.
func (t *translation) common() obj {
	i := t.issue
	closed := i.ClosedAt
	if i.State != api.Closed {
		closed = time.Time{}
	}
	o := obj{"id": numID(i.Id.String()), "number": i.Number, "title": i.Title, "body": i.Body, "state": string(i.State),
		"user": t.person(i.Author), "labels": t.labels(i.Labels), "assignees": t.people(i.Assignees), "assignee": nil,
		"milestone": t.milestone(i.Milestone), "comments": i.Comments,
		"created_at": optTime(i.CreatedAt), "updated_at": optTime(i.UpdatedAt), "closed_at": optTime(closed)}
	if len(i.Assignees) > 0 {
		o["assignee"] = t.person(i.Assignees[0])
	}
	if t.gitea {
		o["is_locked"] = i.Locked
	} else {
		o["node_id"], o["locked"], o["active_lock_reason"], o["author_association"] = "", i.Locked, nil, "NONE"
		if i.LockReason != "" {
			o["active_lock_reason"] = string(i.LockReason)
		}
	}
	return o
}

func (t *translation) issueObj() obj {
	o, n := t.common(), t.issue.Number
	o["html_url"], o["url"], o["pull_request"] = t.web(fmt.Sprintf("/issues/%d", n)), t.api(fmt.Sprintf("/issues/%d", n)), nil
	if t.ctx.IsPull {
		page := t.web(fmt.Sprintf("/pulls/%d", n))
		o["html_url"] = page
		if t.gitea {
			o["pull_request"] = obj{"merged": t.pull.Merged, "merged_at": optTime(t.pull.MergedAt), "draft": t.pull.Draft, "html_url": page}
		} else {
			o["pull_request"] = obj{"url": t.api(fmt.Sprintf("/pulls/%d", n)), "html_url": page, "merged_at": optTime(t.pull.MergedAt)}
			o["draft"] = t.pull.Draft
		}
	} else if !t.gitea {
		delete(o, "pull_request") // its presence is what says it's one
	}
	if t.gitea {
		o["repository"] = obj{"id": numID(t.ctx.Repo.ID), "name": t.ctx.Repo.Name, "owner": t.ctx.Repo.Owner.Login, "full_name": t.ctx.Repo.fullName()}
	} else {
		o["repository_url"], o["state_reason"] = t.api(""), nil
		if t.issue.StateReason != "" {
			o["state_reason"] = string(t.issue.StateReason)
		}
		if !t.ctx.IsPull {
			o["type"], o["issue_field_values"] = t.issueType(t.issue.Type), t.fieldValues(t.issue.IssueFieldValues)
		}
	}
	return o
}

func (t *translation) pullObj() obj {
	o, p, n := t.common(), t.pull, t.issue.Number
	side := func(b api.PullBranch, r *repoInfo, id any) obj {
		s := obj{"ref": b.Ref, "sha": b.Sha, "repo": nil}
		owner, _, _ := strings.Cut(b.Repo, "/")
		if r != nil {
			s["repo"], owner, id = t.repo(r), r.Owner.Login, numID(r.ID)
		}
		s["label"] = b.Ref
		if t.gitea {
			s["repo_id"] = id
			return s
		}
		s["user"] = nil
		if owner != "" {
			s["label"], s["user"] = owner+":"+b.Ref, t.owner(owner, "", "")
		}
		if r != nil {
			s["user"] = s["repo"].(obj)["owner"]
		}
		return s
	}
	head := t.ctx.Repo
	if p.Head.CrossRepo {
		head = t.ctx.HeadRepo // nil: gone, or not the hook's creator's to see
	}
	page := t.web(fmt.Sprintf("/pulls/%d", n))
	o["html_url"], o["url"] = page, t.api(fmt.Sprintf("/pulls/%d", n))
	o["base"], o["head"] = side(p.Base, t.ctx.Repo, nil), side(p.Head, head, -1)
	o["draft"], o["merged"], o["merged_at"] = p.Draft, p.Merged, optTime(p.MergedAt)
	o["merged_by"], o["merge_commit_sha"], o["mergeable"] = t.optPerson(p.MergedBy), nil, nil
	if p.MergeCommitSha != "" {
		o["merge_commit_sha"] = p.MergeCommitSha
	}
	if p.Mergeable != nil {
		o["mergeable"] = *p.Mergeable
	} else if t.gitea {
		o["mergeable"] = false
	}
	o["requested_reviewers"] = t.people(p.RequestedReviewers)
	teams := make([]obj, len(p.RequestedTeams))
	for i, x := range p.RequestedTeams {
		teams[i] = t.team(x.Slug, x.Name)
	}
	// Counted only when the event has them.
	if p.Commits > 0 || p.ChangedFiles > 0 {
		o["additions"], o["deletions"], o["changed_files"] = p.Additions, p.Deletions, p.ChangedFiles
		if !t.gitea {
			o["commits"] = p.Commits
		}
	}
	if t.gitea {
		o["requested_reviewers_teams"], o["merge_base"] = teams, p.MergeBaseSha
		return o
	}
	o["requested_teams"], o["mergeable_state"], o["auto_merge"], o["maintainer_can_modify"] = teams, "unknown", nil, false
	o["issue_url"], o["statuses_url"] = t.api(fmt.Sprintf("/issues/%d", n)), t.api("/statuses/"+p.Head.Sha)
	if a := p.AutoMerge; a.EnabledBy.Login != "" {
		o["auto_merge"] = obj{"enabled_by": t.person(a.EnabledBy), "merge_method": string(a.Method), "commit_title": a.CommitTitle, "commit_message": a.CommitMessage}
	}
	return o
}

func (t *translation) team(slug, name string) obj {
	if name == "" {
		name = slug
	}
	return obj{"id": numID("team:" + t.ctx.Repo.Owner.Login + "/" + slug), "name": name, "slug": slug}
}

// changes is what an edit changed, as both forges say it: Hagane's, but
// for a pull request's base, which is a ref.
func (t *translation) changes() obj {
	var in map[string]struct{ From any }
	out := obj{}
	if t.field("changes", &in) != nil { // labels' and assignees' are other shapes
		return out
	}
	for _, k := range []string{"title", "body"} {
		if c, ok := in[k]; ok {
			out[k] = obj{"from": c.From}
		}
	}
	if c, ok := in["base"]; ok {
		out["base"] = obj{"ref": obj{"from": c.From}}
	}
	return out
}

// pullMessage is a pull_request message.
func (t *translation) pullMessage(typ, action string, extra obj) ([]message, error) {
	if t.pull.Head.Ref == "" {
		return nil, fmt.Errorf("the hook's creator may not read pull requests here: %w", errNoRetry)
	}
	b := obj{"action": action, "number": t.issue.Number, "pull_request": t.pullObj()}
	for k, v := range extra {
		b[k] = v
	}
	return []message{t.event("pull_request", typ, b)}, nil
}

func (t *translation) pullRequest(action string) ([]message, error) {
	extra, typ := obj{}, ""
	switch action {
	case "merged":
		t.pull.Merged = true
		t.issue.State = api.Closed
		if t.issue.ClosedAt.IsZero() {
			t.issue.ClosedAt = t.d.EventAt
		}
		action = "closed"
	case "edited":
		extra["changes"] = t.changes()
	case "synchronize":
		if before := t.str("before"); before != "" {
			extra["before"] = before
		}
		extra["after"] = t.pull.Head.Sha
		if t.gitea {
			action, typ = "synchronized", "pull_request_sync"
		}
	case "converted_to_draft", "ready_for_review":
		if t.gitea { // a draft is a title there
			action, extra["changes"] = "edited", obj{}
		}
	case "review_requested", "review_request_removed":
		if t.gitea {
			typ = "pull_request_review_request"
		}
		if r := t.str("reviewer"); r != "" {
			extra["requested_reviewer"] = t.owner(r, "", "")
		} else if slug := t.str("team"); slug != "" && !t.gitea {
			extra["requested_team"] = t.team(slug, "")
		}
	case "dequeued":
		extra["reason"] = t.str("reason")
	case "automerge.enabled":
		action = "auto_merge_enabled"
	case "automerge.disabled":
		action, extra["reason"] = "auto_merge_disabled", t.str("reason")
	}
	return t.pullMessage(typ, action, extra)
}

func (t *translation) issueEvent(action string) ([]message, error) {
	var changed struct {
		Label    api.Label
		Assignee string
	}
	extra, kind := obj{}, ""
	switch action {
	case "edited":
		extra["changes"] = t.changes()
	case "labeled", "unlabeled":
		if err := t.field("changes", &changed); err != nil {
			return nil, err
		}
		if t.gitea {
			kind, action = "label", "label_updated"
			if len(t.issue.Labels) == 0 {
				action = "label_cleared"
			}
		} else {
			extra["label"] = t.label(changed.Label)
		}
	case "assigned", "unassigned":
		if err := t.field("changes", &changed); err != nil {
			return nil, err
		}
		kind = "assign"
		if !t.gitea {
			extra["assignee"] = t.owner(changed.Assignee, "", "")
		}
	case "milestoned", "demilestoned":
		kind = "milestone"
		if m := t.milestone(t.issue.Milestone); !t.gitea && m != nil {
			extra["milestone"] = m
		}
	case "typed", "untyped": // GitHub's only
		var was struct {
			Type struct{ From api.IssueType }
		}
		if err := t.field("changes", &was); err != nil {
			return nil, err
		}
		extra["type"] = t.issueType(t.issue.Type)
		if action == "untyped" {
			extra["type"] = t.issueType(was.Type.From)
		}
	}
	typ := func(prefix string) string {
		if !t.gitea || kind == "" {
			return ""
		}
		return prefix + kind
	}
	if t.ctx.IsPull {
		if action == "deleted" {
			return nil, fmt.Errorf("neither forge says a pull request was deleted: %w", errNoRetry)
		}
		return t.pullMessage(typ("pull_request_"), action, extra)
	}
	extra["action"], extra["issue"] = action, t.issueObj()
	if t.gitea {
		extra["number"] = t.issue.Number
	}
	return []message{t.event("issues", typ("issue_"), extra)}, nil
}

// linkedIssue is a link event's other issue: a parent, a sub-issue, or
// one that blocks or is blocked (00140).
type linkedIssue struct {
	Kind       string
	Issue      api.Issue
	Repository repoInfo
}

// otherIssueObj is an issue of the event's link, in its own repo.
func (t *translation) otherIssueObj(i api.Issue, r *repoInfo) obj {
	issue, repo, pull := t.issue, t.ctx.Repo, t.ctx.IsPull
	defer func() { t.issue, t.ctx.Repo, t.ctx.IsPull = issue, repo, pull }()
	t.issue, t.ctx.Repo, t.ctx.IsPull = i, r, false
	return t.issueObj()
}

// relation is a link event as GitHub has it: sub_issues for a parent and
// its sub-issues, issue_dependencies for what blocks what.
func (t *translation) relation() ([]message, error) {
	var l linkedIssue
	var action string
	if err := t.field("linked", &l); err != nil {
		return nil, err
	}
	if err := t.field("action", &action); err != nil {
		return nil, err
	}
	here, hereRepo := t.issueObj(), t.repo(t.ctx.Repo)
	there, thereRepo := t.otherIssueObj(l.Issue, &l.Repository), t.repo(&l.Repository)
	hereID, thereID := numID(t.issue.Id.String()), numID(l.Issue.Id.String())
	sub := func(act string, parent, parentRepo, child, childRepo obj, parentID, childID int64) []message {
		return []message{t.event("sub_issues", "", obj{"action": act, "parent_issue_id": parentID, "parent_issue": parent,
			"parent_issue_repo": parentRepo, "sub_issue_id": childID, "sub_issue": child, "sub_issue_repo": childRepo})}
	}
	dep := func(act string, blocked, blockedRepo, blocking, blockingRepo obj) []message {
		return []message{t.event("issue_dependencies", "", obj{"action": act, "blocked_issue": blocked, "blocked_issue_repo": blockedRepo,
			"blocking_issue": blocking, "blocking_issue_repo": blockingRepo})}
	}
	switch l.Kind {
	case "parent": // this is the sub-issue
		return sub("parent_issue_"+action, there, thereRepo, here, hereRepo, thereID, hereID), nil
	case "sub_issue":
		return sub("sub_issue_"+action, here, hereRepo, there, thereRepo, hereID, thereID), nil
	case "blocked_by":
		return dep("blocked_by_"+action, here, hereRepo, there, thereRepo), nil
	case "blocking":
		return dep("blocking_"+action, there, thereRepo, here, hereRepo), nil
	}
	return nil, fmt.Errorf("GitHub has no %s link: %w", l.Kind, errNoRetry)
}

func (t *translation) commentObj(c api.IssueComment, page string) obj {
	o := obj{"id": numID(c.Id.String()), "body": c.Body, "user": t.person(c.Author), "created_at": optTime(c.CreatedAt),
		"updated_at": optTime(c.UpdatedAt), "html_url": page + "#comment-" + c.Id.String()}
	if t.gitea {
		o["issue_url"], o["pull_request_url"] = page, ""
		if t.ctx.IsPull {
			o["issue_url"], o["pull_request_url"] = "", page
		}
	}
	return o
}

func (t *translation) comment(action string) ([]message, error) {
	var c api.IssueComment
	if err := t.field("comment", &c); err != nil {
		return nil, err
	}
	is := t.issueObj()
	page := is["html_url"].(string)
	o := t.commentObj(c, page)
	b := obj{"action": action, "issue": is, "comment": o}
	if action == "edited" {
		b["changes"] = t.changes()
	}
	typ := ""
	if t.gitea {
		b["is_pull"] = t.ctx.IsPull
		if t.ctx.IsPull {
			typ = "pull_request_comment"
			if t.pull.Head.Ref != "" {
				b["pull_request"] = t.pullObj()
			}
		}
	} else {
		o["node_id"], o["author_association"], o["issue_url"] = "", "NONE", is["url"]
	}
	return []message{t.event("issue_comment", typ, b)}, nil
}

// --- evidence ---

// artifact is GitHub's issue_artifact or pull_request_artifact event:
// created, updated (a version, or the description) or deleted.
func (t *translation) artifact(action string) ([]message, error) {
	var a api.IssueArtifact
	if err := t.field("artifact", &a); err != nil {
		return nil, err
	}
	if action == "versioned" {
		action = "updated"
	}
	o := obj{"id": numID(a.Id.String()), "number": a.Number, "type": string(a.Type), "name": a.Name, "description": a.Description,
		"body": a.Body, "html_url": a.HtmlUrl, "creator": t.person(a.Creator), "updated_by_actor": t.optPerson(a.UpdatedByActor),
		"created_at": optTime(a.CreatedAt), "updated_at": optTime(a.UpdatedAt), "version": a.Version}
	if a.Url != "" {
		o["url"] = a.Url
	}
	if t.ctx.IsPull {
		o["commit_oid"] = nil
		if a.CommitOid != "" {
			o["commit_oid"] = a.CommitOid
		}
		return []message{t.event("pull_request_artifact", "", obj{"action": action, "pull_request": t.pullObj(), "artifact": o})}, nil
	}
	return []message{t.event("issue_artifact", "", obj{"action": action, "issue": t.issueObj(), "artifact": o})}, nil
}

// --- reviews ---

func (t *translation) review(action string) ([]message, error) {
	var r api.PullReview
	if err := t.field("review", &r); err != nil {
		return nil, err
	}
	if t.gitea {
		event, typ := "pull_request_comment", "pull_request_review_comment"
		switch r.State {
		case api.ReviewApproved:
			event, typ = "pull_request_approved", "pull_request_review_approved"
		case api.ReviewChangesRequested:
			event, typ = "pull_request_rejected", "pull_request_review_rejected"
		}
		ms, err := t.pullMessage(typ, "reviewed", obj{"review": obj{"type": typ, "content": r.Body}, "commit_id": r.CommitSha})
		if err == nil {
			ms[0].event = event
		}
		return ms, err
	}
	ms, err := t.pullMessage("", action, obj{"review": obj{"id": numID(r.Id.String()), "node_id": "", "user": t.person(r.Author),
		"body": r.Body, "state": string(r.State), "commit_id": r.CommitSha, "submitted_at": optTime(r.SubmittedAt),
		"html_url": t.web(fmt.Sprintf("/pulls/%d", t.issue.Number)), "author_association": "NONE"}})
	if err == nil {
		ms[0].event = "pull_request_review"
	}
	return ms, err
}

func (t *translation) reviewComment(action string) ([]message, error) {
	var c api.PullReviewComment
	if err := t.field("comment", &c); err != nil {
		return nil, err
	}
	o := obj{"id": numID(c.Id.String()), "node_id": "", "user": t.person(c.Author), "body": c.Body, "path": c.Path, "side": "RIGHT",
		"line": c.Line, "start_line": nil, "commit_id": c.CommitSha, "original_commit_id": c.CommitSha, "diff_hunk": "",
		"created_at": optTime(c.CreatedAt), "updated_at": optTime(c.UpdatedAt), "author_association": "NONE",
		"html_url": t.web(fmt.Sprintf("/pulls/%d/files", t.issue.Number))}
	if strings.EqualFold(string(c.Side), "left") || strings.EqualFold(string(c.Side), "old") {
		o["side"] = "LEFT"
	}
	if c.StartLine > 0 {
		o["start_line"] = c.StartLine
	}
	if c.InReplyTo != uuid.Nil {
		o["in_reply_to_id"] = numID(c.InReplyTo.String())
	}
	if c.ReviewId != uuid.Nil {
		o["pull_request_review_id"] = numID(c.ReviewId.String())
	}
	extra := obj{"comment": o}
	if action == "edited" {
		extra["changes"] = t.changes()
	}
	ms, err := t.pullMessage("", action, extra)
	if err == nil {
		ms[0].event = "pull_request_review_comment"
	}
	return ms, err
}

// --- commits' checks ---

func (t *translation) status() ([]message, error) {
	var s api.CommitStatus
	if err := t.field("status", &s); err != nil {
		return nil, err
	}
	sha := t.str("sha")
	id := s.Id.String()
	if s.Id == uuid.Nil { // Actions' own have none
		id = t.d.EventID.String()
	}
	b := obj{"id": numID(id), "sha": sha, "context": s.Context, "state": string(s.State), "description": s.Description,
		"target_url": s.TargetUrl, "created_at": optTime(s.CreatedAt), "updated_at": optTime(s.CreatedAt)}
	if t.gitea {
		b["commit"] = t.commit(pushCommit{ID: sha, Timestamp: s.CreatedAt})
	} else {
		b["name"], b["branches"] = t.ctx.Repo.fullName(), []obj{}
		b["commit"] = obj{"sha": sha, "html_url": t.web("/commit/" + sha), "url": t.api("/commits/" + sha)}
	}
	return []message{t.event("status", "", b)}, nil
}

func (t *translation) mergeGroup() ([]message, error) {
	var cs []struct{ Sha, Ref string }
	if err := t.field("candidates", &cs); err != nil {
		return nil, err
	}
	out := make([]message, 0, len(cs))
	for _, c := range cs {
		out = append(out, t.event("merge_group", "", obj{"action": "checks_requested", "merge_group": obj{
			"head_sha": c.Sha, "head_ref": c.Ref, "base_sha": t.str("base_sha"), "base_ref": "refs/heads/" + t.str("base_ref"),
			"head_commit": t.commit(pushCommit{ID: c.Sha, Timestamp: t.d.EventAt})}}))
	}
	return out, nil
}

// workflow is a workflow_run or workflow_job message: Hagane's payload is
// already GitHub's shape, but for its links and a few fields.
func (t *translation) workflow(family string) ([]message, error) {
	var o, run obj
	if err := errors.Join(t.field(family, &o), t.field("workflow_run", &run)); err != nil {
		return nil, err
	}
	path, _ := run["path"].(string)
	name, _ := run["name"].(string)
	number, _ := run["run_number"].(float64)
	page := t.web(fmt.Sprintf("/actions/runs/%d", int64(number)))
	for _, k := range []string{"source_sha", "trust", "ref", "class", "job_key"} {
		delete(o, k)
	}
	o["html_url"], o["node_id"] = page, ""
	b := obj{"action": t.str("action"), family: o}
	if family == "workflow_job" {
		o["run_url"], o["steps"] = page, []obj{}
		return []message{t.event(family, "", b)}, nil
	}
	id := numID("workflow:" + t.ctx.Repo.ID + ":" + path)
	o["workflow_id"], o["display_title"], o["pull_requests"] = id, name, []obj{}
	o["updated_at"] = optTime(t.d.EventAt)
	login, _ := o["actor"].(string)
	o["actor"] = t.owner(login, "", "")
	o["triggering_actor"] = o["actor"]
	o["repository"] = t.repo(t.ctx.Repo)
	o["head_repository"] = o["repository"]
	b["workflow"] = obj{"id": id, "name": name, "path": path, "state": "active", "html_url": t.web("/actions"), "url": t.web("/actions")}
	return []message{t.event(family, "", b)}, nil
}

// --- deployments (00284) ---

// hagDeployment is a deployment as hagane_deployment_json has it.
type hagDeployment struct {
	ID                    int64          `json:"id"`
	Environment           string         `json:"environment"`
	Task                  string         `json:"task"`
	Ref                   string         `json:"ref"`
	Sha                   string         `json:"sha"`
	Description           string         `json:"description"`
	Payload               map[string]any `json:"payload"`
	TransientEnvironment  bool           `json:"transient_environment"`
	ProductionEnvironment bool           `json:"production_environment"`
	Creator               string         `json:"creator"`
	RunNumber             int64          `json:"run_number"`
	CreatedAt             time.Time      `json:"created_at"`
	UpdatedAt             time.Time      `json:"updated_at"`
}

// deploymentObj is GitHub's deployment. Its ref is a branch's or tag's
// name, as tools gave it to GitHub.
func (t *translation) deploymentObj(d hagDeployment) obj {
	ref := strings.TrimPrefix(strings.TrimPrefix(d.Ref, "refs/heads/"), "refs/tags/")
	url := t.api(fmt.Sprintf("/deployments/%d", d.ID))
	o := obj{"url": url, "id": d.ID, "node_id": "", "sha": d.Sha, "ref": ref, "task": d.Task, "payload": d.Payload,
		"original_environment": d.Environment, "environment": d.Environment, "description": nilIfEmpty(d.Description),
		"creator": t.owner(d.Creator, "", ""), "created_at": optTime(d.CreatedAt), "updated_at": optTime(d.UpdatedAt),
		"statuses_url": url + "/statuses", "repository_url": t.api(""),
		"transient_environment": d.TransientEnvironment, "production_environment": d.ProductionEnvironment}
	if d.Payload == nil {
		o["payload"] = obj{}
	}
	return o
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (t *translation) deploymentEvent(family string) ([]message, error) {
	var d hagDeployment
	if err := t.field("deployment", &d); err != nil {
		return nil, err
	}
	b := obj{"action": t.str("action"), "deployment": t.deploymentObj(d)}
	switch family {
	case "deployment_status":
		var s struct {
			ID             int64     `json:"id"`
			State          string    `json:"state"`
			Description    string    `json:"description"`
			LogURL         string    `json:"log_url"`
			EnvironmentURL string    `json:"environment_url"`
			Creator        string    `json:"creator"`
			CreatedAt      time.Time `json:"created_at"`
		}
		if err := t.field("deployment_status", &s); err != nil {
			return nil, err
		}
		if s.LogURL == "" && d.RunNumber != 0 {
			s.LogURL = t.web(fmt.Sprintf("/actions/runs/%d", d.RunNumber))
		}
		dep := t.api(fmt.Sprintf("/deployments/%d", d.ID))
		b["deployment_status"] = obj{"url": fmt.Sprintf("%s/statuses/%d", dep, s.ID), "id": s.ID, "node_id": "", "state": s.State,
			"description": s.Description, "environment": d.Environment, "target_url": s.LogURL, "log_url": s.LogURL,
			"environment_url": s.EnvironmentURL, "creator": t.owner(s.Creator, "", ""), "created_at": optTime(s.CreatedAt),
			"updated_at": optTime(s.CreatedAt), "deployment_url": dep, "repository_url": t.api("")}
	case "deployment_protection_rule":
		b["environment"], b["event"] = t.str("environment"), t.str("event")
		b["deployment_callback_url"] = t.base + t.str("deployment_callback_path")
		b["pull_requests"] = []obj{}
	}
	return []message{t.event(family, "", b)}, nil
}
