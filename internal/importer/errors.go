package importer

import (
	"errors"
	"fmt"
	"time"
)

// RateLimited says a forge wants no more requests before Until.
type RateLimited struct {
	Forge string // "GitHub"
	Until time.Time
}

func (e *RateLimited) Error() string {
	return e.Forge + "'s rate limit is reached until " + e.Until.UTC().Format(time.RFC3339)
}

// Error is a refusal by a forge.
type Error struct {
	Forge   string
	Status  int
	Message string
	// Needs is what permission the forge says would have done, if it does.
	Needs string
	// Location is where a redirect leads: the repo was renamed or moved.
	Location string
}

func (e *Error) Error() string {
	s := fmt.Sprintf("%s answered %d", e.Forge, e.Status)
	if e.Message != "" {
		s += ": " + e.Message
	}
	if e.Needs != "" {
		s += " (it needs the permission " + e.Needs + ")"
	}
	return s
}

// Status is the HTTP status of a refusal, or 0.
func Status(err error) int {
	if e := (*Error)(nil); errors.As(err, &e) {
		return e.Status
	}
	return 0
}
