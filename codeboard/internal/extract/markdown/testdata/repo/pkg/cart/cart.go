package cart

// Cart holds items.
type Cart struct{ n int }

// Add adds n items.
func (c *Cart) Add(n int) {
	c.n += n
}

// Total is the item count.
func Total(c *Cart) int { return c.n }
