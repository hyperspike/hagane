package calc

// Add adds.
func Add(a, b int) int { return a + b }

// Cart holds items.
type Cart struct{ items []int }

// Add appends.
func (c *Cart) Add(n int) { c.items = append(c.items, n) }
