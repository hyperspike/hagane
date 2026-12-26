package server_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// TestCheckReports: JUnit and coverage reports uploaded to a check run by
// its creator, the failures as annotations, and a pull request's coverage
// of its changed lines.
func TestCheckReports(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob, outsider := h.as(fixture.TokenAlice), h.as(fixture.TokenBob), h.as(fixture.TokenCarol)
	pr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main"})
	want(t, "open", pr, err, 201)
	head := pr.JSON201.Head.Sha

	// Nothing reported yet.
	cv, err := bob.GetPullCoverageWithResponse(ctx, "acme", "widgets", 1)
	want(t, "no coverage", cv, err, 200)
	if cv.JSON200.Reported || len(cv.JSON200.Files) != 0 || cv.JSON200.Sha != head {
		t.Fatalf("before: %s", cv.Body)
	}
	if r, err := outsider.GetPullCoverageWithResponse(ctx, "acme", "widgets", 1); err != nil || r.StatusCode() != 404 {
		t.Fatalf("an outsider's: %v %d", err, r.StatusCode())
	}

	run, err := bob.CreateCheckRunWithResponse(ctx, "acme", "widgets", client.CreateCheckRun{Name: "test", HeadSha: head})
	want(t, "the run", run, err, 201)
	id := run.JSON201.Id
	upload := func(as *client.ClientWithResponses, format client.CheckReportFormat, body string, code int) *client.UploadCheckRunReportResponse {
		t.Helper()
		r, err := as.UploadCheckRunReportWithBodyWithResponse(ctx, "acme", "widgets", id, &client.UploadCheckRunReportParams{Format: format},
			"application/octet-stream", bytes.NewBufferString(body))
		want(t, "upload "+string(format), r, err, code)
		return r
	}
	junit := `<testsuites><testsuite name="w" file="w_test.go">
<testcase name="TestA" time="0.25"/>
<testcase name="TestB" line="9" time="0.5"><failure message="want 1, got 2">w_test.go:9: want 1, got 2</failure></testcase>
<testcase name="TestC"><skipped/></testcase>
</testsuite></testsuites>`
	upload(alice, client.ReportJUnit, junit, 403) // not hers
	upload(outsider, client.ReportJUnit, junit, 404)
	upload(bob, client.ReportJUnit, "", 400)
	upload(bob, client.ReportJUnit, "mode: set\n", 400)
	r := upload(bob, client.ReportJUnit, junit, 201).JSON201
	if r.Tests == nil || r.Tests.Total != 3 || r.Tests.Failed != 1 || r.Tests.Skipped != 1 || r.Tests.Seconds != 0.75 || r.Coverage != nil {
		t.Fatalf("junit %+v", r)
	}
	as, err := bob.ListCheckRunAnnotationsWithResponse(ctx, "acme", "widgets", id, nil)
	want(t, "annotations", as, err, 200)
	if it := as.JSON200.Items; len(it) != 1 || it[0].Path != "w_test.go" || it[0].StartLine != 9 || it[0].Title != "TestB" ||
		it[0].Message != "want 1, got 2" || it[0].AnnotationLevel != client.AnnotationFailure {
		t.Fatalf("annotations %s", as.Body)
	}

	// Coverage of the lines the pull request adds: the first covered, the
	// rest not, under a Go import path.
	files, err := bob.ListCompareFilesWithResponse(ctx, "acme", "widgets", &client.ListCompareFilesParams{BaseId: pr.JSON201.MergeBaseSha, HeadId: head})
	want(t, "files", files, err, 200)
	var path string
	var added []int
	for _, f := range files.JSON200.Files {
		if f.Patch == nil || f.Binary {
			continue
		}
		if added = addedIn(*f.Patch); len(added) > 0 {
			path = f.Path
			break
		}
	}
	if path == "" {
		t.Fatal("the pull request adds no lines")
	}
	prof := "mode: set\n"
	for i, l := range added {
		prof += fmt.Sprintf("example.com/acme/widgets/%s:%d.1,%d.9 1 %d\n", path, l, l, map[bool]int{true: 1}[i == 0])
	}
	prof += "example.com/acme/widgets/elsewhere.go:1.1,1.9 1 1\n"
	r = upload(bob, client.ReportGo, prof, 201).JSON201
	if r.Coverage == nil || r.Coverage.Covered != 2 || r.Coverage.Lines != len(added)+1 || r.Tests != nil {
		t.Fatalf("go %+v", r)
	}
	list, err := bob.ListCheckRunReportsWithResponse(ctx, "acme", "widgets", id)
	want(t, "reports", list, err, 200)
	if len(list.JSON200.Items) != 2 || list.JSON200.Items[0].Format != client.ReportJUnit {
		t.Fatalf("reports %s", list.Body)
	}

	cv, err = bob.GetPullCoverageWithResponse(ctx, "acme", "widgets", 1)
	want(t, "coverage", cv, err, 200)
	c := cv.JSON200
	if !c.Reported || c.Head == nil || c.Head.Covered != 2 || c.Changed == nil || c.Changed.Covered != 1 || c.Changed.Lines != len(added) ||
		len(c.Files) != 1 || c.Files[0].Path != path || len(c.Files[0].UncoveredLines) != len(added)-1 {
		t.Fatalf("coverage %s", cv.Body)
	}
	// Another run covers the rest: a line is covered if any covered it.
	run2, err := bob.CreateCheckRunWithResponse(ctx, "acme", "widgets", client.CreateCheckRun{Name: "test-2", HeadSha: head})
	want(t, "the second run", run2, err, 201)
	lcov := "SF:" + path + "\n"
	for _, l := range added {
		lcov += fmt.Sprintf("DA:%d,1\n", l)
	}
	id = run2.JSON201.Id
	upload(bob, client.ReportLCOV, lcov+"end_of_record\n", 201)
	cv, _ = bob.GetPullCoverageWithResponse(ctx, "acme", "widgets", 1)
	if c := cv.JSON200; c.Changed == nil || c.Changed.Covered != len(added) || len(c.Files[0].UncoveredLines) != 0 {
		t.Fatalf("merged %s", cv.Body)
	}
	// At most 20 reports a run.
	for range 19 {
		upload(bob, client.ReportLCOV, lcov, 201)
	}
	upload(bob, client.ReportLCOV, lcov, 409)
}

func addedIn(patch string) []int {
	var out []int
	n := 0
	for _, l := range strings.Split(patch, "\n") {
		switch {
		case strings.HasPrefix(l, "@@"):
			fmt.Sscanf(l[strings.Index(l, "+")+1:], "%d", &n)
		case n == 0:
		case strings.HasPrefix(l, "+"):
			out = append(out, n)
			n++
		case strings.HasPrefix(l, "-"):
		default:
			n++
		}
	}
	return out
}
