package reports

import (
	"slices"
	"testing"
)

func TestParseJUnit(t *testing.T) {
	x := `<?xml version="1.0"?>
<testsuites tests="99">
  <testsuite name="pkg/a" file="pkg/a_test.go">
    <testcase name="TestOK" classname="pkg/a" time="0.5"/>
    <testcase name="TestBad" classname="pkg/a" time="1.25" line="12">
      <failure message="want 2, got 3" type="assert">a_test.go:12: want 2, got 3</failure>
      <system-out>log line</system-out>
    </testcase>
    <testcase name="TestSkip"><skipped/></testcase>
  </testsuite>
  <testsuite name="nested">
    <testsuite name="inner">
      <testcase name="TestBoom" file="./b/b_test.py"><error type="Panic">boom
stack</error></testcase>
    </testsuite>
  </testsuite>
</testsuites>`
	r, err := ParseJUnit([]byte(x))
	if err != nil {
		t.Fatal(err)
	}
	if r.Total != 4 || r.Failed != 1 || r.Errored != 1 || r.Skipped != 1 || r.Time != 1.75 || len(r.Failures) != 2 {
		t.Fatalf("%+v", r)
	}
	f := r.Failures[0]
	if f.Name != "TestBad" || f.File != "pkg/a_test.go" || f.Line != 12 || f.Message != "want 2, got 3" || f.Error ||
		f.Details != "a_test.go:12: want 2, got 3\n\nlog line" {
		t.Fatalf("%+v", f)
	}
	if e := r.Failures[1]; !e.Error || e.File != "b/b_test.py" || e.Message != "boom" || e.Line != 0 {
		t.Fatalf("%+v", e)
	}
	// One suite alone is a report too.
	if r, err := ParseJUnit([]byte(`<testsuite><testcase name="x"/></testsuite>`)); err != nil || r.Total != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	for _, bad := range []string{"", "not xml", `<coverage/>`} {
		if _, err := ParseJUnit([]byte(bad)); err != ErrFormat {
			t.Fatalf("%q: %v", bad, err)
		}
	}
}

func TestMaxFailures(t *testing.T) {
	x := "<testsuite>"
	for range MaxFailures + 5 {
		x += `<testcase name="t"><failure message="m"/></testcase>`
	}
	r, err := ParseJUnit([]byte(x + "</testsuite>"))
	if err != nil || r.Failed != MaxFailures+5 || len(r.Failures) != MaxFailures || !r.MoreFailures {
		t.Fatalf("%d %d %v %v", r.Failed, len(r.Failures), r.MoreFailures, err)
	}
}

func lines(f *File) ([]int32, []int32) { return f.Covered, f.Missed }

func TestParseCoverage(t *testing.T) {
	cob := `<?xml version="1.0"?>
<coverage line-rate="0.5"><sources><source>/home/ci/src</source></sources>
<packages><package><classes>
  <class filename="/home/ci/src/a/b.py"><lines><line number="1" hits="3"/><line number="2" hits="0"/></lines></class>
  <class filename="a/b.py"><lines><line number="2" hits="1"/><line number="5" hits="0"/></lines></class>
</classes></package></packages></coverage>`
	c, err := ParseCobertura([]byte(cob))
	if err != nil {
		t.Fatal(err)
	}
	// A line covered in one class and missed in another is covered.
	if cv, ms := lines(c.Files["a/b.py"]); !slices.Equal(cv, []int32{1, 2}) || !slices.Equal(ms, []int32{5}) || len(c.Files) != 1 {
		t.Fatalf("%v %v %v", cv, ms, c.Files)
	}
	if cv, n := c.Totals(); cv != 2 || n != 3 {
		t.Fatalf("totals %d/%d", cv, n)
	}

	lc := "TN:\nSF:./src/x.js\nDA:1,1\nDA:2,0\nDA:3,0,abc\nend_of_record\nSF:/abs/y.js\nDA:7,2\nend_of_record\n"
	c, err = Parse(LCOV, []byte(lc))
	if err != nil {
		t.Fatal(err)
	}
	if cv, ms := lines(c.Files["src/x.js"]); !slices.Equal(cv, []int32{1}) || !slices.Equal(ms, []int32{2, 3}) {
		t.Fatalf("lcov %v %v", cv, ms)
	}
	if c.Files["/abs/y.js"] == nil {
		t.Fatalf("lcov %v", c.Files)
	}

	gp := "mode: set\ngithub.com/acme/w/a/b.go:3.14,5.2 2 1\ngithub.com/acme/w/a/b.go:5.2,7.3 1 0\ngithub.com/acme/w/a/b.go:9.1,9.9 1 0\n"
	c, err = Parse(Go, []byte(gp))
	if err != nil {
		t.Fatal(err)
	}
	if cv, ms := lines(c.Files["github.com/acme/w/a/b.go"]); !slices.Equal(cv, []int32{3, 4, 5}) || !slices.Equal(ms, []int32{6, 7, 9}) {
		t.Fatalf("go %v %v", cv, ms)
	}

	for f, bad := range map[string]string{Cobertura: "<x>", LCOV: "nothing", Go: "a.go:1.1,2.2 1 1", "nope": ""} {
		if _, err := Parse(f, []byte(bad)); err != ErrFormat {
			t.Fatalf("%s: %v", f, err)
		}
	}
}

func TestMatch(t *testing.T) {
	paths := []string{"github.com/acme/w/a/b.go", "/home/ci/x/a/b.go", "c.go", "vendor/z/c.go"}
	for path, want := range map[string]string{"a/b.go": "/home/ci/x/a/b.go", "c.go": "c.go", "b.go": "/home/ci/x/a/b.go", "d.go": ""} {
		got, ok := Match(paths, path)
		if got != want || ok != (want != "") {
			t.Fatalf("%s: %q %v", path, got, ok)
		}
	}
}
