package gitlabtest

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// sees is whether the token may read an item: a confidential issue only
// from Planner up.
func (s *Server) sees(i *Item) bool { return !i.Confidential || s.Role >= Planner }

func (i *Item) id(p *Project) int64 {
	if i.ID != 0 {
		return i.ID
	}
	return p.ID*1000 + i.IID
}

func (i *Item) state() string {
	if i.State == "" {
		return "opened"
	}
	return i.State
}

func (s *Server) item(p *Project, i *Item, merge bool) map[string]any {
	var ms any
	for _, m := range p.Milestones {
		if i.Milestone != "" && m.Title == i.Milestone {
			ms = milestone(p, m)
		}
	}
	notes := 0
	for _, n := range i.Notes {
		if !n.System && (!n.Internal || s.Role >= Planner) {
			notes++
		}
	}
	labels := i.Labels
	if labels == nil {
		labels = []string{}
	}
	ref := "#"
	if merge {
		ref = "!"
	}
	out := map[string]any{"id": i.id(p), "iid": i.IID, "project_id": p.ID, "title": i.Title, "description": i.Body, "state": i.state(),
		"author": s.account(i.Author), "closed_by": nil, "closed_at": nil, "assignees": s.accounts(i.Assignees), "labels": labels, "milestone": ms,
		"discussion_locked": i.Locked, "user_notes_count": notes, "created_at": i.Created, "updated_at": i.Updated,
		"web_url":    fmt.Sprintf("%s/%s/-/%s/%d", s.URL, p.FullPath, map[bool]string{false: "issues", true: "merge_requests"}[merge], i.IID),
		"references": map[string]any{"short": ref + strconv.FormatInt(i.IID, 10), "full": p.FullPath + ref + strconv.FormatInt(i.IID, 10)}}
	if i.state() == "closed" {
		out["closed_at"], out["closed_by"] = i.Updated, s.account(i.ClosedBy)
	}
	if !merge {
		out["confidential"] = i.Confidential
		return out
	}
	from := p.ID
	if i.From != 0 {
		from = i.From
	}
	out["draft"], out["work_in_progress"] = i.Draft, i.Draft
	out["source_branch"], out["target_branch"] = i.Source, i.Target
	out["source_project_id"], out["target_project_id"] = from, p.ID
	out["reviewers"] = s.accounts(i.Reviewers)
	out["sha"], out["merge_commit_sha"], out["squash_commit_sha"] = i.SHA, nil, nil
	out["merged_at"], out["merge_user"], out["merged_by"] = nil, nil, nil
	if i.state() == "merged" {
		out["merged_at"], out["merge_user"], out["merged_by"] = i.Updated, s.account(i.MergedBy), s.account(i.MergedBy)
		if i.MergeSHA != "" {
			out["merge_commit_sha"] = i.MergeSHA
		}
	}
	out["diff_refs"] = map[string]any{"base_sha": i.Base, "head_sha": i.SHA, "start_sha": i.Base}
	return out
}

// items serves a project's issues or merge requests: the listing, one, and
// what hangs off one.
func (s *Server) items(w http.ResponseWriter, r *http.Request, p *Project, merge bool, rest []string) {
	if (!merge && p.NoIssues) || (merge && (p.NoMerges || s.Role < Reporter && p.Visibility != "public" && p.Visibility != "internal")) {
		no(w, http.StatusForbidden, "403 Forbidden")
		return
	}
	all := p.Issues
	if merge {
		all = p.Merges
	}
	if len(rest) == 0 {
		out := []any{}
		for _, i := range all {
			if s.sees(i) {
				out = append(out, s.item(p, i, merge))
			}
		}
		s.page(w, r, out)
		return
	}
	var i *Item
	for _, x := range all {
		if strconv.FormatInt(x.IID, 10) == rest[0] && s.sees(x) {
			i = x
		}
	}
	if i == nil {
		no(w, http.StatusNotFound, "404 Not found")
		return
	}
	switch strings.Join(rest[1:], "/") {
	case "":
		reply(w, http.StatusOK, s.item(p, i, merge))
	case "discussions":
		s.page(w, r, s.discussions(p, i, merge))
	case "approvals":
		if !merge {
			no(w, http.StatusNotFound, "404 Not found")
			return
		}
		by := []any{}
		for _, a := range i.Approvers {
			by = append(by, map[string]any{"user": s.account(a), "approved_at": i.Updated})
		}
		reply(w, http.StatusOK, map[string]any{"id": i.id(p), "iid": i.IID, "approved": len(by) > 0, "approved_by": by})
	case "award_emoji":
		out := []any{}
		kind := "Issue"
		if merge {
			kind = "MergeRequest"
		}
		for k, a := range i.Awards {
			out = append(out, map[string]any{"id": i.id(p)*100 + int64(k) + 1, "name": a.Name, "user": s.account(a.By), "created_at": i.Created,
				"updated_at": i.Created, "awardable_id": i.id(p), "awardable_type": kind})
		}
		s.page(w, r, out)
	case "resource_state_events", "resource_label_events", "resource_milestone_events":
		s.page(w, r, s.events(p, i, strings.TrimSuffix(strings.TrimPrefix(rest[1], "resource_"), "_events")))
	default:
		no(w, http.StatusNotFound, "404 Not Found")
	}
}

// discussions puts each note in one of its own, or a Reply in the one
// before. Internal notes are hidden below Planner.
func (s *Server) discussions(p *Project, i *Item, merge bool) []any {
	var ds []map[string]any
	head := false // whether the discussion is internal, as its replies are
	for k, n := range i.Notes {
		if !n.Reply {
			head = n.Internal
		}
		n.Internal = n.Internal || n.Reply && head
		if n.Internal && s.Role < Planner {
			continue
		}
		id := n.ID
		if id == 0 {
			id = i.id(p)*100 + int64(k) + 1
		}
		x := map[string]any{"id": id, "type": nil, "body": n.Body, "author": s.account(n.Author), "created_at": n.At, "updated_at": n.At, "system": n.System,
			"internal": n.Internal, "confidential": n.Internal, "noteable_iid": i.IID, "resolvable": false, "resolved": false, "resolved_by": nil, "resolved_at": nil}
		if merge {
			x["noteable_type"] = "MergeRequest"
		} else {
			x["noteable_type"] = "Issue"
		}
		if n.Path != "" {
			var old, nw any = nil, n.Line
			if n.Left {
				old, nw = n.Line, nil
			}
			x["type"], x["resolvable"] = "DiffNote", true
			x["position"] = map[string]any{"base_sha": i.Base, "start_sha": i.Base, "head_sha": i.SHA, "old_path": n.Path, "new_path": n.Path,
				"position_type": "text", "old_line": old, "new_line": nw}
		}
		if n.Reply && len(ds) > 0 {
			d := ds[len(ds)-1]
			d["notes"] = append(d["notes"].([]any), x)
			d["individual_note"] = false
			if x["type"] == nil {
				x["type"] = "DiscussionNote"
			}
			continue
		}
		ds = append(ds, map[string]any{"id": fmt.Sprintf("%040x", id), "individual_note": n.Path == "", "notes": []any{x}})
	}
	out := []any{}
	for _, d := range ds {
		out = append(out, d)
	}
	return out
}

func (s *Server) events(p *Project, i *Item, kind string) []any {
	out := []any{}
	resource := "Issue"
	if p.Merges != nil && slices.Contains(p.Merges, i) {
		resource = "MergeRequest"
	}
	for k, e := range i.Events {
		if e.Kind != kind {
			continue
		}
		x := map[string]any{"id": i.id(p)*100 + int64(k) + 1, "user": s.account(e.By), "created_at": e.At.UTC().Format(time.RFC3339Nano),
			"resource_type": resource, "resource_id": i.id(p)}
		switch kind {
		case "state":
			x["state"], x["source_commit"], x["source_merge_request_id"] = e.State, nil, nil
			if e.Commit != "" {
				x["source_commit"] = e.Commit
			}
			if e.Merge != 0 {
				x["source_merge_request_id"] = e.Merge
			}
		case "label":
			x["action"], x["label"] = e.Action, nil
			for _, l := range p.Labels {
				if l.Name == e.Label {
					x["label"] = map[string]any{"id": l.ID, "name": l.Name, "color": l.Color, "description": l.Description}
				}
			}
		case "milestone":
			x["action"], x["milestone"] = e.Action, nil
			for _, m := range p.Milestones {
				if m.Title == e.Milestone {
					x["milestone"] = milestone(p, m)
				}
			}
		}
		out = append(out, x)
	}
	return out
}
