package plug

// Nine types have a Label: a call through interface{ Label() string }
// could run any of them, so it links to none.

type L0 struct{}

func (L0) Label() string { return "0" }

type L1 struct{}

func (L1) Label() string { return "1" }

type L2 struct{}

func (L2) Label() string { return "2" }

type L3 struct{}

func (L3) Label() string { return "3" }

type L4 struct{}

func (L4) Label() string { return "4" }

type L5 struct{}

func (L5) Label() string { return "5" }

type L6 struct{}

func (L6) Label() string { return "6" }

type L7 struct{}

func (L7) Label() string { return "7" }

type L8 struct{}

func (L8) Label() string { return "8" }

// LabelOf labels x if it can be.
func LabelOf(x any) string {
	if l, ok := x.(interface{ Label() string }); ok {
		return l.Label()
	}
	return ""
}
