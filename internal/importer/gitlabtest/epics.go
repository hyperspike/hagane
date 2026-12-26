package gitlabtest

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Group is a group with epics, as Premium and Ultimate have them. A group
// that isn't one of these answers 403 for its epics, as the free tier does.
type Group struct {
	ID    int64
	Path  string // its whole path
	Epics []*Epic
}

// Epic is a group's epic. Its issues are by project path and iid.
type Epic struct {
	ID           int64 // 0 is made of the group's and IID
	IID          int64
	Title, Body  string
	Author       string
	Closed       bool
	Confidential bool
	Created      time.Time
	Parent       int64 // the iid of its parent epic in the group, if any
	Issues       []IssueRef
}

// IssueRef is an issue of a project, by its whole path.
type IssueRef struct {
	Project string
	IID     int64
}

func (s *Server) group(path string) *Group {
	for _, g := range s.Groups {
		if strings.EqualFold(g.Path, path) || strconv.FormatInt(g.ID, 10) == path {
			return g
		}
	}
	return nil
}

func (g *Group) epicID(e *Epic) int64 {
	if e.ID != 0 {
		return e.ID
	}
	return g.ID*1000 + e.IID
}

func (s *Server) epicJSON(g *Group, e *Epic) map[string]any {
	state, closed := "opened", any(nil)
	if e.Closed {
		state, closed = "closed", e.Created.Add(time.Hour).Format(time.RFC3339)
	}
	var parent any
	for _, p := range g.Epics {
		if e.Parent != 0 && p.IID == e.Parent {
			parent = g.epicID(p)
		}
	}
	return map[string]any{"id": g.epicID(e), "iid": e.IID, "group_id": g.ID, "parent_id": parent, "title": e.Title, "description": e.Body,
		"state": state, "author": s.account(e.Author), "confidential": e.Confidential, "created_at": e.Created.Format(time.RFC3339),
		"updated_at": e.Created.Format(time.RFC3339), "closed_at": closed,
		"web_url": s.URL + "/groups/" + g.Path + "/-/epics/" + strconv.FormatInt(e.IID, 10)}
}

// serveEpics is /groups/:id/epics and below. Called under the lock.
func (s *Server) serveEpics(w http.ResponseWriter, r *http.Request, parts []string) {
	g := s.group(parts[1])
	if g == nil {
		no(w, http.StatusForbidden, "403 Forbidden") // epics are a paid tier's
		return
	}
	// Below Planner, confidential epics are hidden, as issues are.
	visible := func(e *Epic) bool { return !e.Confidential || s.Role >= Planner }
	if len(parts) == 3 {
		out := []any{}
		for _, e := range g.Epics {
			if visible(e) {
				out = append(out, s.epicJSON(g, e))
			}
		}
		s.page(w, r, out)
		return
	}
	iid, _ := strconv.ParseInt(parts[3], 10, 64)
	var e *Epic
	for _, x := range g.Epics {
		if x.IID == iid && visible(x) {
			e = x
		}
	}
	switch {
	case e == nil:
		no(w, http.StatusNotFound, "404 Not found")
	case len(parts) == 4:
		reply(w, http.StatusOK, s.epicJSON(g, e))
	case len(parts) == 5 && parts[4] == "issues":
		out := []any{}
		for _, ref := range e.Issues {
			p := s.project(ref.Project)
			if p == nil {
				continue
			}
			for _, i := range p.Issues {
				if i.IID == ref.IID && (!i.Confidential || s.Role >= Planner) {
					out = append(out, map[string]any{"id": p.ID*1000 + i.IID, "iid": i.IID, "project_id": p.ID, "title": i.Title,
						"references": map[string]any{"full": p.FullPath + "#" + strconv.FormatInt(i.IID, 10)}})
				}
			}
		}
		s.page(w, r, out)
	default:
		no(w, http.StatusNotFound, "404 Not Found")
	}
}
