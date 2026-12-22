// Package db is what sqlc generates.
package db

// Queries runs the queries.
type Queries struct{}

// GetUser returns a user.
func (q *Queries) GetUser() {}

// ListPosts lists posts.
func (q *Queries) ListPosts() {}

// CountUsers counts users.
func (q *Queries) CountUsers() {}
