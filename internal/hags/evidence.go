package hags

// hags issue evidence and hags pr evidence: an issue's or pull request's
// evidence (docs/design/evidence.md), by number and name. publish writes a
// version, creating the evidence when it has none of that name; verify
// checks a signed version here, against the published key (A3).

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	hagane "github.com/hyperspike/hagane/client"
)

func (c *cmd) evidence(kind string, args []string) error {
	what := "issue"
	if kind == "pulls" {
		what = "pr"
	}
	if len(args) == 0 {
		return errUsage
	}
	name := what + " evidence " + args[0]
	rest := args[1:]
	switch args[0] {
	case "list":
		return c.evidenceList(kind, name, rest)
	case "view":
		return c.evidenceView(kind, name, rest)
	case "publish":
		return c.evidencePublish(kind, name, rest)
	case "download":
		return c.evidenceDownload(kind, name, rest)
	case "delete":
		return c.evidenceDelete(kind, name, rest)
	case "verify":
		return c.evidenceVerify(kind, name, rest)
	}
	return errUsage
}

// evidenceArgs are NUMBER and, where wanted, NAME (or the evidence's number).
func evidenceArgs(pos []string, named bool) (int64, string, error) {
	want := 1
	if named {
		want = 2
	}
	if len(pos) != want {
		if named {
			return 0, "", errors.New("give the issue's number and the evidence's name")
		}
		return 0, "", errors.New("give one issue number")
	}
	n, err := number(pos[:1], "issue")
	if err != nil {
		return 0, "", err
	}
	if named {
		return n, pos[1], nil
	}
	return n, "", nil
}

func (c *cmd) evidencePath(kind string, n int64, ref string) (string, error) {
	rp, err := c.repoPath()
	if err != nil {
		return "", err
	}
	p := fmt.Sprintf("%s/%s/%d/artifacts", rp, kind, n)
	if ref != "" {
		p += "/" + url.PathEscape(ref)
	}
	return p, nil
}

func (c *cmd) evidenceList(kind, name string, args []string) error {
	fs := c.flags(name, true, true)
	typ := fs.String("type", "", "only generic, plan, link or embedded_html")
	commit := fs.String("commit", "", "current, all, or a commit's SHA")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	n, _, err := evidenceArgs(pos, false)
	if err != nil {
		return err
	}
	p, err := c.evidencePath(kind, n, "")
	if err != nil {
		return err
	}
	q := url.Values{"limit": {"100"}}
	if *typ != "" {
		q.Set("type", *typ)
	}
	if *commit != "" {
		q.Set("commit_oid", *commit)
	}
	var page hagane.IssueArtifactPage
	if err := c.do(http.MethodGet, p, q, nil, &page); err != nil {
		return err
	}
	if c.json {
		return c.printJSON(page.Items)
	}
	tw := c.table()
	for _, a := range page.Items {
		flags := ""
		if a.Outdated {
			flags = "outdated"
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\tv%d\t%s\t%s\t%s\n", a.Number, a.Name, a.Type, a.Version, a.UpdatedByActor.Login, day(a.UpdatedAt), flags)
	}
	return tw.Flush()
}

func (c *cmd) evidenceView(kind, name string, args []string) error {
	fs := c.flags(name, true, true)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	n, ref, err := evidenceArgs(pos, true)
	if err != nil {
		return err
	}
	p, err := c.evidencePath(kind, n, ref)
	if err != nil {
		return err
	}
	var d hagane.IssueArtifactDetail
	if err := c.do(http.MethodGet, p, url.Values{"limit": {"100"}}, nil, &d); err != nil {
		return err
	}
	if c.json {
		return c.printJSON(d)
	}
	a := d.Artifact
	fmt.Fprintf(c.Stdout, "%s (%s), version %d of %d\n", a.Name, a.Type, a.Version, d.TotalCount)
	if a.Description != "" {
		fmt.Fprintln(c.Stdout, a.Description)
	}
	if a.CommitOid != nil && *a.CommitOid != "" {
		out := ""
		if a.Outdated {
			out = " (not the head)"
		}
		fmt.Fprintf(c.Stdout, "commit %s%s\n", *a.CommitOid, out)
	}
	fmt.Fprintln(c.Stdout, a.HtmlUrl)
	tw := c.table()
	for _, v := range d.Versions {
		from := ""
		switch pv := v.Provenance; {
		case pv.Run != nil:
			from = "run " + strconv.FormatInt(*pv.Run, 10)
			if pv.Job != nil {
				from += " " + *pv.Job
			}
		case pv.AgentTask != nil:
			from = "task " + strconv.FormatInt(*pv.AgentTask, 10)
		}
		fmt.Fprintf(tw, "v%d\t%s\t%s\t%s\t%s\n", v.Version, v.Actor.Login, day(v.CreatedAt), from, v.Signature.State)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	switch {
	case a.HiddenFromAgents:
		fmt.Fprintln(c.Stdout, "\n(hidden from agents)")
	case a.Type == hagane.ArtifactLink:
		fmt.Fprintln(c.Stdout, "\n"+deref(a.Url))
	case a.Type != hagane.ArtifactEmbeddedHtml:
		fmt.Fprintln(c.Stdout, "\n"+a.Body)
	}
	return nil
}

func (c *cmd) evidencePublish(kind, name string, args []string) error {
	fs := c.flags(name, true, false)
	body := fs.String("body", "", "the version's text (- for stdin)")
	bodyFile := fs.String("body-file", "", "read the text from a file (- for stdin)")
	link := fs.String("url", "", "a link's URL")
	typ := fs.String("type", "", "generic (the default), plan, link or embedded_html, for new evidence")
	desc := fs.String("description", "", "what it is")
	commit := fs.String("commit", "", "the commit it is about (on a pull request, the head by default)")
	sign := fs.Bool("sign", false, "have Hagane sign the version (a job's and an agent's always are)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	n, ref, err := evidenceArgs(pos, true)
	if err != nil {
		return err
	}
	b, err := c.text(*body, *bodyFile)
	if err != nil {
		return err
	}
	in := hagane.PutIssueArtifact{Url: opt(*link), Description: opt(*desc), CommitOid: opt(*commit), Body: b}
	if *sign {
		in.Sign = sign
	}
	t := hagane.IssueArtifactType(*typ)
	if t == "" && *link != "" {
		t = hagane.ArtifactLink
	}
	if t != "" {
		in.Type = &t
	}
	if (b == nil || *b == "") && *link == "" {
		return errors.New("--body, --body-file or --url is required")
	}
	p, err := c.evidencePath(kind, n, ref)
	if err != nil {
		return err
	}
	var a hagane.IssueArtifact
	if err := c.do(http.MethodPut, p, nil, in, &a); err != nil {
		return err
	}
	fmt.Fprintf(c.Stdout, "%s version %d\n%s\n", a.Name, a.Version, a.HtmlUrl)
	return nil
}

func (c *cmd) evidenceDownload(kind, name string, args []string) error {
	fs := c.flags(name, true, false)
	version := fs.Int("version", 0, "this version (default: the latest)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	n, ref, err := evidenceArgs(pos, true)
	if err != nil {
		return err
	}
	p, err := c.evidencePath(kind, n, ref)
	if err != nil {
		return err
	}
	v := *version
	if v == 0 {
		var d hagane.IssueArtifactDetail
		if err := c.do(http.MethodGet, p, url.Values{"limit": {"1"}}, nil, &d); err != nil {
			return err
		}
		if d.Artifact.Type == hagane.ArtifactLink {
			fmt.Fprintln(c.Stdout, deref(d.Artifact.Url))
			return nil
		}
		v = d.Artifact.Version
	}
	_, raw, err := c.raw(http.MethodGet, p+"/versions/"+strconv.Itoa(v)+"/content", nil, nil, c.Getenv("HAGANE_TOKEN"))
	if err != nil {
		return err
	}
	_, err = c.Stdout.Write(raw)
	return err
}

func (c *cmd) evidenceDelete(kind, name string, args []string) error {
	fs := c.flags(name, true, false)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	n, ref, err := evidenceArgs(pos, true)
	if err != nil {
		return err
	}
	p, err := c.evidencePath(kind, n, ref)
	if err != nil {
		return err
	}
	if err := c.do(http.MethodDelete, p, nil, nil, nil); err != nil {
		return err
	}
	fmt.Fprintf(c.Stdout, "Deleted %s.\n", strings.TrimSpace(ref))
	return nil
}

func opt(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
