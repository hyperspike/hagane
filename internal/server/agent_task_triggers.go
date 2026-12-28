package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/wake"
)

// Agent tasks' triggers (T3, 00161; docs/design/agent-tasks.md §Triggers).
// A worker follows the outbox, as the inbox's does: an issue assigned to an
// agent, a repo's chosen label added, or an agent mentioned in a comment or
// review makes a task, and unassigning or unlabelling cancels it. A pull
// request made ready gets a task for the repo's review agent (00470), and
// one with new commits too where the repo asks (00490). The store decides
// who may start one: here is only what each event asks.

var agentTaskTriggerTypes = []string{"issue.opened", "issue.assigned", "issue.unassigned", "issue.labeled", "issue.unlabeled",
	"issue_comment.created", "pull_review.submitted", "pull.opened", "pull.ready_for_review", "pull.synchronize"}

// RunAgentTaskTriggers starts and cancels tasks until ctx ends, every
// interval.
func (s *Server) RunAgentTaskTriggers(ctx context.Context, every time.Duration) {
	p := s.wake.Subscribe(wake.Events)
	for {
		if err := metrics.Run(ctx, "agent_task_triggers", s.AgentTaskTriggers); err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("agent task triggers", "err", err)
		}
		if !p.Wait(ctx, every) {
			return
		}
	}
}

// AgentTaskTriggers handles the outbox's events since the cursor, until it
// has caught up. An event is handled once: what it starts and moving the
// cursor are one statement. An enterprise whose event fails stops there,
// to be tried again; the others go on.
func (s *Server) AgentTaskTriggers(ctx context.Context) error {
	qs := s.store.Queries()
	for {
		evs, err := qs.AgentTaskEvents(ctx, db.AgentTaskEventsParams{Types: agentTaskTriggerTypes, Lim: 200})
		if err != nil {
			return err
		}
		if len(evs) == 0 {
			return nil
		}
		failed := map[uuid.UUID]bool{}
		skipped := map[uuid.UUID]int64{} // passed over, their cursor not moved yet
		var firstErr error
		for _, ev := range evs {
			if failed[ev.EnterpriseID] {
				continue
			}
			did, err := s.agentTaskTrigger(ctx, qs, ev)
			if err == nil && did {
				delete(skipped, ev.EnterpriseID)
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
			if _, err := qs.AgentTaskAdvance(ctx, db.AgentTaskAdvanceParams{Enterprise: eid, Upto: seq}); err != nil {
				return err
			}
		}
		if firstErr != nil {
			return firstErr
		}
	}
}

// agentTaskPayload is what the triggers read of an event's payload.
type agentTaskPayload struct {
	Issue *struct {
		Number    int64 `json:"number"`
		Assignees []struct {
			Login string `json:"login"`
		} `json:"assignees"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
	} `json:"issue"`
	Pull *struct {
		Number int64 `json:"number"`
		Draft  bool  `json:"draft"`
	} `json:"pull"`
	Comment *struct {
		ID           uuid.UUID `json:"id"`
		Body         string    `json:"body"`
		Confidential bool      `json:"confidential"`
	} `json:"comment"`
	Review *struct {
		ID   uuid.UUID `json:"id"`
		Body string    `json:"body"`
	} `json:"review"`
	Changes struct {
		Assignee string `json:"assignee"`
		Label    *struct {
			Name string `json:"name"`
		} `json:"label"`
	} `json:"changes"`
}

// agentTaskTrigger does what ev asks; false when it asks nothing, and the
// cursor is the caller's to move.
func (s *Server) agentTaskTrigger(ctx context.Context, qs *db.Queries, ev db.AgentTaskEventsRow) (bool, error) {
	if !slices.Contains(agentTaskTriggerTypes, ev.Type) || ev.RepoID == uuid.Nil {
		return false, nil
	}
	review := ev.Type == "pull.opened" || ev.Type == "pull.ready_for_review" || ev.Type == "pull.synchronize"
	// A review's requester is whoever named the review agent, so it needs
	// no actor: a push the ref stream saw may have none.
	if ev.ActorID == uuid.Nil && !review {
		return false, nil
	}
	var p agentTaskPayload
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		slog.Warn("agent task triggers: an event's payload", "type", ev.Type, "seq", ev.Seq, "err", err)
		return false, nil // it will never read better
	}
	if review {
		// The repo's review agent, if it has one (00470): the store
		// decides, and a draft is reviewed when it's marked ready. New
		// commits only where the repo asks (review_on_push, 00490); the
		// store checks the draft again, since a push's payload doesn't say.
		if p.Pull == nil || p.Pull.Draft {
			return false, nil
		}
		var err error
		if ev.Type == "pull.synchronize" {
			_, err = qs.AgentTaskRereview(ctx, db.AgentTaskRereviewParams{Enterprise: ev.EnterpriseID, Seq: ev.Seq, Repo: ev.RepoID,
				Actor: ev.ActorID, Pull: p.Pull.Number, At: s.now()})
		} else {
			_, err = qs.AgentTaskReview(ctx, db.AgentTaskReviewParams{Enterprise: ev.EnterpriseID, Seq: ev.Seq, Repo: ev.RepoID,
				Actor: ev.ActorID, Pull: p.Pull.Number, At: s.now()})
		}
		return true, err
	}
	arg := db.AgentTaskTriggerParams{Enterprise: ev.EnterpriseID, Seq: ev.Seq, Repo: ev.RepoID, Actor: ev.ActorID, At: s.now(),
		Assignees: []string{}, Labels: []string{}, Mentions: []string{}}
	switch {
	case p.Issue != nil:
		arg.Issue = p.Issue.Number
	case p.Pull != nil:
		arg.Issue = p.Pull.Number
	default:
		return false, nil
	}
	switch ev.Type {
	case "issue.opened":
		for _, a := range p.Issue.Assignees {
			arg.Assignees = append(arg.Assignees, a.Login)
		}
		for _, l := range p.Issue.Labels {
			arg.Labels = append(arg.Labels, l.Name)
		}
	case "issue.assigned":
		arg.Assignees = []string{p.Changes.Assignee}
	case "issue.labeled":
		if p.Changes.Label == nil {
			return false, nil
		}
		arg.Labels = []string{p.Changes.Label.Name}
	case "issue.unassigned", "issue.unlabeled":
		u := db.AgentTaskUntriggerParams{Enterprise: ev.EnterpriseID, Seq: ev.Seq, Repo: ev.RepoID, Actor: ev.ActorID,
			Issue: arg.Issue, Source: "assignment", Login: p.Changes.Assignee, At: s.now()}
		if ev.Type == "issue.unlabeled" {
			if p.Changes.Label == nil {
				return false, nil
			}
			u.Source, u.Login, u.Label = "label", "", p.Changes.Label.Name
		}
		_, err := qs.AgentTaskUntrigger(ctx, u)
		return true, err
	case "issue_comment.created":
		// A confidential comment starts nothing: its text would be the
		// task's prompt, which the task's readers see.
		if p.Comment == nil || p.Comment.Confidential {
			return false, nil
		}
		arg.Prompt, arg.SourceID = p.Comment.Body, &p.Comment.ID
	case "pull_review.submitted":
		if p.Review == nil {
			return false, nil
		}
		more, err := qs.NotifyReviewTexts(ctx, p.Review.ID)
		if err != nil {
			return false, err
		}
		arg.Prompt, arg.SourceID = strings.Join(append([]string{p.Review.Body}, more...), "\n\n"), &p.Review.ID
	}
	if arg.Prompt != "" {
		// A mention in a quote or a code block isn't one, as with the inbox.
		arg.Mentions, _ = mentioned("", arg.Prompt)
	}
	if len(arg.Assignees)+len(arg.Labels)+len(arg.Mentions) == 0 {
		return false, nil
	}
	_, err := qs.AgentTaskTrigger(ctx, arg)
	return true, err
}
