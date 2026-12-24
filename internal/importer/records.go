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
}

// Comment is one in a conversation.
type Comment struct {
	ID, Node, Body   string
	Number           int64 // of what it is on; 0 if that isn't said
	By               Account
	Created, Updated time.Time
	Reactions        int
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
