// Copyright 2026 The Hagane Authors. MIT, as the rest of this package.

package jobparser

import (
	"testing"

	"gitea.com/gitea/runner/act/exprparser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"
)

func TestInlineInputs(t *testing.T) {
	evil := "}} ' ${{ secrets.KEY }} \" \\"
	inputs := map[string]any{"env": "prod", "dry-run": true, "n": 3.5, "evil": evil, "none": nil}
	src := `on: workflow_call
jobs:
  a:
    name: to ${{ inputs.env }}
    if: inputs.dry-run && github.event.inputs.env != 'inputs.env'
    runs-on: linux
    env:
      EVIL: "x${{ inputs.evil }}y"
      N: ${{ INPUTS.N }}
      NONE: "[${{ inputs.none }}${{ inputs.unknown }}]"
      ALL: ${{ toJSON(inputs) }}
      BY: ${{ inputs['evil'] }}
      TEXT: inputs.env
    steps:
      - run: echo ${{ inputs.env == 'prod' && 'yes' || 'no' }}
        if: ${{ !inputs.dry-run }}
`
	out, err := InlineInputs([]byte(src), inputs)
	require.NoError(t, err)
	var w struct {
		Jobs map[string]struct {
			Name, If string
			Env      map[string]string
			Steps    []struct{ Run, If string }
		}
	}
	require.NoError(t, yaml.Unmarshal(out, &w))
	a := w.Jobs["a"]
	assert.Equal(t, "true && github.event.inputs.env != 'inputs.env'", a.If)
	assert.Equal(t, "inputs.env", a.Env["TEXT"])
	assert.Equal(t, "${{ !true }}", a.Steps[0].If)

	// What a runner makes of them: the values, and nothing of the evil one.
	ev := NewExpressionEvaluator(exprparser.NewInterpeter(&exprparser.EvaluationEnvironment{Secrets: map[string]string{"KEY": "LEAKED"}}, exprparser.Config{}))
	for in, want := range map[string]string{a.Name: "to prod", a.Env["EVIL"]: "x" + evil + "y", a.Env["N"]: "3.5", a.Env["NONE"]: "[]",
		a.Env["BY"]: evil, a.Steps[0].Run: "echo yes"} {
		got, err := ev.interpolate(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	got, err := ev.interpolate(a.Env["ALL"])
	require.NoError(t, err)
	assert.Contains(t, got, `"env": "prod"`)
	assert.NotContains(t, got, "LEAKED")

	_, err = InlineInputs([]byte("jobs: {a: {name: \"${{ inputs.a ~ }}\"}}"), inputs)
	assert.Error(t, err)
}

func TestEvaluateIf(t *testing.T) {
	results := map[string]*JobResult{"me": {Needs: []string{"b"}}, "b": {Result: "success", Outputs: map[string]string{"go": "yes"}}}
	for expr, want := range map[string]bool{"": true, "needs.b.outputs.go == 'yes'": true, "${{ needs.b.outputs.go == 'no' }}": false,
		"failure()": false, "always()": true, "github.ref == 'refs/heads/main'": true} {
		got, err := EvaluateIf(expr, "me", &Job{}, map[string]any{"ref": "refs/heads/main"}, results, nil, nil)
		require.NoError(t, err, expr)
		assert.Equal(t, want, got, expr)
	}
	results["b"].Result = "failure"
	for expr, want := range map[string]bool{"": false, "true": false, "always()": true, "failure()": true} {
		got, err := EvaluateIf(expr, "me", &Job{}, nil, results, nil, nil)
		require.NoError(t, err, expr)
		assert.Equal(t, want, got, expr)
	}
}
