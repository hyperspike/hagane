package server

import (
	"context"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Time tracking (docs/design/everyday.md, D10, 00273): an issue's estimate
// and the time spent on it, the triagers' to set, by the API or by
// /estimate and /spend lines in a comment.

// A working day and week, as GitLab counts them: 8 hours, 5 days.
const (
	minutesPerDay  = 8 * 60
	minutesPerWeek = 5 * minutesPerDay
)

var durationPart = regexp.MustCompile(`^(\d+(?:\.\d+)?)(mo|w|d|h|m)$`)

// parseDuration reads "1w 2d 3h 30m" (and "-1h") as minutes; a month is
// four weeks. A bare number is hours.
func parseDuration(s string) (int, bool) {
	s = strings.TrimSpace(s)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimSpace(strings.TrimPrefix(s, "-"))
	if s == "" {
		return 0, false
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		s = strconv.FormatFloat(f, 'f', -1, 64) + "h"
	}
	total := 0.0
	for _, p := range strings.Fields(s) {
		m := durationPart.FindStringSubmatch(p)
		if m == nil {
			return 0, false
		}
		n, _ := strconv.ParseFloat(m[1], 64)
		switch m[2] {
		case "mo":
			n *= 4 * minutesPerWeek
		case "w":
			n *= minutesPerWeek
		case "d":
			n *= minutesPerDay
		case "h":
			n *= 60
		}
		total += n
	}
	if total < 1 || total > 10000000 {
		return 0, false
	}
	if neg {
		return -int(total + 0.5), true
	}
	return int(total + 0.5), true
}

// timeCommand is a comment's /estimate or /spend line: what, the minutes,
// and /spend's day.
type timeCommand struct {
	estimate bool
	minutes  int
	on       time.Time
}

var commandLine = regexp.MustCompile(`(?m)^/(estimate|spend)[ \t]+([^\n]+?)[ \t]*$`)

// timeCommands are a body's commands, outside fenced code.
func timeCommands(body string) []timeCommand {
	var out []timeCommand
	inFence := false
	for line := range strings.SplitSeq(body, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		m := commandLine.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if m == nil {
			continue
		}
		arg := m[2]
		c := timeCommand{estimate: m[1] == "estimate"}
		if !c.estimate {
			if f := strings.Fields(arg); len(f) > 1 {
				if d, err := time.Parse(time.DateOnly, f[len(f)-1]); err == nil {
					c.on, arg = d, strings.Join(f[:len(f)-1], " ")
				}
			}
		}
		if c.estimate && strings.TrimSpace(arg) == "0" {
			out = append(out, c)
			continue
		}
		n, ok := parseDuration(arg)
		if !ok || c.estimate && n < 0 {
			continue
		}
		c.minutes = n
		out = append(out, c)
	}
	return out
}

func (s *Server) issueTime(ctx context.Context, i db.Issue) (api.IssueTime, error) {
	out := api.IssueTime{Entries: []api.IssueTimeEntry{}}
	est, err := q(ctx).IssueEstimate(ctx, i.ID)
	if err != nil {
		return out, internalError(err)
	}
	if est > 0 {
		out.EstimateMinutes = int(est)
	}
	if out.SpentMinutes, err = q(ctx).IssueTimeSpent(ctx, i.ID); err != nil {
		return out, internalError(err)
	}
	es, err := q(ctx).IssueTimeEntries(ctx, i.ID)
	if err != nil {
		return out, internalError(err)
	}
	who := idSet{}
	for _, e := range es {
		who.add(e.PrincipalID)
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return out, internalError(err)
	}
	for _, e := range es {
		x := api.IssueTimeEntry{Id: e.ID, Minutes: int(e.Minutes), SpentOn: openapi_types.Date{Time: e.SpentOn.Time}, Note: e.Note, CreatedAt: e.CreatedAt}
		if e.PrincipalID != nil {
			x.User = refOf(by, e.PrincipalID)
		}
		if e.CommentID != nil {
			x.CommentId = *e.CommentID
		}
		out.Entries = append(out.Entries, x)
	}
	return out, nil
}

// setEstimate sets i's estimate (0 removes it), with its timeline entry.
func (s *Server) setEstimate(ctx context.Context, sc scope, i db.Issue, minutes int) error {
	was, err := q(ctx).IssueEstimate(ctx, i.ID)
	if err != nil {
		return internalError(err)
	}
	if int(was) == minutes {
		return nil
	}
	if minutes == 0 {
		err = q(ctx).ClearIssueEstimate(ctx, i.ID)
	} else {
		err = q(ctx).SetIssueEstimate(ctx, db.SetIssueEstimateParams{IssueID: i.ID, RepoID: sc.rid, Minutes: int32(minutes), At: s.now()}) // #nosec G115 -- minutes is at most 10000000, by the spec or parseDuration
	}
	if err != nil {
		return internalError(err)
	}
	return s.timeline(ctx, sc, i.ID, "estimated", map[string]any{"minutes": minutes, "from": was})
}

// addTime records time spent on i, with its timeline entry.
func (s *Server) addTime(ctx context.Context, sc scope, i db.Issue, minutes int, on time.Time, note string, comment *uuid.UUID) error {
	if on.IsZero() {
		on = s.now()
	}
	if _, err := q(ctx).AddIssueTime(ctx, db.AddIssueTimeParams{IssueID: i.ID, RepoID: sc.rid, Minutes: int32(minutes), // #nosec G115 -- minutes is within ±10000000, by the spec or parseDuration
		SpentOn: pgtype.Date{Time: on, Valid: true}, Note: note, CommentID: comment, At: s.now()}); err != nil {
		return internalError(err)
	}
	return s.timeline(ctx, sc, i.ID, "time_spent", map[string]any{"minutes": minutes, "spent_on": on.Format(time.DateOnly)})
}

// commentTime applies a new comment's /estimate and /spend lines, if its
// author triages here; others' are only text.
func (s *Server) commentTime(ctx context.Context, sc scope, i db.Issue, comment uuid.UUID, body string) error {
	if !sc.triage() || !strings.Contains(body, "/") {
		return nil
	}
	for _, c := range timeCommands(body) {
		var err error
		if c.estimate {
			err = s.setEstimate(ctx, sc, i, c.minutes)
		} else {
			err = s.addTime(ctx, sc, i, c.minutes, c.on, "", &comment)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) GetIssueTime(ctx context.Context, req api.GetIssueTimeRequestObject) (api.GetIssueTimeResponseObject, error) {
	sc := s.issueScope(ctx)
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	out, err := s.issueTime(ctx, i)
	if err != nil {
		return nil, err
	}
	return api.GetIssueTime200JSONResponse(out), nil
}

func (s *Server) SetIssueEstimate(ctx context.Context, req api.SetIssueEstimateRequestObject) (api.SetIssueEstimateResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	if err := s.setEstimate(ctx, sc, i, req.Body.Minutes); err != nil {
		return nil, err
	}
	issueAudited(ctx, i, map[string]any{"minutes": req.Body.Minutes})
	out, err := s.issueTime(ctx, i)
	if err != nil {
		return nil, err
	}
	return api.SetIssueEstimate200JSONResponse(out), nil
}

func (s *Server) AddIssueTime(ctx context.Context, req api.AddIssueTimeRequestObject) (api.AddIssueTimeResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	if req.Body.Minutes == 0 {
		return nil, invalid("minutes", "not 0")
	}
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	if err := s.addTime(ctx, sc, i, req.Body.Minutes, req.Body.SpentOn.Time, strings.TrimSpace(req.Body.Note), nil); err != nil {
		return nil, err
	}
	issueAudited(ctx, i, map[string]any{"minutes": req.Body.Minutes})
	out, err := s.issueTime(ctx, i)
	if err != nil {
		return nil, err
	}
	return api.AddIssueTime201JSONResponse(out), nil
}

func (s *Server) DeleteIssueTime(ctx context.Context, req api.DeleteIssueTimeRequestObject) (api.DeleteIssueTimeResponseObject, error) {
	sc := s.issueScope(ctx)
	if err := sc.writable(); err != nil {
		return nil, err
	}
	i, err := s.getIssue(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	n, err := q(ctx).DeleteIssueTime(ctx, db.DeleteIssueTimeParams{ID: req.Id, IssueID: i.ID})
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, problem(http.StatusNotFound, "not_found", "The issue has no such time entry.")
	}
	issueAudited(ctx, i, map[string]any{"entry": req.Id})
	return api.DeleteIssueTime204Response{}, nil
}

// milestonesTime adds their issues' estimates and time spent to ms.
func milestonesTime(ctx context.Context, ms []api.Milestone) error {
	if len(ms) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, len(ms))
	for i, m := range ms {
		ids[i] = m.Id
	}
	rows, err := q(ctx).MilestonesTime(ctx, ids)
	if err != nil {
		return internalError(err)
	}
	by := map[uuid.UUID]db.MilestonesTimeRow{}
	for _, r := range rows {
		by[r.MilestoneID] = r
	}
	for i := range ms {
		ms[i].EstimateMinutes, ms[i].SpentMinutes = by[ms[i].Id].Estimate, by[ms[i].Id].Spent
	}
	return nil
}
