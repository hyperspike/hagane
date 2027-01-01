package hags

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"

	hagane "github.com/hyperspike/hagane/client"
)

// --- a run's logs and reruns, and a release's files -----------------------

// jobLogs prints jobs' logs (only job's, when it's set; only the failed
// ones', when failed is), each line after its job's name and a tab, as gh
// run view --log does. A job still running prints what it has so far.
func (c *cmd) jobLogs(rp string, jobs []hagane.WorkflowJob, job int64, failed bool) error {
	printed := 0
	for _, j := range jobs {
		if job != 0 && j.Id != job || failed && j.Status != hagane.JobFailure {
			continue
		}
		printed++
		q := url.Values{"limit": {"10000"}}
		for {
			var lg hagane.JobLog
			if err := c.do(http.MethodGet, rp+"/actions/jobs/"+strconv.FormatInt(j.Id, 10)+"/logs", q, nil, &lg); err != nil {
				return err
			}
			for _, l := range lg.Lines {
				fmt.Fprintf(c.Stdout, "%s\t%s\n", j.Name, l.Content)
			}
			if lg.Complete || len(lg.Lines) == 0 || lg.NextCursor == "" {
				break
			}
			q.Set("cursor", lg.NextCursor)
		}
	}
	switch {
	case printed > 0:
	case job != 0:
		return fmt.Errorf("the run has no job %d", job)
	case failed:
		fmt.Fprintln(c.Stderr, "No job failed.")
	default:
		fmt.Fprintln(c.Stderr, "No jobs.")
	}
	return nil
}

func (c *cmd) runRerun(args []string) error {
	fs := c.flags("run rerun", true, true)
	failed := fs.Bool("failed", false, "only its failed and cancelled jobs, and the jobs that need them")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	n, err := number(pos, "run")
	if err != nil {
		return err
	}
	rp, err := c.repoPath()
	if err != nil {
		return err
	}
	op := "rerun"
	if *failed {
		op = "rerun-failed-jobs"
	}
	var r hagane.WorkflowRun
	if err := c.do(http.MethodPost, fmt.Sprintf("%s/actions/runs/%d/%s", rp, n, op), nil, nil, &r); err != nil {
		return err
	}
	if c.json {
		return c.printJSON(r)
	}
	fmt.Fprintf(c.Stdout, "Run #%d runs again, attempt %d.\n%s\n", r.Number, r.Attempt, c.page("actions/runs", r.Number))
	return nil
}

// uploadAsset adds file to r, first deleting r's file of its name when
// clobber is set.
func (c *cmd) uploadAsset(rp string, r hagane.Release, file string, clobber bool) (hagane.ReleaseAsset, error) {
	var a hagane.ReleaseAsset
	name := filepath.Base(file)
	if clobber {
		for _, old := range r.Assets {
			if old.Name == name {
				if err := c.do(http.MethodDelete, rp+"/releases/"+r.Id.String()+"/assets/"+old.Id.String(), nil, nil, nil); err != nil {
					return a, err
				}
			}
		}
	}
	f, err := os.Open(c.path(file)) //nolint:gosec // G304: the user's own file, named on their command line
	if err != nil {
		return a, err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return a, err
	}
	if !st.Mode().IsRegular() {
		return a, fmt.Errorf("%s isn't a file", file)
	}
	err = c.do(http.MethodPost, rp+"/releases/"+r.Id.String()+"/assets", url.Values{"name": {name}}, fileBody{Reader: f, size: st.Size()}, &a)
	if err != nil {
		return a, fmt.Errorf("uploading %s: %w", name, err)
	}
	return a, nil
}

func (c *cmd) releaseUpload(args []string) error {
	fs := c.flags("release upload", true, false)
	clobber := fs.Bool("clobber", false, "replace the release's files of the same names")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 2 {
		return errors.New("give a tag and the files to attach")
	}
	rp, err := c.repoPath()
	if err != nil {
		return err
	}
	var r hagane.Release
	if err := c.do(http.MethodGet, rp+"/tags/"+url.PathEscape(pos[0])+"/release", nil, nil, &r); err != nil {
		return err
	}
	for _, f := range pos[1:] {
		a, err := c.uploadAsset(rp, r, f, *clobber)
		if err != nil {
			return err
		}
		fmt.Fprintf(c.Stdout, "%s\t%d bytes\t%s\n", a.Name, a.Size, a.Sha256)
	}
	return nil
}
