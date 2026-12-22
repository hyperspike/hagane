// Package cart stores items.
package cart

import "errors"

// Store looks items up.
type Store interface {
	Get(id string) (Item, error)
}

// Item is one thing for sale.
type Item struct {
	ID   string
	Name string
}

type memStore struct {
	items map[string]Item
}

// ErrMissing is returned for unknown ids.
var ErrMissing = errors.New("missing")

// Get returns the item.
func (m *memStore) Get(id string) (Item, error) {
	// NOTE: a nil map read is safe, so New does not allocate.
	it, ok := m.items[id]
	if !ok {
		return Item{}, ErrMissing
	}
	return it, nil
}

// New returns an empty store.
func New() Store { return &memStore{} }

func init() {}

func init() {}
