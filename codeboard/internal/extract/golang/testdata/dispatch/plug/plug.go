package plug

// Runner is run through its interface only.
type Runner interface{ Run() int }

type A struct{}

func (A) Run() int { return 1 }

type B struct{}

func (B) Run() int { return 2 }

// C has a Run of another signature: not a Runner.
type C struct{}

func (C) Run() string { return "" }

// Exec calls Run through the interface.
func Exec(r Runner) int { return r.Run() }

// All takes Runners variadically.
func All(rs ...Runner) (n int) {
	for _, r := range rs {
		n += r.Run()
	}
	return n
}

// NewA hands an A out as a Runner.
func NewA() Runner { return A{} }

// Default is a B, declared as a Runner.
var Default Runner = B{}

// Swap assigns a B to a Runner.
func Swap() Runner {
	var r Runner
	r = B{}
	return r
}

// Spread passes a slice on: no new conversion.
func Spread(rs []Runner) int { return All(rs...) }

// D can also stop (its Run names its result).
type D struct{}

func (D) Run() (n int) { return 4 }
func (D) stop()        {}

// Stop asks, through an interface with no name, whether r can stop too.
func Stop(r Runner) {
	if s, ok := r.(interface {
		Run() int
		stop()
	}); ok {
		s.stop()
	}
}
