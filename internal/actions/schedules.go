package actions

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/hyperspike/hagane/internal/actions/jobparser"
)

// Schedules and workflow_dispatch (S4 A7, 00064).

// Schedule is one on: schedule cron of a workflow.
type Schedule struct {
	Workflow, Cron string
}

// Schedules are the crons of wfs, as the default branch has them. A cron
// that doesn't parse is left out (the workflow's runs show nothing for
// it, as on GitHub).
func Schedules(wfs []Workflow) []Schedule {
	var out []Schedule
	seen := map[Schedule]bool{}
	for _, wf := range wfs {
		w, err := jobparser.ReadWorkflow(wf.Content)
		if err != nil {
			continue
		}
		events, err := jobparser.ParseRawOn(&w.RawOn)
		if err != nil {
			continue
		}
		for _, e := range events {
			for _, s := range e.Schedules() {
				c := strings.TrimSpace(s["cron"])
				sc := Schedule{Workflow: wf.Path, Cron: c}
				if _, err := cron.ParseStandard(c); err != nil || len(c) > 255 || seen[sc] {
					continue
				}
				seen[sc] = true
				out = append(out, sc)
			}
		}
	}
	return out
}

// NextRun is when spec (five fields, or @daily and the like, in UTC) next
// fires after t.
func NextRun(spec string, t time.Time) (time.Time, error) {
	s, err := cron.ParseStandard(spec)
	if err != nil {
		return time.Time{}, err
	}
	n := s.Next(t.UTC())
	if n.IsZero() {
		return time.Time{}, fmt.Errorf("cron %q never fires", spec)
	}
	return n, nil
}

// DispatchInput is a workflow_dispatch input.
type DispatchInput = jobparser.WorkflowDispatchInput

// MaxDispatchInputs is the most inputs a dispatch takes, as on GitHub.
const MaxDispatchInputs = 25

// Dispatchable says content has on: workflow_dispatch, and gives its
// inputs, in the workflow's order.
func Dispatchable(content []byte) ([]DispatchInput, bool, error) {
	w, err := jobparser.ReadWorkflow(content)
	if err != nil {
		return nil, false, err
	}
	events, err := jobparser.ParseRawOn(&w.RawOn)
	if err != nil {
		return nil, false, err
	}
	for _, e := range events {
		if e.Name == "workflow_dispatch" {
			return e.Inputs(), true, nil
		}
	}
	return nil, false, nil
}

// ErrInputs is CheckInputs's, wrapped with what's wrong.
var ErrInputs = errors.New("inputs")

// CheckInputs checks given against defs as GitHub does, and gives every
// input's value: given, or its default. Booleans are "true" or "false".
func CheckInputs(defs []DispatchInput, given map[string]string) (map[string]string, error) {
	if len(given) > MaxDispatchInputs {
		return nil, fmt.Errorf("%w: at most %d", ErrInputs, MaxDispatchInputs)
	}
	known := map[string]DispatchInput{}
	for _, d := range defs {
		known[d.Name] = d
	}
	for _, k := range slices.Sorted(maps.Keys(given)) {
		if _, ok := known[k]; !ok {
			return nil, fmt.Errorf("%w: %q isn't one of the workflow's", ErrInputs, k)
		}
	}
	out := map[string]string{}
	for _, d := range defs {
		v, ok := given[d.Name]
		if !ok {
			if d.Required && d.Default == "" {
				return nil, fmt.Errorf("%w: %q is required", ErrInputs, d.Name)
			}
			v = d.Default
		}
		switch d.Type {
		case "boolean":
			b, err := strconv.ParseBool(strings.TrimSpace(v))
			if err != nil && v != "" {
				return nil, fmt.Errorf("%w: %q is a boolean", ErrInputs, d.Name)
			}
			v = strconv.FormatBool(b)
		case "number":
			if _, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err != nil && v != "" {
				return nil, fmt.Errorf("%w: %q is a number", ErrInputs, d.Name)
			}
		case "choice":
			if v != "" && !slices.Contains(d.Options, v) {
				return nil, fmt.Errorf("%w: %q must be one of %s", ErrInputs, d.Name, strings.Join(d.Options, ", "))
			}
		}
		if len(v) > 65535 {
			return nil, fmt.Errorf("%w: %q is too long", ErrInputs, d.Name)
		}
		out[d.Name] = v
	}
	return out, nil
}
