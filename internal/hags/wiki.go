package hags

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	hagane "github.com/hyperspike/hagane/client"
)

// --- the wiki ----------------------------------------------------------------

// wikiPage is a page's URL in the SPA.
func (c *cmd) wikiPage(name string) string {
	base, _ := c.base()
	return fmt.Sprintf("%s/%s/%s/wiki/%s", base, c.owner, c.name, name)
}

// pageName is the one positional argument, a page's name, without .md.
func pageName(pos []string) (string, error) {
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return "", errors.New("give one page name, such as Home or guides/Setup")
	}
	return strings.TrimSuffix(pos[0], ".md"), nil
}

func (c *cmd) wikiList(args []string) error {
	fs := c.flags("wiki list", true, true)
	if _, err := parse(fs, args); err != nil {
		return err
	}
	rp, err := c.repoPath()
	if err != nil {
		return err
	}
	var l hagane.WikiPageList
	if err := c.do(http.MethodGet, rp+"/wiki/pages", nil, nil, &l); err != nil {
		return err
	}
	if c.json {
		return c.printJSON(l.Items)
	}
	if len(l.Items) == 0 {
		fmt.Fprintln(c.Stderr, "No pages.")
		return nil
	}
	tw := c.table()
	for _, p := range l.Items {
		fmt.Fprintf(tw, "%s\t%s\n", p.Name, p.Title)
	}
	if l.Truncated {
		fmt.Fprintln(c.Stderr, "Only the first 1,000 pages.")
	}
	return tw.Flush()
}

func (c *cmd) wikiView(args []string) error {
	fs := c.flags("wiki view", true, true)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	name, err := pageName(pos)
	if err != nil {
		return err
	}
	rp, err := c.repoPath()
	if err != nil {
		return err
	}
	var p hagane.WikiPage
	if err := c.do(http.MethodGet, rp+"/wiki/page", url.Values{"name": {name}}, nil, &p); err != nil {
		return err
	}
	if c.json {
		return c.printJSON(p)
	}
	fmt.Fprintf(c.Stdout, "%s\n\n%s\n\n%s\n", p.Title, strings.TrimSpace(p.Body), c.wikiPage(p.Name))
	return nil
}

func (c *cmd) wikiEdit(args []string) error {
	fs := c.flags("wiki edit", true, false)
	file := fs.String("file", "", "the page's Markdown, from a file (- for stdin)")
	message := fs.String("message", "", `the commit's message (default: "Update NAME" or "Create NAME")`)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	name, err := pageName(pos)
	if err != nil {
		return err
	}
	if *file == "" {
		return errors.New("--file is required (- for stdin)")
	}
	b, err := c.text("", *file)
	if err != nil {
		return err
	}
	rp, err := c.repoPath()
	if err != nil {
		return err
	}
	in := hagane.SaveWikiPage{Body: *b}
	if *message != "" {
		in.Message = message
	}
	var p hagane.WikiPage
	if err := c.do(http.MethodPut, rp+"/wiki/page", url.Values{"name": {name}}, in, &p); err != nil {
		return err
	}
	fmt.Fprintln(c.Stdout, c.wikiPage(p.Name))
	return nil
}
