package github

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
)

// Pull requests' own parts, and timelines, over GraphQL: REST gives reviews
// a pull request at a time, and never says which threads are resolved.

const (
	// MaxPulls is the most Pulls takes at once, and MaxTimelines Timelines.
	// GitHub counts a query's cost by the lists it could follow: about 6
	// points for the one and 1 for the other, of 5,000 an hour.
	MaxPulls     = 20
	MaxTimelines = 50
)

const (
	actorFields = `{ __typename login url ... on User { databaseId } ... on Bot { databaseId } ... on Mannequin { databaseId } ... on Organization { databaseId } }`
	// The same of a union, which has no fields of its own.
	someoneFields = `{ __typename ... on User { databaseId login url } ... on Bot { databaseId login url } ... on Mannequin { databaseId login url } ... on Organization { databaseId login url } }`
	// A team may be asked too, but its name takes a permission we don't ask for.
	reviewerFields = `{ __typename ... on User { databaseId login url } ... on Bot { databaseId login url } ... on Mannequin { databaseId login url } }`
	pageFields     = `totalCount pageInfo { hasNextPage endCursor }`
	reviewFields   = pageFields + ` nodes { id state body submittedAt createdAt updatedAt author ` + actorFields + ` commit { oid } reactions { totalCount } }`
	lineFields     = pageFields + ` nodes { id state body createdAt updatedAt author ` + actorFields + ` commit { oid } originalCommit { oid } pullRequestReview { id } reactions { totalCount } }`
	threadFields   = pageFields + ` nodes { id path line startLine originalLine originalStartLine diffSide startDiffSide isResolved isOutdated subjectType
		resolvedBy { databaseId login url } first: comments(first: 1) { nodes { diffHunk } } comments(first: 20) { ` + lineFields + ` } }`
	pullFields = `id isDraft mergedAt mergedBy ` + actorFields + ` mergeCommit { oid } headRefName headRefOid baseRefName baseRefOid isCrossRepository
		headRepository { nameWithOwner } reviewRequests(first: 50) { nodes { requestedReviewer ` + reviewerFields + ` } }
		reviews(first: 25) { ` + reviewFields + ` } reviewThreads(first: 25) { ` + threadFields + ` }
		dismissals: timelineItems(first: 50, itemTypes: [REVIEW_DISMISSED_EVENT]) { nodes { ... on ReviewDismissedEvent { createdAt actor ` + actorFields + ` dismissalMessage previousReviewState review { id } } } }`

	issueKinds = `CLOSED_EVENT, REOPENED_EVENT, LABELED_EVENT, UNLABELED_EVENT, RENAMED_TITLE_EVENT, ASSIGNED_EVENT, UNASSIGNED_EVENT, MILESTONED_EVENT, DEMILESTONED_EVENT, LOCKED_EVENT, UNLOCKED_EVENT`
	pullKinds  = issueKinds + `, BASE_REF_CHANGED_EVENT, READY_FOR_REVIEW_EVENT, CONVERT_TO_DRAFT_EVENT, REVIEW_REQUESTED_EVENT, REVIEW_REQUEST_REMOVED_EVENT, REVIEW_DISMISSED_EVENT`
	inIssues   = pageFields + ` nodes { __typename
		... on ClosedEvent { createdAt actor ` + actorFields + ` stateReason closer { __typename ... on PullRequest { number repository { nameWithOwner } } ... on Commit { oid repository { nameWithOwner } } } }
		... on ReopenedEvent { createdAt actor ` + actorFields + ` }
		... on LabeledEvent { createdAt actor ` + actorFields + ` label { name color } }
		... on UnlabeledEvent { createdAt actor ` + actorFields + ` label { name color } }
		... on RenamedTitleEvent { createdAt actor ` + actorFields + ` previousTitle currentTitle }
		... on AssignedEvent { createdAt actor ` + actorFields + ` assignee ` + someoneFields + ` }
		... on UnassignedEvent { createdAt actor ` + actorFields + ` assignee ` + someoneFields + ` }
		... on MilestonedEvent { createdAt actor ` + actorFields + ` milestoneTitle }
		... on DemilestonedEvent { createdAt actor ` + actorFields + ` milestoneTitle }
		... on LockedEvent { createdAt actor ` + actorFields + ` lockReason }
		... on UnlockedEvent { createdAt actor ` + actorFields + ` }`
	inPulls = inIssues + `
		... on BaseRefChangedEvent { createdAt actor ` + actorFields + ` previousRefName currentRefName }
		... on ReadyForReviewEvent { createdAt actor ` + actorFields + ` }
		... on ConvertToDraftEvent { createdAt actor ` + actorFields + ` }
		... on ReviewRequestedEvent { createdAt actor ` + actorFields + ` requestedReviewer ` + reviewerFields + ` }
		... on ReviewRequestRemovedEvent { createdAt actor ` + actorFields + ` requestedReviewer ` + reviewerFields + ` }
		... on ReviewDismissedEvent { createdAt actor ` + actorFields + ` dismissalMessage review { id } }`
)

type gqlActor struct {
	Type  string `json:"__typename"`
	ID    int64  `json:"databaseId"`
	Login string `json:"login"`
	URL   string `json:"url"`
}

func (a *gqlActor) account() Account {
	if a == nil {
		return Account{}
	}
	login := a.Login
	if a.Type == "Bot" && !strings.HasSuffix(login, "[bot]") { // as REST has it
		login += "[bot]"
	}
	return Account{ID: a.ID, Login: login, URL: a.URL}
}

type pageInfo struct {
	More bool   `json:"hasNextPage"`
	End  string `json:"endCursor"`
}

type list[T any] struct {
	Total int      `json:"totalCount"`
	Info  pageInfo `json:"pageInfo"`
	Nodes []T      `json:"nodes"`
}

type oid struct {
	OID string `json:"oid"`
}

func (o *oid) String() string {
	if o == nil {
		return ""
	}
	return o.OID
}

type gqlReview struct {
	ID        string         `json:"id"`
	State     string         `json:"state"`
	Body      string         `json:"body"`
	Submitted *time.Time     `json:"submittedAt"`
	Created   time.Time      `json:"createdAt"`
	Updated   time.Time      `json:"updatedAt"`
	Author    *gqlActor      `json:"author"`
	Commit    *oid           `json:"commit"`
	Reactions list[struct{}] `json:"reactions"`
}

type gqlLine struct {
	ID       string    `json:"id"`
	State    string    `json:"state"`
	Body     string    `json:"body"`
	Created  time.Time `json:"createdAt"`
	Updated  time.Time `json:"updatedAt"`
	Author   *gqlActor `json:"author"`
	Commit   *oid      `json:"commit"`
	Original *oid      `json:"originalCommit"`
	Review   *struct {
		ID string `json:"id"`
	} `json:"pullRequestReview"`
	Reactions list[struct{}] `json:"reactions"`
}

type gqlThread struct {
	ID            string    `json:"id"`
	Path          string    `json:"path"`
	Line          int       `json:"line"`
	Start         int       `json:"startLine"`
	OriginalLine  int       `json:"originalLine"`
	OriginalStart int       `json:"originalStartLine"`
	Side          string    `json:"diffSide"`
	StartSide     string    `json:"startDiffSide"`
	Resolved      bool      `json:"isResolved"`
	Outdated      bool      `json:"isOutdated"`
	Subject       string    `json:"subjectType"`
	ResolvedBy    *gqlActor `json:"resolvedBy"`
	First         list[struct {
		Hunk string `json:"diffHunk"`
	}] `json:"first"`
	Comments list[gqlLine] `json:"comments"`
}

type gqlPull struct {
	ID          string     `json:"id"`
	Draft       bool       `json:"isDraft"`
	MergedAt    *time.Time `json:"mergedAt"`
	MergedBy    *gqlActor  `json:"mergedBy"`
	MergeCommit *oid       `json:"mergeCommit"`
	HeadRef     string     `json:"headRefName"`
	HeadSHA     string     `json:"headRefOid"`
	BaseRef     string     `json:"baseRefName"`
	BaseSHA     string     `json:"baseRefOid"`
	Cross       bool       `json:"isCrossRepository"`
	HeadRepo    *struct {
		Name string `json:"nameWithOwner"`
	} `json:"headRepository"`
	Requests list[struct {
		Who *gqlActor `json:"requestedReviewer"`
	}] `json:"reviewRequests"`
	Reviews    list[gqlReview] `json:"reviews"`
	Threads    list[gqlThread] `json:"reviewThreads"`
	Dismissals list[gqlEvent]  `json:"dismissals"`
}

// Pull is what a pull request has that an issue hasn't.
type Pull struct {
	Draft            bool
	MergedAt         *time.Time
	MergedBy         Account
	MergeCommit      string
	HeadRef, HeadSHA string
	BaseRef, BaseSHA string
	Cross            bool   // its head is in a fork
	HeadRepo         string // owner/name, "" once that is gone
	Reviewers        []Account
	Reviews          []Review
	Threads          []Thread
}

// Review is one that was submitted.
type Review struct {
	ID, State, Body, Commit string // State is APPROVED, CHANGES_REQUESTED or COMMENTED
	By                      Account
	At, Updated             time.Time
	Reactions               int
	Dismissed               *Dismissal
}

// Dismissal is how a review was dismissed.
type Dismissal struct {
	At      time.Time
	By      Account
	Message string
}

// Thread is a conversation about lines of a diff. Commit is the one whose
// diff Line is in. A thread about a file as a whole has no Line.
type Thread struct {
	Path, Commit, Hunk string
	Line, Start        int
	Left               bool // of the side before the change
	Resolved           bool
	ResolvedBy         Account
	Comments           []LineComment
}

// LineComment is one in a thread.
type LineComment struct {
	ID, Body, Review string // Review is its review's ID
	By               Account
	At, Updated      time.Time
	Reactions        int
}

// halves asks for some, and when GitHub can't answer (it gives a query ten
// seconds) for each half of them.
func halves[T any](ctx context.Context, nodes []string, ask func(context.Context, []string) ([]T, error)) ([]T, error) {
	out, err := ask(ctx, nodes)
	var limited *RateLimited
	if s := Status(err); err == nil || len(nodes) < 2 || ctx.Err() != nil || errors.As(err, &limited) || (s != 0 && s < 500) {
		return out, err
	}
	a, err := halves(ctx, nodes[:len(nodes)/2], ask)
	if err != nil {
		return nil, err
	}
	b, err := halves(ctx, nodes[len(nodes)/2:], ask)
	return append(a, b...), err
}

// rest reads the pages after a list's first.
func rest[T any](ctx context.Context, c *Client, node, on, field, fields string, l list[T]) ([]T, error) {
	out := l.Nodes
	for range maxPages {
		if !l.Info.More {
			return out, nil
		}
		var a struct {
			Node *struct {
				List list[T] `json:"list"`
			} `json:"node"`
		}
		err := c.query(ctx, `query($id: ID!, $after: String!) { node(id: $id) { ... on `+on+` { list: `+field+` { `+fields+` } } } }`,
			map[string]any{"id": node, "after": l.Info.End}, &a)
		if err != nil {
			return nil, err
		}
		if a.Node == nil {
			return nil, &Error{Forge: "GitHub", Status: http.StatusNotFound, Message: "it went while it was being read"}
		}
		l = a.Node.List
		out = append(out, l.Nodes...)
	}
	return nil, errors.New("GitHub's listing doesn't end")
}

// Pulls reads pull requests by their node ids, whole. One that is gone is
// nil.
func (c *Client) Pulls(ctx context.Context, nodes []string) ([]*Pull, error) {
	return halves(ctx, nodes, func(ctx context.Context, nodes []string) ([]*Pull, error) {
		var a struct {
			Nodes []*gqlPull `json:"nodes"`
		}
		if err := c.query(ctx, `query($ids: [ID!]!) { nodes(ids: $ids) { ... on PullRequest { `+pullFields+` } } }`, map[string]any{"ids": nodes}, &a); err != nil {
			return nil, err
		}
		if len(a.Nodes) != len(nodes) {
			return nil, errors.New("GitHub's GraphQL answered for others than were asked for")
		}
		out := make([]*Pull, len(nodes))
		for i, g := range a.Nodes {
			if g == nil || g.ID == "" {
				continue
			}
			var err error
			if out[i], err = c.pull(ctx, nodes[i], g); err != nil {
				return nil, err
			}
		}
		return out, nil
	})
}

func (c *Client) pull(ctx context.Context, node string, g *gqlPull) (*Pull, error) {
	p := &Pull{Draft: g.Draft, MergedAt: g.MergedAt, MergedBy: g.MergedBy.account(), MergeCommit: g.MergeCommit.String(), HeadRef: g.HeadRef, HeadSHA: g.HeadSHA,
		BaseRef: g.BaseRef, BaseSHA: g.BaseSHA, Cross: g.Cross || g.HeadRepo == nil}
	if g.HeadRepo != nil {
		p.HeadRepo = g.HeadRepo.Name
	}
	for _, r := range g.Requests.Nodes {
		if a := r.Who.account(); a.ID != 0 {
			p.Reviewers = append(p.Reviewers, a)
		}
	}
	gone := map[string]gqlEvent{}
	for _, d := range g.Dismissals.Nodes {
		if d.Review != nil {
			gone[d.Review.ID] = d
		}
	}
	rs, err := rest(ctx, c, node, "PullRequest", "reviews(first: 100, after: $after)", reviewFields, g.Reviews)
	if err != nil {
		return nil, err
	}
	for _, r := range rs {
		if r.State == "PENDING" { // the token's own person's, and not said yet
			continue
		}
		v := Review{ID: r.ID, State: r.State, Body: r.Body, Commit: r.Commit.String(), By: r.Author.account(), At: r.Created, Updated: r.Updated, Reactions: r.Reactions.Total}
		if r.Submitted != nil {
			v.At = *r.Submitted
		}
		if r.State == "DISMISSED" {
			v.State, v.Dismissed = "COMMENTED", &Dismissal{At: v.At}
			if d, ok := gone[r.ID]; ok {
				v.State, v.Dismissed = d.Was, &Dismissal{At: d.At, By: d.Actor.account(), Message: d.Message}
			}
		}
		p.Reviews = append(p.Reviews, v)
	}
	ts, err := rest(ctx, c, node, "PullRequest", "reviewThreads(first: 50, after: $after)", threadFields, g.Threads)
	if err != nil {
		return nil, err
	}
	for _, t := range ts {
		ls, err := rest(ctx, c, t.ID, "PullRequestReviewThread", "comments(first: 100, after: $after)", lineFields, t.Comments)
		if err != nil {
			return nil, err
		}
		h := Thread{Path: t.Path, Left: t.Side == "LEFT", Resolved: t.Resolved, ResolvedBy: t.ResolvedBy.account()}
		for _, l := range ls {
			if l.State == "PENDING" {
				continue
			}
			if len(h.Comments) == 0 {
				// Where it is now, if it is still on the diff; else where it was made.
				h.Commit, h.Line, h.Start = l.Original.String(), t.OriginalLine, t.OriginalStart
				if !t.Outdated && t.Line > 0 {
					h.Commit, h.Line, h.Start = g.HeadSHA, t.Line, t.Start
				} else if h.Commit == "" {
					h.Commit = l.Commit.String()
				}
			}
			x := LineComment{ID: l.ID, Body: l.Body, By: l.Author.account(), At: l.Created, Updated: l.Updated, Reactions: l.Reactions.Total}
			if l.Review != nil {
				x.Review = l.Review.ID
			}
			h.Comments = append(h.Comments, x)
		}
		if len(h.Comments) == 0 {
			continue
		}
		if t.Subject == "FILE" {
			h.Line = 0
		}
		if h.Start >= h.Line || (t.StartSide != "" && t.StartSide != t.Side) {
			h.Start = 0
		}
		if len(t.First.Nodes) > 0 {
			h.Hunk = t.First.Nodes[0].Hunk
		}
		p.Threads = append(p.Threads, h)
	}
	return p, nil
}

type gqlEvent struct {
	Type   string    `json:"__typename"`
	At     time.Time `json:"createdAt"`
	Actor  *gqlActor `json:"actor"`
	Reason string    `json:"stateReason"`
	Closer *struct {
		Type   string `json:"__typename"`
		Number int64  `json:"number"`
		OID    string `json:"oid"`
		Repo   struct {
			Name string `json:"nameWithOwner"`
		} `json:"repository"`
	} `json:"closer"`
	Label *struct {
		Name  string `json:"name"`
		Color string `json:"color"`
	} `json:"label"`
	From      string    `json:"previousTitle"`
	To        string    `json:"currentTitle"`
	Assignee  *gqlActor `json:"assignee"`
	Milestone string    `json:"milestoneTitle"`
	Lock      string    `json:"lockReason"`
	FromRef   string    `json:"previousRefName"`
	ToRef     string    `json:"currentRefName"`
	Reviewer  *gqlActor `json:"requestedReviewer"`
	Message   string    `json:"dismissalMessage"`
	Was       string    `json:"previousReviewState"`
	Review    *struct {
		ID string `json:"id"`
	} `json:"review"`
}

// Event is one entry in a timeline: Kind is GraphQL's name for it, and the
// rest what that kind has.
type Event struct {
	Kind   string
	At     time.Time
	By     Account
	Reason string // why it was closed or locked
	// What closed it: a pull request or a commit, of repo CloserRepo.
	CloserPull               int64
	CloserCommit, CloserRepo string
	Label, Color             string
	From, To                 string  // titles, or branches
	Whom                     Account // assigned, or asked for a review
	Milestone                string
	Review, Message          string // the review dismissed, and why
}

func (g gqlEvent) event() Event {
	e := Event{Kind: g.Type, At: g.At, By: g.Actor.account(), Reason: g.Reason, From: g.From, To: g.To, Milestone: g.Milestone, Message: g.Message}
	if g.Lock != "" {
		e.Reason = g.Lock
	}
	if g.FromRef != "" {
		e.From, e.To = g.FromRef, g.ToRef
	}
	if g.Closer != nil {
		e.CloserPull, e.CloserCommit, e.CloserRepo = g.Closer.Number, g.Closer.OID, g.Closer.Repo.Name
	}
	if g.Label != nil {
		e.Label, e.Color = g.Label.Name, g.Label.Color
	}
	if e.Whom = g.Assignee.account(); g.Reviewer != nil {
		e.Whom = g.Reviewer.account()
	}
	if g.Review != nil {
		e.Review = g.Review.ID
	}
	return e
}

// Timelines reads the timelines of issues and pull requests by their node
// ids, without their comments, reviews and references. One that is gone
// has none.
func (c *Client) Timelines(ctx context.Context, nodes []string) ([][]Event, error) {
	return halves(ctx, nodes, func(ctx context.Context, nodes []string) ([][]Event, error) {
		var a struct {
			Nodes []*struct {
				Issue *list[gqlEvent] `json:"issue"`
				Pull  *list[gqlEvent] `json:"pull"`
			} `json:"nodes"`
		}
		if err := c.query(ctx, `query($ids: [ID!]!) { nodes(ids: $ids) {
			... on Issue { issue: timelineItems(first: 100, itemTypes: [`+issueKinds+`]) { `+inIssues+` } } }
			... on PullRequest { pull: timelineItems(first: 100, itemTypes: [`+pullKinds+`]) { `+inPulls+` } } } } }`, map[string]any{"ids": nodes}, &a); err != nil {
			return nil, err
		}
		if len(a.Nodes) != len(nodes) {
			return nil, errors.New("GitHub's GraphQL answered for others than were asked for")
		}
		out := make([][]Event, len(nodes))
		for i, n := range a.Nodes {
			if n == nil {
				continue
			}
			l, on, kinds, fields := n.Issue, "Issue", issueKinds, inIssues
			if n.Pull != nil {
				l, on, kinds, fields = n.Pull, "PullRequest", pullKinds, inPulls
			}
			if l == nil {
				continue
			}
			es, err := rest(ctx, c, nodes[i], on, "timelineItems(first: 100, after: $after, itemTypes: ["+kinds+"])", fields+" }", *l)
			if err != nil {
				return nil, err
			}
			for _, e := range es {
				out[i] = append(out[i], e.event())
			}
		}
		return out, nil
	})
}
