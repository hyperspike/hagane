package importer

import "time"

// What a forge's client gives, in no forge's own shape. Texts are as they
// were written there. An ID is unique in its repo among its kind, issues
// and pull requests being one kind.

// Account is who did something. A zero one is an account since deleted.
type Account struct {
	ID         int64
	Login, URL string
}

// Counts is how many a repo has. Last is the highest number, or 0 from a
// forge whose numbers aren't kept.
type Counts struct {
	Issues, Pulls int
	Last          int64
}

// Label is one a repo's issues can have.
type Label struct {
	ID, Name    string
	Color       string // six hex digits, without a #
	Description string
	Exclusive   bool // of others with the same start, up to the last "/"
}

// Milestone is one a repo's issues can be in. Due is a date.
type Milestone struct {
	ID, Title, Description string
	Closed                 bool
	Due                    string
	ClosedAt               *time.Time
	Created, Updated       time.Time
}

// Issue is an issue, or what a pull request has in common with one.
type Issue struct {
	ID     string
	Node   string // how its client asks for it again, where that isn't by number
	Number int64  // as the forge has it; GitLab counts each kind from 1
	Pull   bool
	// Confidential is true too when the forge doesn't say.
	Confidential     bool
	Title, Body      string
	Closed           bool
	Reason           string // why it was closed, in GitHub's words
	Author, ClosedBy Account
	Labels           []string // their IDs
	Milestone        string   // its ID
	Assignees        []Account
	Locked           bool
	LockReason       string
	Comments         int // how many it says it has
	Reactions        int
	Created, Updated time.Time
	ClosedAt         *time.Time
	// Plan is its type, values and relation counts, where the forge lists
	// them with it; nil where it doesn't.
	Plan *IssuePlan
}

// Comment is one in a conversation.
type Comment struct {
	ID, Node, Body   string
	Number           int64 // of what it is on; 0 if that isn't said
	By               Account
	Created, Updated time.Time
	Reactions        int
	// Confidential is one that only some who read the issue there may
	// read: GitLab's internal note. It comes as a confidential comment.
	Confidential bool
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
	HeadRepo         string // the fork's full name, "" once that is gone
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
	ResolvedAt         *time.Time // nil when the forge doesn't say
	ResolvedBy         Account
	Comments           []LineComment
}

// LineComment is one in a thread.
type LineComment struct {
	ID, Body, Review string // Review is its review's ID, if it is in one
	By               Account
	At, Updated      time.Time
	Reactions        int
}

// Event is one entry in a timeline. Kind is Hagane's name for it, and the
// rest what that kind has.
type Event struct {
	Kind   string
	At     time.Time
	By     Account
	Reason string // why it was closed or locked
	// What closed it: a pull request of this repo, by its ID or by its
	// number, or a commit.
	CloserPull, CloserCommit string
	CloserNumber             int64
	Label, Color             string
	Milestone                string
	From, To                 string  // titles, or branches
	Whom                     Account // assigned, or asked for a review
	Review, Message          string  // the review dismissed, and why
}

// Reaction is one, by Hagane's name for it.
type Reaction struct {
	Content string
	By      Account
	At      time.Time
}

// --- planning (docs/design/planning.md §9) ---
//
// An issue's place among others, the owner's types and fields, and its
// projects. Numbers are as the forge has them; a GitLab number is an
// issue's own, and becomes the one here through the import's map.

// IssueRef names an issue there. Repo is "owner/name", or the full path of
// a GitLab project; "" is the repo being imported.
type IssueRef struct {
	Repo   string
	Number int64
	// IID is its number there, where that isn't the one here (GitLab's):
	// the import says which it is, and Number is 0.
	IID  int64
	Pull bool // a pull request, or a merge request
}

// Relations are one issue's sub-issues, parent and links, as its forge
// says them. A nil list is one the forge didn't say, which leaves those
// here alone; an empty one has none.
type Relations struct {
	Number int64
	// Children are its sub-issues, in its own order.
	Children []IssueRef
	// Parent is the one it is under, from a forge that says it from the
	// child's side (GitLab). Nil is none, or not said.
	Parent *IssueRef
	// BlockedBy and Blocking are the issues it waits for, and that wait
	// for it. Related are those it relates to.
	BlockedBy, Blocking, Related []IssueRef
}

// IssuePlan is what an issue has of planning: its type, and its values of
// the owner's fields. It comes with the issue where the forge lists them
// together. Counts say how many relations it has, so that only those with
// some are asked for theirs.
type IssuePlan struct {
	Type   *IssueType
	Values []IssueValue
	// SubIssues and BlockedBy are how many it has there.
	SubIssues, BlockedBy int
}

// IssueType is an owner's kind of issue. Color is one of Hagane's eight
// names (gray, blue, green, yellow, orange, red, pink, purple), or "".
type IssueType struct {
	ID, Name, Description, Color string
}

// Option is one of a select field's.
type Option struct {
	ID, Name, Color, Description string
}

// IssueField is an owner's field of issues. Kind is text, number, date or
// single_select.
type IssueField struct {
	ID, Name, Description, Kind string
	Options                     []Option
}

// IssueValue is an issue's value of a field, by the field's name and kind:
// one of Text, Number, Date (YYYY-MM-DD) and Option (a name) is set. A
// field whose name the forge didn't give has none here.
type IssueValue struct {
	Field, Name, Kind string
	Text              string
	Number            *float64
	Date              string
	Option            *Option
}

// Project is a project there, with its fields, views and workflows. Its
// items come apart (ProjectItem).
type Project struct {
	ID          string // how its client asks for it again
	Number      int64
	Title       string
	Description string
	Public      bool
	Closed      bool
	// Personal is a user's project there, not an org's. It comes into the
	// import's org all the same: who that user is here can't be told.
	Personal  bool
	Created   time.Time
	Updated   time.Time
	Fields    []ProjectField
	Views     []ProjectView
	Workflows []Workflow
	// LeftOut counts, by what they are, those of its fields, views and
	// workflows that have no home here.
	LeftOut map[string]int
}

// ProjectField is one of a project's own fields. Kind is text, number,
// date, single_select or iteration.
type ProjectField struct {
	ID, Name, Kind string
	Options        []Option
	Iteration      *Iteration
}

// Iteration is how an iteration field's time is cut: Duration days each,
// from Start (YYYY-MM-DD). A gap between two of Spans is a break.
type Iteration struct {
	Duration int
	Start    string
	Spans    []Span
}

// Span is one iteration.
type Span struct {
	ID, Title, Start string
	Duration         int
}

// ProjectView is one of a project's views. Fields, GroupBy, Column and
// SortBy each name a field: "field:" and its ProjectField.ID, or one of the
// issue's own as Hagane calls them (title, assignees, labels, milestone,
// repository, type, linked_pull_requests, parent_issue,
// sub_issues_progress, reviewers). Layout is table, board or roadmap.
type ProjectView struct {
	Number                  int
	Name, Layout, Filter    string
	GroupBy, Column, SortBy string
	SortDesc                bool
	Fields                  []string
}

// Workflow is one of Hagane's built-in ones (item_added, item_closed,
// pull_merged, item_reopened, status_closes), as the source has it. Field
// and Option are a ProjectField's ID and one of its options'; Options are
// those Status sets closed closes with.
type Workflow struct {
	Kind          string
	Enabled       bool
	Field, Option string
	Options       []string
}

// ProjectItem is one of a project's items: an issue, a pull request, or a
// draft. Issue is nil for a draft, and for one the source wouldn't show.
type ProjectItem struct {
	ID          string
	Issue       *IssueRef
	Draft       bool
	Title, Body string // a draft's
	Hidden      bool   // its content can't be read there
	Archived    bool
	Values      []ItemValue
	// ValuesUnknown: the source didn't say its values. Those here stay.
	ValuesUnknown    bool
	Created, Updated time.Time
}

// ItemValue is an item's value of one of its project's fields, by the
// field's ID: one of Text, Number, Date, Option and Span is set, those two
// by their IDs.
type ItemValue struct {
	Field        string
	Text         string
	Number       *float64
	Date         string
	Option, Span string
}
