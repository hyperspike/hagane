package actions

import (
	"fmt"
	"slices"
	"testing"
)

func TestPlan(t *testing.T) {
	wf := func(on string) []Workflow {
		return []Workflow{{Path: ".github/workflows/x.yml", Content: []byte("on:\n" + on + "\njobs:\n  a:\n    runs-on: linux\n    steps:\n      - run: echo\n" +
			"  b:\n    needs: a\n    runs-on: [linux, big]\n    steps:\n      - run: echo\n")}}
	}
	changed := func(ps ...string) func() ([]string, bool, error) {
		return func() ([]string, bool, error) { return ps, ps != nil, nil }
	}
	for _, c := range []struct {
		name, on string
		ev       Event
		runs     bool
	}{
		{"any push", "  push:", Event{Name: "push", Ref: "refs/heads/main"}, true},
		{"push list form", "  [push, pull_request]", Event{Name: "pull_request", Action: "opened", Ref: "refs/heads/main"}, true},
		{"other event", "  push:", Event{Name: "pull_request", Action: "opened", Ref: "refs/heads/main"}, false},
		{"branch match", "  push:\n    branches: [main]", Event{Name: "push", Ref: "refs/heads/main"}, true},
		{"branch glob", "  push:\n    branches: ['release/**']", Event{Name: "push", Ref: "refs/heads/release/1/2"}, true},
		{"branch miss", "  push:\n    branches: [main]", Event{Name: "push", Ref: "refs/heads/dev"}, false},
		{"branch negated", "  push:\n    branches: ['**', '!dev']", Event{Name: "push", Ref: "refs/heads/dev"}, false},
		{"branches-ignore", "  push:\n    branches-ignore: [dev]", Event{Name: "push", Ref: "refs/heads/dev"}, false},
		{"branches-ignore other", "  push:\n    branches-ignore: [dev]", Event{Name: "push", Ref: "refs/heads/main"}, true},
		{"only tags, a branch", "  push:\n    tags: ['v*']", Event{Name: "push", Ref: "refs/heads/main"}, false},
		{"only tags, a tag", "  push:\n    tags: ['v*']", Event{Name: "push", Ref: "refs/tags/v1"}, true},
		{"only branches, a tag", "  push:\n    branches: [main]", Event{Name: "push", Ref: "refs/tags/v1"}, false},
		{"both, a tag", "  push:\n    branches: [main]\n    tags: ['v*']", Event{Name: "push", Ref: "refs/tags/v1"}, true},
		{"tags ignore paths", "  push:\n    tags: ['v*']\n    paths: [src/**]", Event{Name: "push", Ref: "refs/tags/v1", Changed: changed("docs/a")}, true},
		{"paths hit", "  push:\n    paths: ['src/**']", Event{Name: "push", Ref: "refs/heads/main", Changed: changed("src/a.go")}, true},
		{"paths miss", "  push:\n    paths: ['src/**']", Event{Name: "push", Ref: "refs/heads/main", Changed: changed("docs/a")}, false},
		{"paths unknown", "  push:\n    paths: ['src/**']", Event{Name: "push", Ref: "refs/heads/main", Changed: changed()}, true},
		{"paths-ignore all", "  push:\n    paths-ignore: ['docs/**']", Event{Name: "push", Ref: "refs/heads/main", Changed: changed("docs/a", "docs/b")}, false},
		{"paths-ignore some", "  push:\n    paths-ignore: ['docs/**']", Event{Name: "push", Ref: "refs/heads/main", Changed: changed("docs/a", "go.mod")}, true},
		{"pr default types", "  pull_request:", Event{Name: "pull_request", Action: "synchronize", Ref: "refs/heads/main"}, true},
		{"pr closed", "  pull_request:", Event{Name: "pull_request", Action: "closed", Ref: "refs/heads/main"}, false},
		{"pr types", "  pull_request:\n    types: [opened]", Event{Name: "pull_request", Action: "reopened", Ref: "refs/heads/main"}, false},
		{"pr base branch", "  pull_request:\n    branches: [main]", Event{Name: "pull_request", Action: "opened", Ref: "refs/heads/dev"}, false},
		{"merge group", "  merge_group:", Event{Name: "merge_group", Action: "checks_requested", Ref: "refs/heads/main"}, true},
		{"merge group, list form", "  [pull_request, merge_group]", Event{Name: "merge_group", Action: "checks_requested", Ref: "refs/heads/main"}, true},
		{"merge group types", "  merge_group:\n    types: [checks_requested]", Event{Name: "merge_group", Action: "checks_requested", Ref: "refs/heads/main"}, true},
		{"merge group base branch", "  merge_group:\n    branches: [main]", Event{Name: "merge_group", Action: "checks_requested", Ref: "refs/heads/dev"}, false},
		{"merge group, only pull_request", "  pull_request:", Event{Name: "merge_group", Action: "checks_requested", Ref: "refs/heads/main"}, false},
	} {
		ps, err := Plan(wf(c.on), c.ev, "standard", "trusted")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if (len(ps) == 1) != c.runs {
			t.Errorf("%s: planned %+v, want runs %v", c.name, ps, c.runs)
			continue
		}
		if c.runs {
			p := ps[0]
			if p.Err != nil || p.Name != "x.yml" || len(p.Jobs) != 2 || p.Jobs[0].Key != "a" || !slices.Equal(p.Jobs[1].Needs, []string{"a"}) ||
				!slices.Equal(p.Jobs[1].RunsOn, []string{"linux", "big"}) || p.Jobs[1].Class != "standard" {
				t.Errorf("%s: %+v", c.name, p)
			}
		}
	}

	// A workflow that doesn't parse, and one with a cycle: planned, with
	// the error, so a failed run says why.
	for name, content := range map[string]string{
		"yaml":         "on: push\njobs: [\n",
		"cycle":        "on: push\njobs:\n  a:\n    needs: b\n    runs-on: x\n    steps: [{run: echo}]\n  b:\n    needs: a\n    runs-on: x\n    steps: [{run: echo}]\n",
		"uses":         "on: push\njobs:\n  a:\n    uses: ./ci/other.yml\n",
		"unknown need": "on: push\njobs:\n  a:\n    needs: z\n    runs-on: x\n    steps: [{run: echo}]\n",
	} {
		ps, err := Plan([]Workflow{{Path: "w.yml", Content: []byte(content)}}, Event{Name: "push", Ref: "refs/heads/main"}, "standard", "trusted")
		if err != nil || len(ps) != 1 || ps[0].Err == nil {
			t.Errorf("%s: %+v %v", name, ps, err)
		}
	}
	// A matrix: one job per combination, sharing the key.
	ps, err := Plan([]Workflow{{Path: "m.yml", Content: []byte("name: M\non: push\njobs:\n  t:\n    runs-on: x\n    strategy:\n      matrix:\n" +
		"        os: [a, b]\n        v: [1, 2]\n    steps: [{run: echo}]\n")}}, Event{Name: "push", Ref: "refs/heads/main"}, "agent", "agent")
	if err != nil || len(ps) != 1 || len(ps[0].Jobs) != 4 || ps[0].Name != "M" {
		t.Fatalf("matrix %+v %v", ps, err)
	}
	var names []string
	for _, j := range ps[0].Jobs {
		if j.Key != "t" || j.Class != "agent" {
			t.Errorf("matrix job %+v", j)
		}
		names = append(names, j.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"t (a, 1)", "t (a, 2)", "t (b, 1)", "t (b, 2)"}) {
		t.Errorf("matrix names %v", names)
	}
}

func TestTimeoutOf(t *testing.T) {
	for v, want := range map[string]int{"": 360, "5": 5, " 30 ": 30, "0": 360, "-1": 360, "361": 360, "360": 360,
		"${{ inputs.minutes }}": 360, "1.5": 360} {
		if got := timeoutOf(v); got != want {
			t.Errorf("timeoutOf(%q) = %d, want %d", v, got, want)
		}
	}
}

// TestPlanEnvironment: a job's environment, as a name or a mapping, per
// matrix combination; a bad name, or one on a uses: job, fails the run.
func TestPlanEnvironment(t *testing.T) {
	ev := Event{Name: "push", Ref: "refs/heads/main"}
	ps, err := Plan([]Workflow{{Path: "d.yml", Content: []byte("on: push\njobs:\n" +
		"  a:\n    runs-on: x\n    environment: staging\n    steps: [{run: echo}]\n" +
		"  b:\n    runs-on: x\n    strategy:\n      matrix:\n        region: [eu, us]\n" +
		"    environment:\n      name: prod-${{ matrix.region }}\n      url: https://${{ matrix.region }}.example\n    steps: [{run: echo}]\n" +
		"  c:\n    runs-on: x\n    steps: [{run: echo}]\n" +
		"  d:\n    runs-on: x\n    environment: {name: later, url: '${{ steps.s.outputs.url }}'}\n    steps: [{id: s, run: echo}]\n")}}, ev, "standard", "trusted")
	if err != nil || len(ps) != 1 || ps[0].Err != nil {
		t.Fatalf("plan %+v %v", ps, err)
	}
	got := map[string]string{}
	for _, j := range ps[0].Jobs {
		got[j.Name] = j.Environment + " " + j.EnvironmentURL
	}
	for name, want := range map[string]string{"a": "staging ", "b (eu)": "prod-eu https://eu.example",
		"b (us)": "prod-us https://us.example", "c": " ", "d": "later "} {
		if got[name] != want {
			t.Errorf("%s: %q, want %q (%v)", name, got[name], want, got)
		}
	}
	for name, content := range map[string]string{
		"comma": "on: push\njobs:\n  a:\n    runs-on: x\n    environment: 'a,b'\n    steps: [{run: echo}]\n",
		"slash": "on: push\njobs:\n  a:\n    runs-on: x\n    environment: /prod\n    steps: [{run: echo}]\n",
		"uses":  "on: push\njobs:\n  a:\n    uses: ./.github/workflows/w.yml\n    environment: prod\n",
	} {
		ps, err := Plan([]Workflow{{Path: "w.yml", Content: []byte(content)}}, ev, "standard", "trusted")
		if err != nil || len(ps) != 1 || ps[0].Err == nil {
			t.Errorf("%s: %+v %v", name, ps, err)
		}
	}
}

// TestPlanMoreTriggers: create, delete and fork take no filters; label,
// check_run and check_suite take types; a create doesn't fail a workflow
// that doesn't parse (its push did), nor do the default branch's events.
func TestPlanMoreTriggers(t *testing.T) {
	t.Parallel()
	wf := func(on string) []Workflow {
		return []Workflow{{Path: ".github/workflows/x.yml", Content: []byte("on:\n" + on + "\njobs:\n  a:\n    runs-on: linux\n    steps: [{run: echo}]\n")}}
	}
	for _, c := range []struct {
		name, on string
		ev       Event
		runs     bool
	}{
		{"create a branch", "  create:", Event{Name: "create", Ref: "refs/heads/feat"}, true},
		{"create a tag", "  [create]", Event{Name: "create", Ref: "refs/tags/v1"}, true},
		{"create ignores branches", "  create:\n    branches: [main]", Event{Name: "create", Ref: "refs/heads/feat"}, true},
		{"push isn't create", "  push:", Event{Name: "create", Ref: "refs/heads/feat"}, false},
		{"delete", "  delete:", Event{Name: "delete", Ref: "refs/heads/main"}, true},
		{"fork", "  fork:", Event{Name: "fork", Ref: "refs/heads/main"}, true},
		{"label, any type", "  label:", Event{Name: "label", Action: "edited"}, true},
		{"label types", "  label:\n    types: [created]", Event{Name: "label", Action: "created"}, true},
		{"label other type", "  label:\n    types: [created]", Event{Name: "label", Action: "deleted"}, false},
		{"check_run", "  check_run:", Event{Name: "check_run", Action: "rerequested"}, true},
		{"check_run types", "  check_run:\n    types: [completed]", Event{Name: "check_run", Action: "completed"}, true},
		{"check_run other type", "  check_run:\n    types: [completed]", Event{Name: "check_run", Action: "created"}, false},
		{"check_suite", "  check_suite:\n    types: [completed]", Event{Name: "check_suite", Action: "completed"}, true},
		{"check_run isn't check_suite", "  check_suite:", Event{Name: "check_run", Action: "completed"}, false},
	} {
		ps, err := Plan(wf(c.on), c.ev, "standard", "trusted")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if (len(ps) == 1) != c.runs {
			t.Errorf("%s: planned %+v, want runs %v", c.name, ps, c.runs)
		}
	}
	for _, ev := range []string{"create", "delete", "label", "fork", "check_run", "check_suite"} {
		ps, err := Plan([]Workflow{{Path: "w.yml", Content: []byte("on: [create\n")}}, Event{Name: ev, Ref: "refs/heads/main"}, "standard", "default")
		if err != nil || len(ps) != 0 {
			t.Errorf("%s, a broken workflow: %+v %v", ev, ps, err)
		}
		if got := OnDefault(ev); got != (ev != "create") {
			t.Errorf("OnDefault(%s) = %v", ev, got)
		}
	}
}

// TestPlanMatrix: Hagane's own release and CI matrices (release.yaml,
// ci.yaml): a runs-on expression of the matrix picks each job's labels,
// the name takes the matrix's objects' fields, and fail-fast is on by
// default, off when false (or an expression that's false), and never for
// a job that isn't a matrix's or that continues on error.
func TestPlanMatrix(t *testing.T) {
	t.Parallel()
	ev := Event{Name: "push", Ref: "refs/tags/v1.0.0"}
	ps, err := Plan([]Workflow{{Path: "release.yaml", Content: []byte(`on: push
jobs:
  build:
    name: build (${{ matrix.image.name }}, ${{ matrix.arch }})
    strategy:
      fail-fast: true
      matrix:
        arch: [amd64, arm64]
        image:
          - {name: hagane, file: deploy/image/Dockerfile}
          - {name: hagane-postgres, file: deploy/graph-postgres/Dockerfile}
    runs-on: ${{ matrix.arch == 'arm64' && 'ubuntu-24.04-arm' || 'ubuntu-latest' }}
    steps: [{run: echo}]
  test:
    name: test (${{ matrix.part }})
    runs-on: ubuntu-latest
    strategy:
      fail-fast: false
      matrix:
        part: [server, rest]
    steps: [{run: echo}]
  lint:
    runs-on: [self-hosted, "${{ format('{0}-{1}', 'linux', 'big') }}"]
    steps: [{run: echo}]
  docs:
    strategy:
      matrix:
        part: [a, b]
    runs-on: linux
    continue-on-error: true
    steps: [{run: echo}]
  pages:
    strategy:
      fail-fast: ${{ github.event_name == 'never' }}
      matrix:
        part: [a, b]
    runs-on: linux
    steps: [{run: echo}]
`)}}, ev, "standard", "trusted")
	if err != nil || len(ps) != 1 || ps[0].Err != nil {
		t.Fatalf("plan %+v %v", ps, err)
	}
	got := map[string]string{}
	for _, j := range ps[0].Jobs {
		got[j.Name] = fmt.Sprintf("%v %v", j.RunsOn, j.FailFast)
	}
	for name, want := range map[string]string{
		"build (hagane, amd64)":          "[ubuntu-latest] true",
		"build (hagane, arm64)":          "[ubuntu-24.04-arm] true",
		"build (hagane-postgres, amd64)": "[ubuntu-latest] true",
		"build (hagane-postgres, arm64)": "[ubuntu-24.04-arm] true",
		"test (server)":                  "[ubuntu-latest] false",
		"test (rest)":                    "[ubuntu-latest] false",
		"lint":                           "[self-hosted linux-big] false",
		"docs (a)":                       "[linux] false",
		"pages (a)":                      "[linux] false",
	} {
		if got[name] != want {
			t.Errorf("%s: %q, want %q (%v)", name, got[name], want, got)
		}
	}
	if len(got) != 11 {
		t.Errorf("%d jobs: %v", len(got), got)
	}
}
