package actions

import (
	"errors"
	"testing"
	"time"
)

func TestSchedules(t *testing.T) {
	wfs := []Workflow{
		{Path: ".github/workflows/nightly.yml", Content: []byte("on:\n  schedule:\n    - cron: '0 3 * * *'\n    - cron: '@hourly'\n    - cron: 'nope'\njobs: {a: {runs-on: x, steps: [{run: a}]}}\n")},
		{Path: ".github/workflows/ci.yml", Content: []byte("on: push\njobs: {a: {runs-on: x, steps: [{run: a}]}}\n")},
	}
	got := Schedules(wfs)
	if len(got) != 2 || got[0].Cron != "0 3 * * *" || got[1].Cron != "@hourly" || got[0].Workflow != ".github/workflows/nightly.yml" {
		t.Fatalf("schedules: %+v", got)
	}
	at := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	if n, err := NextRun("0 3 * * *", at); err != nil || !n.Equal(at.Add(24*time.Hour)) {
		t.Errorf("next: %v %v", n, err)
	}
	if _, err := NextRun("61 * * * *", at); err == nil {
		t.Error("a bad cron parsed")
	}
}

func TestCheckInputs(t *testing.T) {
	defs, ok, err := Dispatchable([]byte(`on:
  workflow_dispatch:
    inputs:
      env: {type: choice, options: [staging, prod], required: true}
      dry: {type: boolean, default: "true"}
      n: {type: number}
      note: {type: string}
jobs: {a: {runs-on: x, steps: [{run: a}]}}
`))
	if err != nil || !ok || len(defs) != 4 {
		t.Fatalf("dispatchable: %v %v %v", defs, ok, err)
	}
	got, err := CheckInputs(defs, map[string]string{"env": "prod", "n": "3"})
	if err != nil || got["env"] != "prod" || got["dry"] != "true" || got["n"] != "3" || got["note"] != "" {
		t.Fatalf("inputs: %v %v", got, err)
	}
	for what, given := range map[string]map[string]string{
		"missing":      {},
		"not a choice": {"env": "dev"},
		"not a bool":   {"env": "prod", "dry": "maybe"},
		"not a num":    {"env": "prod", "n": "x"},
		"unknown":      {"env": "prod", "other": "1"},
	} {
		if _, err := CheckInputs(defs, given); !errors.Is(err, ErrInputs) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if _, ok, _ := Dispatchable([]byte("on: push\njobs: {a: {runs-on: x, steps: [{run: a}]}}\n")); ok {
		t.Error("a push workflow is dispatchable")
	}
}
