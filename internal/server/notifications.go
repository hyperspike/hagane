package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/metrics"
	mdrefs "github.com/hyperspike/hagane/internal/refs"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/wake"
)

// The inbox (00103, docs/design/collaboration.md §3). A worker follows the
// outbox; for each event people should know of it says whom the text
// names and what else to consider, and hagane_notify works out who is told.

// notifyRule is whom an event type tells, besides those its text mentions:
// the assignees and reviewers of a thread just opened, and everyone who
// takes part in it or follows it. An edit tells only whom it newly names.
type notifyRule struct{ opened, everyone bool }

var notifyRules = map[string]notifyRule{
	"issue.opened":                {opened: true, everyone: true},
	"pull.opened":                 {opened: true, everyone: true},
	"issue.closed":                {everyone: true},
	"issue.reopened":              {everyone: true},
	"pull.closed":                 {everyone: true},
	"pull.reopened":               {everyone: true},
	"pull.merged":                 {everyone: true},
	"issue_comment.created":       {everyone: true},
	"pull_review.submitted":       {everyone: true},
	"pull_review_comment.created": {everyone: true},
	// A parent whose last open sub-issue closed (planning.md §1).
	"issue.sub_issues_completed": {everyone: true},
	"issue.edited":               {},
	"pull.edited":                {},
	"issue_comment.edited":       {},
	"pull_review_comment.edited": {},
	"issue.assigned":             {},
	"pull.review_requested":      {},
	// An emergency override on the thread (emergency-override.md §6): its
	// org's owners are told as if mentioned, and the thread's people.
	"override.started": {everyone: true},
}

func notifyTypes() []string {
	out := make([]string, 0, len(notifyRules))
	for t := range notifyRules {
		out = append(out, t)
	}
	slices.Sort(out)
	return out
}

// RunNotifications fills inboxes until ctx ends, every interval.
func (s *Server) RunNotifications(ctx context.Context, every time.Duration) {
	p := s.wake.Subscribe(wake.Events)
	for {
		if err := metrics.Run(ctx, "notifications", s.Notifications); err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("notifications", "err", err)
		}
		if !p.Wait(ctx, every) {
			return
		}
	}
}

// Notifications handles the outbox's events since the cursor, until it has
// caught up. An event is handled once: telling people and moving the
// cursor are one statement. An enterprise whose event fails stops there, to
// be tried again; the others go on.
func (s *Server) Notifications(ctx context.Context) error {
	qs, types := s.store.Queries(), notifyTypes()
	for {
		evs, err := qs.NotifyEvents(ctx, db.NotifyEventsParams{Types: types, Lim: 200})
		if err != nil {
			return err
		}
		if len(evs) == 0 {
			// Then chat's messages (CH4), which write no events.
			return s.chatNotifications(ctx, qs)
		}
		failed := map[uuid.UUID]bool{}
		skipped := map[uuid.UUID]int64{} // passed over, their cursor not moved yet
		var firstErr error
		for _, ev := range evs {
			if failed[ev.EnterpriseID] {
				continue
			}
			arg, ok, err := s.notification(ctx, qs, ev)
			if err == nil && ok {
				delete(skipped, ev.EnterpriseID)
				_, err = qs.Notify(ctx, arg)
			} else if err == nil {
				skipped[ev.EnterpriseID] = ev.Seq
			}
			if err != nil {
				failed[ev.EnterpriseID] = true
				if firstErr == nil {
					firstErr = fmt.Errorf("event %d (%s): %w", ev.Seq, ev.Type, err)
				}
			}
		}
		for eid, seq := range skipped {
			if _, err := qs.NotifyAdvance(ctx, db.NotifyAdvanceParams{Enterprise: eid, Upto: seq}); err != nil {
				return err
			}
		}
		if firstErr != nil {
			return firstErr
		}
	}
}

// notifyPayload is what the notifier reads of an event's payload.
type notifyPayload struct {
	Issue *struct {
		Number int64  `json:"number"`
		Body   string `json:"body"`
	} `json:"issue"`
	Pull *struct {
		Number int64 `json:"number"`
		Issue  struct {
			Body string `json:"body"`
		} `json:"issue"`
	} `json:"pull"`
	Comment *struct {
		ID   uuid.UUID `json:"id"`
		Body string    `json:"body"`
	} `json:"comment"`
	Review *struct {
		ID   uuid.UUID `json:"id"`
		Body string    `json:"body"`
	} `json:"review"`
	Reviewer string `json:"reviewer"`
	Team     string `json:"team"`
	Changes  struct {
		Assignee string `json:"assignee"`
		Body     *struct {
			From string `json:"from"`
		} `json:"body"`
	} `json:"changes"`
}

// notification is what to tell of ev; false when there is nothing.
func (s *Server) notification(ctx context.Context, qs *db.Queries, ev db.NotifyEventsRow) (db.NotifyParams, bool, error) {
	var none db.NotifyParams
	rule, ok := notifyRules[ev.Type]
	if !ok || ev.RepoID == uuid.Nil {
		return none, false, nil
	}
	var p notifyPayload
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		slog.Warn("notifications: an event's payload", "type", ev.Type, "seq", ev.Seq, "err", err)
		return none, false, nil // it will never read better
	}
	arg := db.NotifyParams{Enterprise: ev.EnterpriseID, Seq: ev.Seq, RepoID: ev.RepoID, Type: ev.Type,
		Reviewer: p.Reviewer, ReviewTeam: p.Team, Assignee: p.Changes.Assignee, Opened: rule.opened, Everyone: rule.everyone, At: ev.At}
	if ev.ActorID != uuid.Nil {
		arg.Actor = &ev.ActorID
	}
	var texts []string
	switch {
	case p.Issue != nil:
		arg.Number = p.Issue.Number
	case p.Pull != nil:
		arg.Number = p.Pull.Number
	default:
		return none, false, nil
	}
	switch ev.Type {
	case "issue.opened", "issue.edited":
		texts = []string{p.Issue.Body}
	case "pull.opened", "pull.edited":
		texts = []string{p.Pull.Issue.Body}
	case "issue_comment.created", "issue_comment.edited", "pull_review_comment.created", "pull_review_comment.edited":
		if p.Comment == nil {
			return none, false, nil
		}
		texts = []string{p.Comment.Body}
		arg.Part, arg.PartID = "comment", &p.Comment.ID
		if strings.HasPrefix(ev.Type, "pull_review_comment.") {
			arg.Part = "line"
		}
	case "pull_review.submitted":
		if p.Review == nil {
			return none, false, nil
		}
		arg.Part, arg.PartID = "review", &p.Review.ID
		more, err := qs.NotifyReviewTexts(ctx, p.Review.ID)
		if err != nil {
			return none, false, err
		}
		texts = append([]string{p.Review.Body}, more...)
	}
	old := ""
	if strings.HasSuffix(ev.Type, ".edited") {
		if p.Changes.Body == nil {
			return none, false, nil // the title or the milestone, say
		}
		old = p.Changes.Body.From
	}
	arg.People, arg.Teams = mentioned(old, texts...)
	if ev.Type == "override.started" {
		owners, err := qs.OrgOwnerLogins(ctx, ev.RepoID)
		if err != nil {
			return none, false, err
		}
		for _, o := range owners {
			arg.People = append(arg.People, strings.ToLower(o))
		}
	}
	if !rule.opened && !rule.everyone && len(arg.People)+len(arg.Teams) == 0 && arg.Assignee+arg.Reviewer+arg.ReviewTeam == "" {
		return none, false, nil
	}
	return arg, true, nil
}

// mentioned are the logins, and the teams as org/slug, that texts name and
// old doesn't, in lower case: at most MaxMentions between them.
func mentioned(old string, texts ...string) (people, teams []string) {
	seen := map[string]bool{}
	name := func(m mdrefs.Mention) string {
		if m.Team != "" {
			return strings.ToLower(m.Login + "/" + m.Team)
		}
		return strings.ToLower(m.Login)
	}
	for _, m := range mdrefs.Markdown(old, "").Mentions {
		seen[name(m)] = true
	}
	people, teams = []string{}, []string{}
	for _, t := range texts {
		for _, m := range mdrefs.Markdown(t, "").Mentions {
			n := name(m)
			if seen[n] || len(people)+len(teams) >= mdrefs.MaxMentions {
				continue
			}
			seen[n] = true
			if m.Team != "" {
				teams = append(teams, n)
			} else {
				people = append(people, n)
			}
		}
	}
	return people, teams
}

// --- the inbox ---

var notificationStates = map[api.ListNotificationsParamsState][]string{
	"": {"unread", "read"}, api.ListInbox: {"unread", "read"}, api.ListUnread: {"unread"}, api.ListDone: {"done"}}

func (s *Server) ListNotifications(ctx context.Context, req api.ListNotificationsRequestObject) (api.ListNotificationsResponseObject, error) {
	lim := limitOr(req.Params.Limit)
	if req.Params.Route != "" && !req.Params.Route.Valid() {
		return nil, invalid("route", "chat, or none")
	}
	arg := db.ListNotificationsParams{States: notificationStates[req.Params.State], Lim: int32(lim + 1), ChatRoute: req.Params.Route == api.ListNotificationsParamsRouteRouteChat} // #nosec G115 -- lim is at most 100, the limit parameter's maximum
	if arg.States == nil {
		return nil, invalid("state", "inbox, unread or done")
	}
	if req.Params.Cursor != "" {
		at, id, err := decodeNotificationCursor(req.Params.Cursor)
		if err != nil {
			return nil, err
		}
		arg.BeforeAt, arg.BeforeID = &at, &id
	}
	rows, err := q(ctx).ListNotifications(ctx, arg)
	if err != nil {
		return nil, internalError(err)
	}
	page := api.NotificationPage{Items: []api.Notification{}}
	if len(rows) > lim {
		rows = rows[:lim]
		last := rows[lim-1]
		page.NextCursor = encodeCursor(strconv.FormatInt(last.UpdatedAt.UnixMicro(), 10) + "|" + last.Subject.String())
	}
	actors := idSet{}
	for _, r := range rows {
		actors.add(r.ActorID)
	}
	who, err := refs(ctx, actors.list())
	if err != nil {
		return nil, internalError(err)
	}
	for _, r := range rows {
		n := api.Notification{Id: r.Subject, Subject: api.SubjectIssue, Reason: api.NotificationReason(r.Reason),
			State: api.NotificationState(r.State), Event: r.Event, Actor: refOf(who, r.ActorID), UpdatedAt: r.UpdatedAt}
		switch {
		case r.ConversationID != nil:
			// A channel or direct conversation (CH4).
			n.Subject, n.ConversationKind = api.SubjectConversation, api.NotificationConversationKind(r.ConversationKind)
			n.ConversationName, n.Org = r.ConversationName, r.ConversationOrg
		case r.AccessKind != "":
			// Access you were given (00231).
			n.Subject, n.AccessKind, n.AccessName = api.SubjectAccess, api.NotificationAccessKind(r.AccessKind), r.AccessName
		case r.ReleaseTag != "":
			// A release of a repo you watch (00268).
			n.Subject, n.ReleaseTag, n.Repository, n.Title = api.SubjectRelease, r.ReleaseTag, r.ReleaseRepo, r.ReleaseTitle
		case r.AdvisoryGhsaID != "":
			// A security advisory you're an insider of (00340).
			n.Subject, n.AdvisoryGhsaId, n.Repository, n.Title = api.SubjectAdvisory, r.AdvisoryGhsaID, r.AdvisoryRepo, r.AdvisorySummary
			n.AdvisoryState = api.AdvisoryState(r.AdvisoryState)
		default:
			n.Repository, n.Number, n.Title = r.Owner+"/"+r.Repo, r.Number, r.Title
			n.PullRequest, n.IssueState, n.Merged, n.Draft = r.Kind == "pull", api.IssueState(r.IssueState), r.Merged, r.Draft
		}
		if r.StateReason != nil {
			n.StateReason = api.StateReason(*r.StateReason)
		}
		if r.PartID != nil {
			switch r.Part {
			case "comment":
				n.CommentId = *r.PartID
			case "review":
				n.ReviewId = *r.PartID
			case "line":
				n.ReviewCommentId = *r.PartID
			case "chat":
				n.MessageId = *r.PartID
			}
		}
		page.Items = append(page.Items, n)
	}
	return api.ListNotifications200JSONResponse(page), nil
}

func decodeNotificationCursor(c string) (time.Time, uuid.UUID, error) {
	bad := problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
	k, err := decodeCursor(c)
	if err != nil {
		return time.Time{}, uuid.Nil, bad
	}
	us, id, _ := strings.Cut(k, "|")
	n, err1 := strconv.ParseInt(us, 10, 64)
	u, err2 := uuid.Parse(id)
	if err1 != nil || err2 != nil {
		return time.Time{}, uuid.Nil, bad
	}
	return time.UnixMicro(n).UTC(), u, nil
}

// maxUnread is as far as the badge counts.
const maxUnread = 99

func (s *Server) CountNotifications(ctx context.Context, req api.CountNotificationsRequestObject) (api.CountNotificationsResponseObject, error) {
	if req.Params.Route != "" && !req.Params.Route.Valid() {
		return nil, invalid("route", "chat, or none")
	}
	n, err := q(ctx).CountUnread(ctx, db.CountUnreadParams{Lim: maxUnread + 1, ChatRoute: req.Params.Route == api.CountNotificationsParamsRouteRouteChat})
	if err != nil {
		return nil, internalError(err)
	}
	return api.CountNotifications200JSONResponse{Unread: int(min(n, maxUnread)), More: n > maxUnread}, nil
}

func (s *Server) MarkNotification(ctx context.Context, req api.MarkNotificationRequestObject) (api.MarkNotificationResponseObject, error) {
	n, err := q(ctx).MarkNotification(ctx, db.MarkNotificationParams{Subject: req.NotificationId, State: string(req.Body.State), Upto: req.Body.Seen})
	if err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "notification:"+req.NotificationId.String(), map[string]any{"state": req.Body.State, "marked": n}
	return api.MarkNotification200JSONResponse{Marked: n}, nil
}

func (s *Server) MarkNotifications(ctx context.Context, req api.MarkNotificationsRequestObject) (api.MarkNotificationsResponseObject, error) {
	from := []string{"unread"}
	if req.Body.State == api.MarkDone {
		from = append(from, "read")
	}
	n, err := q(ctx).MarkNotifications(ctx, db.MarkNotificationsParams{State: string(req.Body.State), States: from, Upto: req.Body.Seen})
	if err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "principal:"+principalFrom(ctx).ID, map[string]any{"state": req.Body.State, "marked": n}
	return api.MarkNotifications200JSONResponse{Marked: n}, nil
}

// --- subscriptions ---

// subscriber refuses those who can't subscribe: bots and agents are told
// only what names them.
func subscriber(ctx context.Context) error {
	p := principalFrom(ctx)
	if p == nil {
		return problem(http.StatusUnauthorized, "unauthenticated", "Sign in.")
	}
	if p.Kind != "user" {
		return problem(http.StatusForbidden, "forbidden", "Only users subscribe.")
	}
	return nil
}

func repoSubscription(ctx context.Context, rid uuid.UUID) (api.RepoSubscription, error) {
	l, err := q(ctx).RepoSubscription(ctx, rid)
	if err != nil {
		return api.RepoSubscription{}, internalError(err)
	}
	if l == "" {
		l = string(api.RepoParticipating)
	}
	return api.RepoSubscription{Level: api.RepoSubscriptionLevel(l)}, nil
}

func (s *Server) GetRepoSubscription(ctx context.Context, _ api.GetRepoSubscriptionRequestObject) (api.GetRepoSubscriptionResponseObject, error) {
	if err := subscriber(ctx); err != nil {
		return nil, err
	}
	out, err := repoSubscription(ctx, s.issueScope(ctx).rid)
	if err != nil {
		return nil, err
	}
	return api.GetRepoSubscription200JSONResponse(out), nil
}

func (s *Server) SetRepoSubscription(ctx context.Context, req api.SetRepoSubscriptionRequestObject) (api.SetRepoSubscriptionResponseObject, error) {
	if err := subscriber(ctx); err != nil {
		return nil, err
	}
	rid, err := s.issueScope(ctx).rid, error(nil)
	switch req.Body.Level {
	case api.RepoParticipating:
		err = q(ctx).ClearRepoSubscription(ctx, rid)
	case api.RepoWatching, api.RepoReleases, api.RepoIgnored:
		err = q(ctx).SetRepoSubscription(ctx, db.SetRepoSubscriptionParams{RepoID: rid, Level: string(req.Body.Level), At: s.now()})
	default:
		return nil, invalid("level", "participating, watching, releases or ignored")
	}
	if err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "repo:"+rid.String(), map[string]any{"level": req.Body.Level}
	return api.SetRepoSubscription200JSONResponse{Level: req.Body.Level}, nil
}

func issueSubscription(ctx context.Context, id uuid.UUID) (api.IssueSubscriptionState, error) {
	r, err := q(ctx).IssueSubscription(ctx, id)
	if err != nil {
		return api.IssueSubscriptionState{}, internalError(err)
	}
	if r.Level == "" {
		r.Level = string(api.ThreadStateDefault)
	}
	out := api.IssueSubscriptionState{Level: api.IssueSubscriptionStateLevel(r.Level), Notification: api.NotificationState(r.Notification)}
	if r.Notification != "" {
		out.NotifiedAt = r.NotifiedAt
	}
	return out, nil
}

func (s *Server) GetIssueSubscription(ctx context.Context, req api.GetIssueSubscriptionRequestObject) (api.GetIssueSubscriptionResponseObject, error) {
	if err := subscriber(ctx); err != nil {
		return nil, err
	}
	i, err := s.getIssue(ctx, s.issueScope(ctx), req.Number)
	if err != nil {
		return nil, err
	}
	out, err := issueSubscription(ctx, i.ID)
	if err != nil {
		return nil, err
	}
	return api.GetIssueSubscription200JSONResponse(out), nil
}

func (s *Server) SetIssueSubscription(ctx context.Context, req api.SetIssueSubscriptionRequestObject) (api.SetIssueSubscriptionResponseObject, error) {
	if err := subscriber(ctx); err != nil {
		return nil, err
	}
	i, err := s.getIssue(ctx, s.issueScope(ctx), req.Number)
	if err != nil {
		return nil, err
	}
	switch req.Body.Level {
	case api.ThreadDefault:
		err = q(ctx).ClearIssueSubscription(ctx, i.ID)
	case api.ThreadSubscribed, api.ThreadMuted:
		err = q(ctx).SetIssueSubscription(ctx, db.SetIssueSubscriptionParams{IssueID: i.ID, Level: string(req.Body.Level), At: s.now()})
	default:
		return nil, invalid("level", "default, subscribed or muted")
	}
	if err != nil {
		return nil, internalError(err)
	}
	out, err := issueSubscription(ctx, i.ID)
	if err != nil {
		return nil, err
	}
	issueAudited(ctx, i, map[string]any{"level": req.Body.Level})
	return api.SetIssueSubscription200JSONResponse(out), nil
}

// ListMentionable completes a mention. Anyone outside the repo's
// enterprise, or not signed in, gets nothing.
func (s *Server) ListMentionable(ctx context.Context, req api.ListMentionableRequestObject) (api.ListMentionableResponseObject, error) {
	out := api.MentionableList{Items: []api.Mentionable{}}
	if principalFrom(ctx) == nil {
		return api.ListMentionable200JSONResponse(out), nil
	}
	rows, err := q(ctx).Mentionable(ctx, db.MentionableParams{RepoID: s.issueScope(ctx).rid, Term: req.Params.Q, Lim: 8})
	if err != nil {
		return nil, internalError(err)
	}
	for _, r := range rows {
		out.Items = append(out.Items, api.Mentionable{Login: r.Login, Name: r.Name, Kind: api.MentionableKind(r.Kind)})
	}
	return api.ListMentionable200JSONResponse(out), nil
}
