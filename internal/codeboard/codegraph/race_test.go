//go:build race

package codegraph

// raceEnabled is set when the race detector, which slows the layout tens of
// times, is on.
const raceEnabled = true
