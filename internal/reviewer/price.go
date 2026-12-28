package reviewer

import (
	"math"
	"strings"
)

// price is dollars per million tokens: input, output, and cache reads.
type price struct{ in, out, cached float64 }

// prices are Anthropic's first-party list prices for the models a review
// is likely to use (2026-11). Bedrock's and Vertex's differ and Foundry's
// match these; any other model costs what REVIEWER_PRICE_INPUT and
// REVIEWER_PRICE_OUTPUT say, or is reported at no cost.
var prices = map[string]price{
	"claude-opus-5-5":   {4, 20, 0.20},
	"claude-sonnet-5-5": {2, 10, 0.10},
	"claude-haiku-5-5":  {0.10, 0.50, 0.01},
	"claude-fable-5-2":  {8, 40, 0.20},
}

// Cost is u's cost in millionths of a dollar, and whether its price was
// known.
func (c Config) Cost(u Usage) (int64, bool) {
	p, ok := prices[bareModel(u.Model)]
	if c.priced {
		p, ok = price{c.PriceIn, c.PriceOut, c.PriceIn / 10}, true
	}
	if !ok {
		return 0, false
	}
	// Dollars per million tokens is millionths of a dollar per token.
	v := float64(u.Input)*p.in + float64(u.Output)*p.out + float64(u.Cached)*p.cached
	return int64(math.Ceil(v)), true
}

// bareModel drops a platform's prefix (Bedrock's anthropic., a region's
// us. or global.) to name the model as the table does.
func bareModel(m string) string {
	m = strings.ToLower(m)
	if i := strings.LastIndex(m, "anthropic."); i >= 0 {
		m = m[i+len("anthropic."):]
	}
	m, _, _ = strings.Cut(m, "@")
	return m
}
