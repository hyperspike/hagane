package giteacompat

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/hyperspike/hagane/internal/api"
)

// --- tags ---

func tagCommit(t api.Tag) string {
	if t.CommitId != "" {
		return t.CommitId
	}
	return t.Target
}

func (c *call) findTag(name string) (api.Tag, error) {
	ts, err := all[api.Tag](c, c.rpath("tags"), url.Values{"sort": {"name"}})
	if err != nil {
		return api.Tag{}, err
	}
	if i := slices.IndexFunc(ts, func(t api.Tag) bool { return t.Name == name }); i >= 0 {
		return ts[i], nil
	}
	return api.Tag{}, fail(http.StatusNotFound, "There is no such tag.")
}

func tagObj(t api.Tag) obj {
	at := t.Created.UTC().Format(time.RFC3339)
	return obj{"name": t.Name, "message": "", "id": t.Target, "commit": obj{"url": "", "sha": tagCommit(t), "created": at}, "zipball_url": "", "tarball_url": ""}
}

func (c *call) tags() error {
	ts, err := all[api.Tag](c, c.rpath("tags"), nil)
	if err != nil {
		return err
	}
	return c.reply(200, each(slice(c, ts), tagObj))
}

func (c *call) tag() error {
	t, err := c.findTag(c.r.PathValue("tag"))
	if err != nil {
		return err
	}
	return c.reply(200, tagObj(t))
}

// --- releases ---

func (c *call) replyRelease(status int, r api.Release) error {
	g, err := c.as()
	if err != nil {
		return err
	}
	return c.reply(status, g.Release(r))
}

func (c *call) releases() error {
	g, err := c.as()
	if err != nil {
		return err
	}
	rs, err := all[api.Release](c, c.rpath("releases"), nil)
	if err != nil {
		return err
	}
	rs = slices.DeleteFunc(rs, func(r api.Release) bool {
		return c.query("draft") == "false" && r.Draft || c.query("draft") == "true" && !r.Draft ||
			c.query("pre-release") == "false" && r.Prerelease || c.query("pre-release") == "true" && !r.Prerelease
	})
	return c.reply(200, each(slice(c, rs), func(r api.Release) obj { return g.Release(r) }))
}

func (c *call) latestRelease() error {
	var r api.Release
	if err := c.get(c.rpath("releases", "latest"), nil, &r); err != nil {
		return err
	}
	return c.replyRelease(200, r)
}

// byTag is the release of the tag the call names, or the draft of one: the
// release action looks up the draft it has just made.
func (c *call) byTag() (api.Release, error) {
	tag := c.r.PathValue("tag")
	var r api.Release
	err := c.get(c.rpath("tags", tag, "release"), nil, &r)
	if err == nil || !isStatus(err, http.StatusNotFound) {
		return r, err
	}
	rs, lerr := all[api.Release](c, c.rpath("releases"), nil)
	if lerr != nil {
		return r, lerr
	}
	if i := slices.IndexFunc(rs, func(r api.Release) bool { return r.Tag == tag }); i >= 0 {
		return rs[i], nil
	}
	return r, err
}

func (c *call) releaseByTag() error {
	r, err := c.byTag()
	if err != nil {
		return err
	}
	return c.replyRelease(200, r)
}

func (c *call) deleteReleaseByTag() error {
	r, err := c.byTag()
	if err != nil {
		return err
	}
	if err := c.do(http.MethodDelete, c.rpath("releases", r.Id.String()), nil, nil, nil); err != nil {
		return err
	}
	return c.reply(204, nil)
}

// aRelease is the path of the release with the number the call names.
func (c *call) aRelease() (string, error) {
	num, err := c.num("id")
	if err != nil {
		return "", err
	}
	r, err := c.target()
	if err != nil {
		return "", err
	}
	id, err := c.h.find.ReleaseByNum(c.native(), r.Id.String(), num)
	if err != nil {
		return "", err
	}
	if id == "" {
		return "", fail(http.StatusNotFound, "There is no such release.")
	}
	return c.rpath("releases", id), nil
}

func (c *call) release() error {
	p, err := c.aRelease()
	if err != nil {
		return err
	}
	var r api.Release
	if err := c.get(p, nil, &r); err != nil {
		return err
	}
	return c.replyRelease(200, r)
}

type releaseEdit struct {
	Tag        *string `json:"tag_name"`
	Target     *string `json:"target_commitish"`
	Name       *string
	Body       *string
	Draft      *bool
	Prerelease *bool
}

// fields are those given, as Hagane takes them. hide_archive_links has no
// equivalent.
func (e *releaseEdit) fields() obj {
	o := obj{}
	for k, v := range map[string]*string{"tag": e.Tag, "target": e.Target, "title": e.Name, "body": e.Body} {
		if v != nil && (*v != "" || k == "title" || k == "body") {
			o[k] = *v
		}
	}
	if e.Body != nil {
		o["body"] = cut(*e.Body, 100_000)
	}
	if e.Name != nil {
		o["title"] = cut(*e.Name, 255)
	}
	if e.Draft != nil {
		o["draft"] = *e.Draft
	}
	if e.Prerelease != nil {
		o["prerelease"] = *e.Prerelease
	}
	return o
}

func (c *call) createRelease() error {
	var in releaseEdit
	if err := c.body(&in); err != nil {
		return err
	}
	var r api.Release
	if err := c.do(http.MethodPost, c.rpath("releases"), nil, in.fields(), &r); err != nil {
		return err
	}
	return c.replyRelease(201, r)
}

func (c *call) editRelease() error {
	p, err := c.aRelease()
	if err != nil {
		return err
	}
	var in releaseEdit
	if err := c.body(&in); err != nil {
		return err
	}
	var r api.Release
	if err := c.do(http.MethodPatch, p, nil, in.fields(), &r); err != nil {
		return err
	}
	return c.replyRelease(200, r)
}

func (c *call) deleteRelease() error {
	p, err := c.aRelease()
	if err != nil {
		return err
	}
	if err := c.do(http.MethodDelete, p, nil, nil, nil); err != nil {
		return err
	}
	return c.reply(204, nil)
}

func (c *call) assets() error {
	if c.r.PathValue("sub") != "assets" {
		return fail(http.StatusNotFound, "Hagane doesn't serve this part of Gitea's API.")
	}
	p, err := c.aRelease()
	if err != nil {
		return err
	}
	var r api.Release
	if err := c.get(p, nil, &r); err != nil {
		return err
	}
	g, err := c.as()
	if err != nil {
		return err
	}
	return c.reply(200, g.Release(r)["assets"])
}

// uploadAsset passes the form's file on as it arrives.
func (c *call) uploadAsset() error {
	p, err := c.aRelease()
	if err != nil {
		return err
	}
	name, body := c.query("name"), io.Reader(c.r.Body)
	if mr, err := c.r.MultipartReader(); err == nil {
		for {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				return fail(http.StatusBadRequest, "The form has no file named attachment.")
			}
			if err != nil {
				return fail(http.StatusBadRequest, "The form didn't arrive whole.")
			}
			if part.FormName() == "attachment" {
				if name == "" {
					name = part.FileName()
				}
				body = part
				break
			}
		}
	}
	r, err := c.request(http.MethodPost, p+"/assets", url.Values{"name": {name}}, body)
	if err != nil {
		return err
	}
	r.Header.Set("Content-Type", "application/octet-stream")
	r.ContentLength = -1
	var a api.ReleaseAsset
	if err := c.send(r, &a); err != nil {
		return err
	}
	var full api.Release
	if err := c.get(p, nil, &full); err != nil {
		return err
	}
	full.Assets = []api.ReleaseAsset{a}
	g, err := c.as()
	if err != nil {
		return err
	}
	return c.reply(201, g.Release(full)["assets"].([]obj)[0])
}

func (c *call) download() error {
	return c.pass(c.rpath("tags", c.r.PathValue("tag"), "release", "assets", c.r.PathValue("name")), nil)
}
