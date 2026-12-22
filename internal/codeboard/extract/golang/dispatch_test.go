package golang

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

// Calls through an interface: the interface method dispatches to every
// implementation, and a function that converts a concrete value to the
// interface depends on that value's methods only. A call through an
// interface with no name links to the methods of every type satisfying it.
func TestCallsThroughInterfaces(t *testing.T) {
	g := extracttest.Run(t, Extractor{}, "testdata/dispatch")
	inf := codegraph.ProvenanceInferred
	g.WantEdges(t, map[string]string{
		"plug::Exec -calls-> plug::Runner.Run": codegraph.ProvenanceExtracted,
		// The interface method can run either implementation.
		"plug::Runner.Run -indirect_call-> plug::A.Run": inf,
		"plug::Runner.Run -indirect_call-> plug::B.Run": inf,
		// Conversions: an argument, variadic arguments, a return, a
		// declaration and an assignment.
		"plug::TestA -indirect_call-> plug::A.Run":    inf,
		"plug::TestBoth -indirect_call-> plug::A.Run": inf,
		"plug::TestBoth -indirect_call-> plug::B.Run": inf,
		"plug::NewA -indirect_call-> plug::A.Run":     inf,
		"plug::Default -indirect_call-> plug::B.Run":  inf,
		"plug::Swap -indirect_call-> plug::B.Run":     inf,
		// Through an interface with no name: only D has both methods.
		"plug::Stop -indirect_call-> plug::D.stop": inf,
	})
	g.NoEdges(t,
		// TestA hands over an A, never a B.
		"plug::TestA -indirect_call-> plug::B.Run",
		// C's Run has another signature, and C is never a Runner.
		"plug::Runner.Run -indirect_call-> plug::C.Run",
		"plug::TestBoth -indirect_call-> plug::C.Run",
		// Passing a []Runner on converts nothing.
		"plug::Spread -indirect_call-> plug::A.Run",
		"plug::Spread -indirect_call-> plug::B.Run",
		// Exec receives a Runner; it does not convert one.
		"plug::Exec -indirect_call-> plug::A.Run",
		// Stop calls stop, not Run, and A has no stop.
		"plug::Stop -indirect_call-> plug::D.Run",
		"plug::Stop -indirect_call-> plug::A.Run",
		// Nine types satisfy LabelOf's interface: too many to say which.
		"plug::LabelOf -indirect_call-> plug::L0.Label",
	)
}
