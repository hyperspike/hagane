package actions

import (
	"fmt"
	"strings"
	"testing"
)

const goodWorkflow = `name: CI
on:
  push:
    branches: [main]
  pull_request:
    types: [opened, synchronize]
  schedule:
    - cron: '0 3 * * 1'
  workflow_dispatch:
    inputs:
      level:
        type: choice
        options: [low, high]
        default: low
permissions:
  contents: read
concurrency:
  group: ci-${{ github.ref }}
  cancel-in-progress: true
jobs:
  build:
    strategy:
      matrix:
        go: ['1.24', '1.25']
        include:
          - go: '1.25'
            latest: true
    runs-on: ${{ matrix.go == '1.25' && 'big' || 'linux' }}
    outputs:
      v: ${{ steps.v.outputs.v }}
    steps:
      - uses: actions/checkout@v4
      - id: v
        run: echo "v=1" >> "$GITHUB_OUTPUT"
      - run: go test ./...
        if: github.event_name == 'push' && !cancelled()
        env:
          TITLE: ${{ github.event.head_commit.message }}
  deploy:
    needs: build
    if: needs.build.outputs.v == '1'
    runs-on: linux
    environment:
      name: production
      url: https://example.com
    timeout-minutes: 30
    steps:
      - run: echo ${{ needs.build.outputs.v }}
  call:
    needs: [build]
    uses: ./.github/workflows/reuse.yml
    with:
      level: high
    secrets: inherit
`

func TestLintGood(t *testing.T) {
	t.Parallel()
	called := func(uses string) ([]byte, error) {
		return []byte("on:\n  workflow_call:\n    inputs:\n      level: {type: string, required: true}\njobs:\n  a: {runs-on: x, steps: [{run: echo}]}\n"), nil
	}
	if ps := Lint(".github/workflows/ci.yml", []byte(goodWorkflow), LintOptions{Dir: ".github/workflows", Called: called}); len(ps) > 0 {
		t.Fatalf("problems in a good workflow: %+v", ps)
	}
}

// TestLintPullRequestTypes: the pull_request types Hagane fires (#23) draw
// no warning; policy.yaml's are among them.
func TestLintPullRequestTypes(t *testing.T) {
	t.Parallel()
	src := "on:\n  pull_request:\n    types: [opened, synchronize, reopened, labeled, unlabeled, edited, ready_for_review, converted_to_draft]\n" +
		"jobs:\n  a:\n    runs-on: linux\n    steps:\n      - run: echo ${{ contains(github.event.pull_request.labels.*.name, 'security-review') }} ${{ github.base_ref }}\n"
	if ps := Lint(".github/workflows/policy.yaml", []byte(src), LintOptions{Dir: ".github/workflows"}); len(ps) > 0 {
		t.Fatalf("problems for types Hagane fires: %+v", ps)
	}
}

// TestLintNewEvents checks the events 00288 added aren't called unfired.
func TestLintNewEvents(t *testing.T) {
	t.Parallel()
	src := "on:\n  create:\n  delete:\n  fork:\n  label:\n    types: [created]\n  check_run:\n    types: [completed]\n  check_suite:\n    types: [completed]\njobs:\n  a:\n    runs-on: linux\n    steps:\n      - run: echo\n"
	if ps := Lint(".github/workflows/ci.yml", []byte(src), LintOptions{Dir: ".github/workflows"}); len(ps) > 0 {
		t.Fatalf("problems for events Hagane fires: %+v", ps)
	}
}

func TestLint(t *testing.T) {
	t.Parallel()
	job := "jobs:\n  a:\n    runs-on: linux\n    steps:\n      - run: echo\n"
	for _, c := range []struct {
		name, file, src string
		want            string // "line:col severity rule: message substring"
	}{
		{"syntax", "", "on: push\njobs:\n  a: [\n", "4:1 error syntax: "},
		{"empty", "", "", "0:0 error syntax: empty"},
		{"not a mapping", "", "- a\n", "1:1 error syntax: a mapping"},
		{"no on", "", job, "1:1 error on: no on:"},
		{"no jobs", "", "on: push\n", "1:1 error job: no jobs:"},
		{"unknown root key", "", "on: push\nenvs: {}\n" + job, "2:1 error key: the workflow has no key envs; did you mean env?"},
		{"duplicate key", "", "on: push\non: pull_request\n" + job, "2:1 error key: twice"},
		{"unknown event", "", "on: pusj\n" + job, "1:5 error on: pusj isn't an event; did you mean push?"},
		{"unfired event", "", "on: [push, watch]\n" + job, "1:12 warning on: never starts a run for watch"},
		{"never check_suite type", "", "on:\n  check_suite:\n    types: [requested]\n" + job, "3:13 warning filter: no check_suite event of type requested"},
		{"create takes no filter", "", "on:\n  create:\n    branches: [main]\n" + job, "3:5 error key: create has no key branches"},
		{"only unfired", "", "on: watch\n" + job, "1:1 warning on: never runs"},
		{"unknown filter", "", "on:\n  push:\n    branch: [main]\n" + job, "3:5 error key: push has no key branch; did you mean branches?"},
		{"both filters", "", "on:\n  push:\n    branches: [a]\n    branches-ignore: [b]\n" + job, "3:5 error filter: can't both"},
		{"bad type", "", "on:\n  pull_request:\n    types: [opend]\n" + job, "3:13 error filter: pull_request has no type opend; did you mean opened?"},
		{"never type", "", "on:\n  issues:\n    types: [pinned]\n" + job, "3:13 warning filter: no issues event of type pinned"},
		{"never pull_request type", "", "on:\n  pull_request:\n    types: [labeled, closed]\n" + job,
			"3:22 warning filter: no pull_request event of type closed"},
		{"never pull_request_target type", "", "on:\n  pull_request_target:\n    types: [assigned]\n" + job,
			"3:13 warning filter: no pull_request_target event of type assigned"},
		{"workflow_run", "", "on:\n  workflow_run:\n    types: [completed]\n" + job, "2:3 warning filter: needs workflows:"},
		{"cron", "", "on:\n  schedule:\n    - cron: '61 * * * *'\n" + job, "3:13 error cron: isn't a cron"},
		{"bad pattern", "", "on:\n  push:\n    branches: ['[']\n" + job, "3:16 error filter: isn't a pattern"},
		{"choice", "", "on:\n  workflow_dispatch:\n    inputs:\n      x: {type: choice}\n" + job, "4:7 error on: needs options:"},
		{"call input type", "", "on:\n  workflow_call:\n    inputs:\n      x: {type: choice}\n" + job, "4:17 error on: isn't string, boolean or number"},
		{"job id", "", "on: push\njobs:\n  1a:\n    runs-on: x\n    steps: [{run: echo}]\n", "3:3 error job: isn't a job id"},
		{"unknown job key", "", "on: push\njobs:\n  a:\n    run-on: x\n    steps: [{run: echo}]\n", "4:5 error key: job a has no key run-on; did you mean runs-on?"},
		{"no runs-on", "", "on: push\njobs:\n  a:\n    steps: [{run: echo}]\n", "3:3 error job: no runs-on:"},
		{"no steps", "", "on: push\njobs:\n  a:\n    runs-on: x\n", "3:3 error job: no steps:"},
		{"needs unknown", "", "on: push\njobs:\n  a:\n    runs-on: x\n    needs: [bulid]\n    steps: [{run: echo}]\n  build:\n    runs-on: x\n    steps: [{run: echo}]\n",
			"5:13 error needs: job a needs bulid, which isn't a job; did you mean build?"},
		{"needs itself", "", "on: push\njobs:\n  a:\n    runs-on: x\n    needs: a\n    steps: [{run: echo}]\n", "5:12 error needs: needs itself"},
		{"cycle", "", "on: push\njobs:\n  a:\n    runs-on: x\n    needs: b\n    steps: [{run: echo}]\n  b:\n    runs-on: x\n    needs: a\n    steps: [{run: echo}]\n",
			"3:3 error needs: jobs need each other: a → b → a"},
		{"call keys", "", "on: push\njobs:\n  a:\n    uses: ./.github/workflows/b.yml\n    runs-on: x\n", "5:5 error key: calls a workflow, so it has no runs-on"},
		{"call dir", "", "on: push\njobs:\n  a:\n    uses: ./ci/b.yml\n", "4:11 error call: isn't in a workflow directory"},
		{"call secrets", "", "on: push\njobs:\n  a:\n    uses: ./.github/workflows/b.yml\n    secrets:\n      X: plain\n", "6:7 error call: secrets: "},
		{"permissions key", "", "on: push\npermissions:\n  content: write\n" + job, "3:3 error permissions: \"content\" isn't a permission; did you mean contents?"},
		{"permissions value", "", "on: push\npermissions:\n  contents: admin\n" + job, "3:13 error permissions: isn't read, write or none"},
		{"permissions scalar", "", "on: push\npermissions: all\n" + job, "2:14 error permissions: isn't read-all or write-all"},
		{"environment", "", "on: push\njobs:\n  a:\n    runs-on: x\n    environment: a,b\n    steps: [{run: echo}]\n", "5:18 error environment: isn't a name"},
		{"timeout", "", "on: push\njobs:\n  a:\n    runs-on: x\n    timeout-minutes: 1000\n    steps: [{run: echo}]\n", "5:22 warning job: between 1 and 360"},
		{"step both", "", "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: echo\n        uses: a/b@v1\n", "6:9 error step: not both"},
		{"step neither", "", "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - name: x\n", "6:9 error step: needs uses: or run:"},
		{"step uses", "", "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout\n", "6:15 error uses: isn't an action"},
		{"step with on run", "", "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: echo\n        with: {a: b}\n", "7:9 error step: with: is for uses: steps"},
		{"step key", "", "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: echo\n        enviroment: {}\n", "7:9 error key: has no key enviroment"},
		{"step ids", "", "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - {id: s, run: echo}\n      - {id: s, run: echo}\n", "7:14 error step: two steps with id s"},
		{"expression syntax", "", "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: echo ${{ github.ref == }}\n", "6:37 error expression: "},
		{"expression unclosed", "", "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: echo ${{ github.ref\n", "6:33 error expression: unexpected EOF"},
		{"context", "", "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: echo ${{ githb.ref }}\n", "6:23 error context: githb isn't a context; did you mean github?"},
		{"function", "", "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: echo ${{ contain(github.ref, 'a') }}\n", "6:23 error expression: contain isn't a function; did you mean contains?"},
		{"if without braces", "", "on: push\njobs:\n  a:\n    runs-on: x\n    if: github.ref = 'a'\n    steps: [{run: echo}]\n", "5:21 error expression: "},
		{"needs context", "", "on: push\njobs:\n  a:\n    runs-on: x\n    steps: [{run: echo}]\n  b:\n    runs-on: x\n    steps:\n      - run: echo ${{ needs.a.result }}\n",
			"9:23 error needs: needs.a: job b doesn't need a"},
		{"block scalar", "", "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: |\n          echo one\n          echo ${{ nope }}\n", "8:20 error context: nope isn't a context"},
		{"quoted", "", "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: \"echo ${{ nope }}\"\n", "6:24 error context: nope"},
		{"injection", "", "on: issues\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: echo \"${{ github.event.issue.title }}\"\n", "6:24 warning injection: github.event.issue.title"},
		{"agent write", "", "on: agent_task\npermissions:\n  contents: write\n" + job, "3:13 warning trust: agent_task run's token only reads"},
		{"pr target checkout", "", "on: pull_request_target\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v4\n        with:\n          ref: ${{ github.event.pull_request.head.sha }}\n",
			"8:16 warning trust: runs its code with them"},
		{"outside dirs", "ci/x.yml", "on: push\n" + job, "0:0 warning path: Hagane reads workflows only in"},
		{"extension", ".github/workflows/x.json", "on: push\n" + job, "0:0 warning path: only .yml"},
		{"shadowed dir", ".github/workflows/x.yml", "on: push\n" + job, "0:0 warning path: this one has .forgejo/workflows"},
		{"size", "", "on: push\n" + strings.Repeat("#", MaxWorkflowSize), "0:0 error size: "},
		{"plan", "", "on: push\njobs:\n  a:\n    runs-on: x\n    strategy:\n      matrix:\n        os: [a, a]\n        include: [{os: a}]\n    name: same\n    steps: [{run: echo}]\n",
			"3:3 error plan: two jobs are named"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			o := LintOptions{}
			if c.name == "shadowed dir" {
				o.Dir = ".forgejo/workflows"
			}
			ps := Lint(c.file, []byte(c.src), o)
			var got []string
			for _, p := range ps {
				s := fmt.Sprintf("%d:%d %s %s: %s", p.Line, p.Column, p.Severity, p.Rule, p.Message)
				head, tail, _ := strings.Cut(c.want, ": ")
				if strings.HasPrefix(s, head+": ") && strings.Contains(s, tail) {
					return
				}
				got = append(got, s)
			}
			t.Errorf("want %q, got\n%s", c.want, strings.Join(got, "\n"))
		})
	}
}

func TestLintCalls(t *testing.T) {
	t.Parallel()
	called := `on:
  workflow_call:
    inputs:
      need: {type: string, required: true}
      flag: {type: boolean}
      n: {type: number}
    secrets:
      TOKEN: {required: true}
jobs:
  a: {runs-on: x, steps: [{run: echo}]}
`
	src := `on: push
jobs:
  a:
    uses: ./.github/workflows/b.yml
    with:
      flag: 'true'
      n: "3"
      other: x
    secrets:
      OTHER: ${{ secrets.X }}
  b:
    uses: ./.github/workflows/missing.yml
  c:
    uses: ./.github/workflows/plain.yml
`
	ps := Lint("", []byte(src), LintOptions{Called: func(uses string) ([]byte, error) {
		switch uses {
		case "./.github/workflows/b.yml":
			return []byte(called), nil
		case "./.github/workflows/plain.yml":
			return []byte("on: push\njobs: {}\n"), nil
		}
		return nil, CallErrorf("uses: %s: there's no such file", uses)
	}})
	var got []string
	for _, p := range ps {
		got = append(got, fmt.Sprintf("%d:%d %s", p.Line, p.Column, p.Message))
	}
	want := []string{
		"4:11 ./.github/workflows/b.yml needs input need",
		"4:11 ./.github/workflows/b.yml needs secret TOKEN (or secrets: inherit)",
		"6:13 input flag is a boolean: true or false, unquoted",
		"7:10 input n is a number, unquoted",
		"8:7 ./.github/workflows/b.yml has no input other",
		"10:7 ./.github/workflows/b.yml has no secret OTHER",
		"12:11 uses: ./.github/workflows/missing.yml: there's no such file",
		"14:11 ./.github/workflows/plain.yml: workflow does not declare on.workflow_call",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestLintAliases(t *testing.T) {
	t.Parallel()
	bomb := "on: push\nx: &a [y, y, y, y, y, y, y, y, y]\n"
	prev := "a"
	for _, n := range []string{"b", "c", "d", "e", "f", "g", "h"} {
		bomb += fmt.Sprintf("%s: &%s [*%s, *%s, *%s, *%s, *%s, *%s, *%s, *%s, *%s]\n", n, n, prev, prev, prev, prev, prev, prev, prev, prev, prev)
		prev = n
	}
	for _, c := range []struct{ name, src, want string }{
		{"recursive", "on: push\njobs: &x\n  a: *x\n", "0:0 error syntax"},
		{"expansion", bomb + "jobs: {a: {runs-on: x, steps: [{run: echo}], env: {z: *h}}}\n", "0:0 error syntax"},
		{"merge key", "on: push\nd: &d {runs-on: x}\njobs:\n  a:\n    <<: *d\n    steps: [{run: echo}]\n", "5:5 error syntax: merge keys"},
		{"alias", "on: push\njobs:\n  a: &a\n    runs-on: x\n    steps:\n      - run: echo ${{ nope }}\n  b: *a\n", "6:23 error context: nope"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ps := Lint("", []byte(c.src), LintOptions{})
			var got []string
			for _, p := range ps {
				s := fmt.Sprintf("%d:%d %s %s: %s", p.Line, p.Column, p.Severity, p.Rule, p.Message)
				if strings.HasPrefix(s, c.want) {
					return
				}
				got = append(got, s)
			}
			t.Errorf("want %q, got %v", c.want, got)
		})
	}
}
