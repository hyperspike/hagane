package server_test

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
)

// indexOf is an index of manifests, for amd64, then arm64.
func indexOf(manifests ...string) string {
	var out []string
	for i, m := range manifests {
		out = append(out, fmt.Sprintf(`{"mediaType":%q,"digest":%q,"size":%d,"platform":{"os":"linux","architecture":%q}}`,
			mtImage, digestOf(m), len(m), []string{"amd64", "arm64"}[i%2]))
	}
	return `{"schemaVersion":2,"mediaType":"` + mtIndex + `","manifests":[` + strings.Join(out, ",") + `]}`
}

// signatureOf is a manifest that refers to m.
func signatureOf(m, note string) string {
	return fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"artifactType":"application/x.signature","config":{"mediaType":"application/vnd.oci.empty.v1+json","digest":%q,"size":2},"layers":[],"subject":{"mediaType":%q,"digest":%q,"size":%d},"annotations":{"note":%q}}`,
		mtImage, digestOf("{}"), mtImage, digestOf(m), len(m), note)
}

func imageParam(name string) *client.PackageImageParam { return ptr(client.PackageImageParam(name)) }

// TestPackages: what was pushed, as the API lists it, to those who may see it.
func TestPackages(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	o := newOCI(t, h, 0)
	bob, dave := o.as(fixture.TokenBob), o.as(fixture.TokenDave)
	name := ociW + "/api"
	b := o.tok(fixture.TokenBob, pushTo(ociW), pushTo(name))
	amd, arm := o.push(b, name, "", "for amd64"), o.push(b, name, "", "for arm64")
	ix := indexOf(amd, arm)
	o.want("an index", o.send(b, "PUT", "/v2/"+name+"/manifests/v1", mtIndex, ix), 201)
	o.want("a second tag", o.send(b, "PUT", "/v2/"+name+"/manifests/latest", mtIndex, ix), 201)
	sig := signatureOf(ix, "signed")
	o.want("a signature", o.send(b, "PUT", "/v2/"+name+"/manifests/"+digestOf(sig), mtImage, sig), 201)
	o.push(b, ociW, "v9", "the repo's own")
	o.push(o.tok(fixture.TokenAlice, pushTo(ociS)), ociS, "v1", "public")

	repo, err := bob.GetRepositoryWithResponse(ctx, "acme", "widgets")
	want(t, "the repo", repo, err, 200)
	host := strings.TrimPrefix(o.url, "http://")
	if repo.JSON200.PackageName == nil || *repo.JSON200.PackageName != host+"/"+ociW {
		t.Errorf("package_name %v", repo.JSON200.PackageName)
	}
	ps, err := bob.ListPackagesWithResponse(ctx, "acme", "widgets", nil)
	want(t, "packages", ps, err, 200)
	if len(ps.JSON200.Items) != 2 {
		t.Fatalf("%+v", ps.JSON200.Items)
	}
	for _, p := range ps.JSON200.Items {
		if p.Image == "api" && (p.Name != host+"/"+name || p.TagCount != 2 || *p.LatestDigest != digestOf(ix)) {
			t.Errorf("%+v", p)
		}
	}
	for who, n := range map[string]int{fixture.TokenBob: 3, fixture.TokenDave: 1} {
		all, err := o.as(who).ListOrgPackagesWithResponse(ctx, "acme", nil)
		if want(t, "the org's", all, err, 200); len(all.JSON200.Items) != n {
			t.Errorf("%s sees %d of the org's packages, not %d", who, len(all.JSON200.Items), n)
		}
	}
	one, err := bob.ListOrgPackagesWithResponse(ctx, "acme", &client.ListOrgPackagesParams{Limit: ptr(client.LimitParam(1))})
	if want(t, "a page", one, err, 200); len(one.JSON200.Items) != 1 || one.JSON200.NextCursor == nil {
		t.Errorf("%+v", one.JSON200)
	}
	r, err := dave.ListPackagesWithResponse(ctx, "acme", "widgets", nil)
	want(t, "a private repo's, to one who can't see it", r, err, 404)
	o.credential(fixture.Bob, "bob-code", []string{"repo.metadata.read", "repo.contents.read"})
	r, err = o.as("bob-code").ListPackagesWithResponse(ctx, "acme", "widgets", nil)
	want(t, "with a token for code", r, err, 403)

	// The config counts one byte of two: distribution's Range says the same
	// of an upload with one byte and with none.
	// The index is the version; its platforms and signature are its.
	vs, err := bob.ListPackageVersionsWithResponse(ctx, "acme", "widgets", &client.ListPackageVersionsParams{Image: imageParam("api")})
	want(t, "versions", vs, err, 200)
	if len(vs.JSON200.Items) != 1 {
		t.Fatalf("%+v", vs.JSON200.Items)
	}
	v := vs.JSON200.Items[0]
	if v.Digest != digestOf(ix) || len(v.Tags) != 2 || v.Size != int64(1+len("for amd64")+len("for arm64")) || v.PushedBy == nil || v.PushedBy.Login != "bob" || v.Run != nil {
		t.Errorf("%+v", v)
	}
	d, err := bob.GetPackageVersionWithResponse(ctx, "acme", "widgets", digestOf(ix), &client.GetPackageVersionParams{Image: imageParam("api")})
	want(t, "the version", d, err, 200)
	if p := d.JSON200.Platforms; len(p) != 2 || p[0].Platform != "linux/amd64" || p[1].Platform != "linux/arm64" {
		t.Errorf("platforms %+v", p)
	}
	if x := d.JSON200.Referrers; len(x) != 1 || x[0].Digest != digestOf(sig) || x[0].ArtifactType != "application/x.signature" {
		t.Errorf("referrers %+v", x)
	}
	// Browsers escape the digest's colon.
	for at, c := range map[string]int{strings.Replace(digestOf(ix), ":", "%3A", 1): 200, "sha256%3Ashort": 400} {
		r, _ := http.NewRequest("GET", o.url+"/api/v1/repos/acme/widgets/packages/versions/"+at+"?image=api", nil)
		r.Header.Set("Authorization", "Bearer "+fixture.TokenBob)
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != c {
			t.Errorf("%s: %d, not %d", at, res.StatusCode, c)
		}
	}
	// Without the storage registry, the rest is still there.
	o.faults.set(func(*http.Request, *http.Response) error { return errors.New("away") })
	d, err = bob.GetPackageVersionWithResponse(ctx, "acme", "widgets", digestOf(ix), &client.GetPackageVersionParams{Image: imageParam("api")})
	want(t, "the version", d, err, 200)
	o.faults.set(nil)
	d, err = bob.GetPackageVersionWithResponse(ctx, "acme", "widgets", digestOf(ix), nil)
	want(t, "another package's version", d, err, 404)
	ts, err := bob.ListPackageTagsWithResponse(ctx, "acme", "widgets", &client.ListPackageTagsParams{Image: imageParam("api")})
	if want(t, "tags", ts, err, 200); len(ts.JSON200.Items) != 2 || ts.JSON200.Items[0].MovedBy.Login != "bob" {
		t.Errorf("%+v", ts.JSON200.Items)
	}
	ts, err = bob.ListPackageTagsWithResponse(ctx, "acme", "widgets", &client.ListPackageTagsParams{Image: imageParam("nothing")})
	want(t, "no package's tags", ts, err, 404)

	// A server without a registry lists what there is, under no name.
	off, err := h.as(fixture.TokenBob).GetRepositoryWithResponse(ctx, "acme", "widgets")
	if want(t, "no registry", off, err, 200); off.JSON200.PackageName != nil {
		t.Errorf("package_name %v", *off.JSON200.PackageName)
	}
}

// TestPackageDelete: a version goes with what only it kept, its layers stop
// counting, and the storage registry forgets it.
func TestPackageDelete(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	o := newOCI(t, h, 0)
	alice, bob := o.as(fixture.TokenAlice), o.as(fixture.TokenBob)
	name, inner := ociW+"/api", "r/"+fixture.RepoWidgets+"/api"
	b := o.tok(fixture.TokenBob, pushTo(name), pushTo(ociW+"/tmp"))
	amd, arm, tagged := o.push(b, name, "", "layer amd"), o.push(b, name, "", "layer arm"), o.push(b, name, "keep", "tagged")
	shared := o.push(b, name, "", "in both")
	first, second := indexOf(amd, arm, tagged, shared), indexOf(shared)
	o.want("an index", o.send(b, "PUT", "/v2/"+name+"/manifests/v1", mtIndex, first), 201)
	o.want("another", o.send(b, "PUT", "/v2/"+name+"/manifests/v2", mtIndex, second), 201)
	sig := signatureOf(first, "a")
	o.want("a signature", o.send(b, "PUT", "/v2/"+name+"/manifests/"+digestOf(sig), mtImage, sig), 201)
	of := signatureOf(sig, "b")
	o.want("one of the signature", o.send(b, "PUT", "/v2/"+name+"/manifests/"+digestOf(of), mtImage, of), 201)
	in := &client.DeletePackageVersionParams{Image: imageParam("api")}

	r, err := bob.DeletePackageVersionWithResponse(ctx, "acme", "widgets", digestOf(first), in)
	want(t, "a writer deletes", r, err, 403)
	r, err = alice.DeletePackageVersionWithResponse(ctx, "acme", "widgets", digestOf(arm), in)
	if want(t, "a platform", r, err, 409); code(t, r.Body) != "in_index" {
		t.Errorf("%s", r.Body)
	}
	used := func() int64 {
		t.Helper()
		s, err := bob.GetPackageSettingsWithResponse(ctx, "acme", "widgets")
		want(t, "settings", s, err, 200)
		return s.JSON200.Used
	}
	before := used()
	r, err = alice.DeletePackageVersionWithResponse(ctx, "acme", "widgets", digestOf(first), in)
	want(t, "an admin deletes", r, err, 204)
	gone := []string{first, amd, arm, sig, of}
	for _, m := range gone {
		o.want("deleted", o.send(b, "GET", "/v2/"+name+"/manifests/"+digestOf(m), "", ""), 404)
	}
	for _, m := range []string{tagged, shared, second} {
		o.want("kept", o.send(b, "GET", "/v2/"+name+"/manifests/"+digestOf(m), "", ""), 200)
	}
	o.want("its tag", o.send(b, "GET", "/v2/"+name+"/manifests/v1", "", ""), 404)
	// Nobody downloads its layer, but a push that starts now needn't send it.
	at := "/v2/" + name + "/blobs/" + digestOf("layer amd")
	o.want("its layer", o.send(b, "GET", at, "", ""), 404)
	o.want("its layer, to a pusher", o.send(b, "HEAD", at, "", ""), 200)
	o.want("its layer, to a reader", o.send(o.tok(fixture.TokenDave, pushTo(name)), "HEAD", at, "", ""), 404)
	o.exec(`UPDATE package_blobs SET freed_at = freed_at - interval '61 minutes'`)
	o.want("its layer, later", o.send(b, "HEAD", at, "", ""), 404)
	o.want("a layer others have", o.send(b, "GET", "/v2/"+name+"/blobs/"+digestOf("{}"), "", ""), 200)
	freed := int64(len("layer amd") + len("layer arm"))
	for _, m := range gone {
		freed += int64(len(m))
	}
	if got := before - used(); got != freed {
		t.Errorf("freed %d, not %d", got, freed)
	}
	if n := o.n(`SELECT count(*) FROM audit_log WHERE event = 'package.deleted' AND detail->>'count' = '5'`); n != 1 {
		t.Errorf("%d audit records", n)
	}
	r, err = alice.DeletePackageVersionWithResponse(ctx, "acme", "widgets", digestOf(first), in)
	want(t, "again", r, err, 404)

	// The storage registry has them for an hour.
	garbage := func() {
		t.Helper()
		if err := o.srv.PackageGarbage(ctx); err != nil {
			t.Fatal(err)
		}
	}
	garbage()
	if c := o.stored(inner, digestOf(amd)); c != 200 {
		t.Errorf("deleted at once: %d", c)
	}
	// Pushed again meanwhile, it stays.
	o.push(b, name, "back", "layer amd")
	o.exec(`UPDATE package_garbage SET due_at = '-infinity'`)
	garbage()
	if n := o.n(`SELECT count(*) FROM package_garbage`); n != 0 || o.stored(inner, digestOf(amd)) != 200 || o.stored(inner, digestOf(arm)) != 404 {
		t.Errorf("%d left, amd %d, arm %d", n, o.stored(inner, digestOf(amd)), o.stored(inner, digestOf(arm)))
	}

	// Pushed again as it's being deleted, it's put there after.
	r, err = alice.DeletePackageVersionWithResponse(ctx, "acme", "widgets", digestOf(amd), in)
	want(t, "delete", r, err, 204)
	o.want("its layer", o.blob(b, name, "layer amd"), 201)
	o.exec(`UPDATE package_garbage SET due_at = '-infinity'`)
	pushed := make(chan ociAnswer, 1)
	o.faults.set(func(r *http.Request, _ *http.Response) error {
		if r.Method == "DELETE" {
			go func() { pushed <- o.send(b, "PUT", "/v2/"+name+"/manifests/back", mtImage, amd) }()
			select {
			case a := <-pushed:
				t.Errorf("a push didn't wait: %d", a.code)
				pushed <- a
			case <-time.After(300 * time.Millisecond):
			}
		}
		return nil
	})
	garbage()
	o.want("the push", <-pushed, 201)
	o.faults.set(nil)
	o.want("a pull", o.send(b, "GET", "/v2/"+name+"/manifests/back", "", ""), 200)

	// One that fails doesn't hold up the rest.
	for _, m := range []string{"x", "y"} {
		o.push(b, ociW+"/tmp", m, m)
	}
	p, err := alice.DeletePackageWithResponse(ctx, "acme", "widgets", &client.DeletePackageParams{Image: imageParam("tmp")})
	want(t, "a whole package", p, err, 204)
	if n := o.n(`SELECT count(*) FROM packages WHERE image = 'tmp'`); n != 0 {
		t.Error("the package is still there")
	}
	o.exec(`UPDATE package_garbage SET due_at = '-infinity'`)
	failed := false
	o.faults.set(func(r *http.Request, _ *http.Response) error {
		if r.Method == "DELETE" && !failed {
			failed = true
			return errors.New("away")
		}
		return nil
	})
	if o.srv.PackageGarbage(ctx) == nil || o.n(`SELECT count(*) FROM package_garbage WHERE due_at > $1`, fixture.Now) != 1 || o.n(`SELECT count(*) FROM package_garbage`) != 1 {
		t.Error("a failure isn't tried again later, or held up the rest")
	}
	o.faults.set(nil)
	p, err = alice.DeletePackageWithResponse(ctx, "acme", "widgets", &client.DeletePackageParams{Image: imageParam("tmp")})
	want(t, "again", p, err, 404)

	// A push that was told a layer is there still finds it, though the last
	// image with it was deleted meanwhile; and it counts again.
	b = o.tok(fixture.TokenBob, pushTo(ociW+"/base"))
	last := o.push(b, ociW+"/base", "one", "shared layer")
	before = used()
	base := &client.DeletePackageParams{Image: imageParam("base")}
	p, err = alice.DeletePackageWithResponse(ctx, "acme", "widgets", base)
	want(t, "the last with it", p, err, 204)
	if n := used(); n >= before {
		t.Errorf("%d bytes still count, of %d", n, before)
	}
	o.want("the push it raced", o.send(b, "PUT", "/v2/"+ociW+"/base/manifests/one", mtImage, last), 201)
	if n := used(); n != before {
		t.Errorf("%d bytes count, not %d", n, before)
	}
	p, err = alice.DeletePackageWithResponse(ctx, "acme", "widgets", base)
	want(t, "again", p, err, 204)

	// What refers to an image that isn't here is a version of its own.
	alone := strings.Replace(last, "{", `{"subject":{"mediaType":"`+mtImage+`","digest":"sha256:`+strings.Repeat("0", 64)+`","size":1},`, 1)
	o.want("a signature alone", o.send(b, "PUT", "/v2/"+ociW+"/base/manifests/"+digestOf(alone), mtImage, alone), 201)
	vs, err := alice.ListPackageVersionsWithResponse(ctx, "acme", "widgets", &client.ListPackageVersionsParams{Image: imageParam("base")})
	if want(t, "its versions", vs, err, 200); len(vs.JSON200.Items) != 1 {
		t.Errorf("%+v", vs.JSON200.Items)
	}

	// A legal hold keeps it all.
	o.exec(`INSERT INTO legal_holds (enterprise_id, scope, org_id, repo_name, repo_ids, reason, created_by, created_at) SELECT enterprise_id, 'repo', org_id, name, ARRAY[id], 'x', $2, now() FROM repos WHERE id = $1`, fixture.RepoWidgets, fixture.Alice)
	for what, f := range map[string]func() (int, []byte, error){
		"a version": func() (int, []byte, error) {
			r, err := alice.DeletePackageVersionWithResponse(ctx, "acme", "widgets", digestOf(second), in)
			return r.StatusCode(), r.Body, err
		},
		"the package": func() (int, []byte, error) {
			r, err := alice.DeletePackageWithResponse(ctx, "acme", "widgets", &client.DeletePackageParams{Image: imageParam("api")})
			return r.StatusCode(), r.Body, err
		},
		"a tag": func() (int, []byte, error) {
			r, err := alice.DeletePackageTagWithResponse(ctx, "acme", "widgets", "v2", &client.DeletePackageTagParams{Image: imageParam("api")})
			return r.StatusCode(), r.Body, err
		},
	} {
		if c, body, err := f(); err != nil || c != 409 || code(t, body) != "held" {
			t.Errorf("%s under a hold: %d %s %v", what, c, body, err)
		}
	}
}

// TestPackageTags: an agent's image gets a real tag only by a person's
// approval, and an immutable tag stays where it is.
func TestPackageTags(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	o := newOCI(t, h, 0)
	alice, bob, agent := o.as(fixture.TokenAlice), o.as(fixture.TokenBob), o.as(fixture.TokenAgentBob)
	b, a := o.tok(fixture.TokenBob, pushTo(ociW)), o.tok(fixture.TokenAgentBob, pushTo(ociW))
	old := o.push(b, ociW, "v1.0", "bob's")
	made := o.push(a, ociW, "", "the agent's")
	o.want("its own tag", o.send(a, "PUT", "/v2/"+ociW+"/manifests/agent-fix", mtImage, made), 201)
	for _, tag := range []string{"v1.0", "latest", "Agent-x", "agent"} {
		x := o.want("a tag that isn't", o.send(a, "PUT", "/v2/"+ociW+"/manifests/"+tag, mtImage, made), 403)
		if !strings.Contains(x.body, "setPackageTag") {
			t.Errorf("it isn't told how: %s", x.body)
		}
	}
	v, err := bob.GetPackageVersionWithResponse(ctx, "acme", "widgets", digestOf(made), nil)
	want(t, "the agent's", v, err, 200)
	if p := v.JSON200; p.PushedBy == nil || p.PushedBy.Kind != "agent" || p.OnBehalfOf == nil || p.OnBehalfOf.Login != "bob" {
		t.Errorf("%+v", p)
	}

	to := client.SetPackageTag{Digest: digestOf(made)}
	r, err := agent.SetPackageTagWithResponse(ctx, "acme", "widgets", "v1.2.0", nil, to)
	want(t, "the agent asks", r, err, 202)
	id := r.JSON202.Id
	o.want("not yet", o.send(b, "GET", "/v2/"+ociW+"/manifests/v1.2.0", "", ""), 404)
	ok, err := bob.ApproveApprovalWithResponse(ctx, id, client.ApprovalDecision{})
	want(t, "bob approves", ok, err, 200)
	with := &client.SetPackageTagParams{ApprovalId: approvalHeader(id.String())}
	r, err = agent.SetPackageTagWithResponse(ctx, "acme", "widgets", "v1.2.0", with, client.SetPackageTag{Digest: digestOf(old)})
	want(t, "another image", r, err, 403)
	r, err = agent.SetPackageTagWithResponse(ctx, "acme", "widgets", "v1.2.0", with, to)
	want(t, "what was approved", r, err, 200)
	if x := o.want("promoted", o.send(b, "GET", "/v2/"+ociW+"/manifests/v1.2.0", "", ""), 200); x.body != made {
		t.Error("another image")
	}

	// Immutable tags.
	set := func(c *client.ClientWithResponses, code int, tags ...string) *client.SetPackageSettingsResponse {
		t.Helper()
		r, err := c.SetPackageSettingsWithResponse(ctx, "acme", "widgets", nil, client.SetPackageSettings{ImmutableTags: tags})
		want(t, "settings", r, err, code)
		return r
	}
	set(bob, 403, "v*")
	if s := set(alice, 200, "v*", "v*", "r?.x"); !slices.Equal(s.JSON200.ImmutableTags, []string{"v*", "r?.x"}) {
		t.Errorf("%v", s.JSON200.ImmutableTags)
	}
	next := o.push(b, ociW, "", "next")
	push := func(tag, m string) int {
		return o.send(b, "PUT", "/v2/"+ociW+"/manifests/"+tag, mtImage, m).code
	}
	for _, x := range []struct {
		tag, m string
		code   int
	}{{"v1.0", next, 403}, {"v1.0", old, 201}, {"v3", next, 201}, {"v3", old, 403}, {"latest", old, 201}, {"latest", next, 201},
		{"r1.x", old, 201}, {"r1.x", next, 403}, {"r1-x", old, 201}, {"r1-x", next, 201}, {"xv1", old, 201}, {"xv1", next, 201}} {
		if c := push(x.tag, x.m); c != x.code {
			t.Errorf("%s: %d, not %d", x.tag, c, x.code)
		}
	}
	r, err = alice.SetPackageTagWithResponse(ctx, "acme", "widgets", "v1.0", nil, client.SetPackageTag{Digest: digestOf(next)})
	if want(t, "an admin moves it", r, err, 409); code(t, r.Body) != "immutable" {
		t.Errorf("%s", r.Body)
	}
	r, err = bob.SetPackageTagWithResponse(ctx, "acme", "widgets", "v1.0", nil, client.SetPackageTag{Digest: digestOf(old)})
	if want(t, "where it is", r, err, 200); !r.JSON200.Immutable {
		t.Errorf("%+v", r.JSON200)
	}
	r, err = bob.SetPackageTagWithResponse(ctx, "acme", "widgets", "v5", nil, client.SetPackageTag{Digest: digestOf("nothing")})
	want(t, "no such version", r, err, 404)
	d, err := bob.DeletePackageTagWithResponse(ctx, "acme", "widgets", "v1.0", nil)
	want(t, "a writer deletes it", d, err, 403)
	d, err = alice.DeletePackageTagWithResponse(ctx, "acme", "widgets", "v1.0", nil)
	want(t, "an admin deletes it", d, err, 204)
	o.want("its image", o.send(b, "GET", "/v2/"+ociW+"/manifests/"+digestOf(old), "", ""), 200)
	bad, err := alice.SetPackageSettingsWithResponse(ctx, "acme", "widgets", nil, client.SetPackageSettings{ImmutableTags: []string{"v(1|2)"}})
	want(t, "a regular expression", bad, err, 400)
	del, err := agent.DeletePackageTagWithResponse(ctx, "acme", "widgets", "v3", nil)
	want(t, "an agent deletes", del, err, 403) // bob may not either
	if n := o.n(`SELECT count(*) FROM audit_log WHERE event IN ('package.tagged', 'package.untagged', 'package.settings.updated')`); n < 5 {
		t.Errorf("%d audit records", n)
	}
	// An archived repo's packages are read, not changed.
	o.exec(`UPDATE repos SET archived = true WHERE id = $1`, fixture.RepoWidgets)
	r, err = bob.SetPackageTagWithResponse(ctx, "acme", "widgets", "v6", nil, client.SetPackageTag{Digest: digestOf(old)})
	want(t, "archived", r, err, 409)
}

// TestPackageRetention: with no rules nothing goes; an org's default and a
// repo's own rules delete old untagged versions and old tags, but never an
// immutable tag, the newest kept, a version an index needs, or anything
// under a legal hold; each image's batch is audited.
func TestPackageRetention(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	o := newOCI(t, h, 0)
	alice, bob := o.as(fixture.TokenAlice), o.as(fixture.TokenBob)
	name := ociW + "/api"
	b := o.tok(fixture.TokenBob, pushTo(name))
	old, fresh, kept := o.push(b, name, "", "old"), o.push(b, name, "", "fresh"), o.push(b, name, "v1", "kept")
	plat := o.push(b, name, "", "a platform")
	idx := indexOf(plat)
	o.want("an index", o.send(b, "PUT", "/v2/"+name+"/manifests/release", mtIndex, idx), 201)
	var agents []string
	for i := 1; i <= 3; i++ {
		agents = append(agents, o.push(b, name, "agent-"+fmt.Sprint(i), "agent "+fmt.Sprint(i)))
	}
	o.want("a tag no rule matches", o.send(b, "PUT", "/v2/"+name+"/manifests/keepme", mtImage, imageOf("{}", "fresh")), 201)
	// Everything but fresh was pushed and tagged a month ago; agent-3 is the newest agent tag.
	o.exec(`UPDATE package_manifests SET created_at = created_at - interval '30 days' WHERE digest <> $1`, digestOf(fresh))
	o.exec(`UPDATE package_tags SET moved_at = moved_at - interval '30 days' - make_interval(secs => CASE tag WHEN 'agent-3' THEN 0 WHEN 'agent-2' THEN 1 ELSE 2 END)`)
	retain := func() int64 {
		t.Helper()
		n, err := o.srv.RetainPackages(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := retain(); n != 0 {
		t.Fatalf("no rules, yet %d went", n)
	}

	rules := client.PackageRetention{UntaggedDays: ptr(14), Tags: &[]client.PackageTagRule{{Pattern: "agent-*", OlderThanDays: 7, Keep: ptr(1)}, {Pattern: "v*", OlderThanDays: 1}}}
	if r, err := bob.SetOrgPackageSettingsWithResponse(ctx, "acme", client.OrgPackageSettings{Retention: rules}); err != nil || r.StatusCode() != 403 {
		t.Fatalf("a member sets the org's: %v %d", err, r.StatusCode())
	}
	bad := client.PackageRetention{Tags: &[]client.PackageTagRule{{Pattern: "a(b)", OlderThanDays: 1}}}
	if r, err := alice.SetOrgPackageSettingsWithResponse(ctx, "acme", client.OrgPackageSettings{Retention: bad}); err != nil || r.StatusCode() != 400 {
		t.Fatalf("a bad pattern: %v %d", err, r.StatusCode())
	}
	if r, err := alice.SetOrgPackageSettingsWithResponse(ctx, "acme", client.OrgPackageSettings{Retention: rules}); err != nil || r.StatusCode() != 200 ||
		r.JSON200.Retention.UntaggedDays == nil || *r.JSON200.Retention.UntaggedDays != 14 {
		t.Fatalf("the org's: %v %d %s", err, r.StatusCode(), r.Body)
	}
	// The repo opts out with rules of its own that delete nothing, and
	// keeps v* tags immutable.
	r, err := alice.SetPackageSettingsWithResponse(ctx, "acme", "widgets", nil, client.SetPackageSettings{ImmutableTags: []string{"v*"},
		RetentionFrom: ptr(client.SetPackageSettingsRetentionFromRepo), Retention: &client.PackageRetention{}})
	if err != nil || r.StatusCode() != 200 || r.JSON200.RetentionFrom != client.PackageSettingsRetentionFromRepo {
		t.Fatalf("the repo's: %v %d %s", err, r.StatusCode(), r.Body)
	}
	if n := retain(); n != 0 {
		t.Fatalf("the repo's own rules delete nothing, yet %d went", n)
	}
	// A hold keeps everything.
	r, err = alice.SetPackageSettingsWithResponse(ctx, "acme", "widgets", nil, client.SetPackageSettings{ImmutableTags: []string{"v*"}})
	if err != nil || r.StatusCode() != 200 || r.JSON200.RetentionFrom != client.PackageSettingsRetentionFromOrg || r.JSON200.Retention.UntaggedDays == nil || *r.JSON200.Retention.UntaggedDays != 14 {
		t.Fatalf("the org's again: %v %d %s", err, r.StatusCode(), r.Body)
	}
	o.exec(`INSERT INTO legal_holds (enterprise_id, scope, org_id, repo_name, repo_ids, reason, created_by, created_at) SELECT enterprise_id, 'repo', org_id, name, ARRAY[id], 'x', $2, now() FROM repos WHERE id = $1`, fixture.RepoWidgets, fixture.Alice)
	if n := retain(); n != 0 {
		t.Fatalf("held, yet %d went", n)
	}
	o.exec(`UPDATE legal_holds SET released_at = now(), released_by = $1`, fixture.Alice)

	// agent-1 and agent-2 go (agent-3 is the newest), then the untagged:
	// old and what agent-1 and agent-2 named; fresh is too new, kept has
	// v1, which is immutable, and the platform goes only with its index,
	// which is tagged.
	if n := retain(); n != 5 {
		t.Fatalf("%d went, not 5", n)
	}
	for _, ref := range []string{"agent-1", "agent-2", digestOf(old), digestOf(agents[0]), digestOf(agents[1])} {
		o.want("gone "+ref, o.send(b, "GET", "/v2/"+name+"/manifests/"+ref, "", ""), 404)
	}
	for _, ref := range []string{"agent-3", "keepme", "v1", "release", digestOf(fresh), digestOf(kept), digestOf(plat), digestOf(agents[2])} {
		o.want("kept "+ref, o.send(b, "GET", "/v2/"+name+"/manifests/"+ref, "", ""), 200)
	}
	if n := o.n(`SELECT count(*) FROM audit_log WHERE event = 'package.expired' AND actor_kind = 'system' AND detail->>'count' = '3'
		AND detail->'tags' = '["agent-1", "agent-2"]' AND detail->'package'->>'image' = 'api'`); n != 1 {
		t.Errorf("%d audit records", n)
	}
	if n := retain(); n != 0 {
		t.Fatalf("again, %d went", n)
	}
}

// TestRegistryCollectionWindow: while the window is open pushes wait with
// 503 and pulls go on.
func TestRegistryCollectionWindow(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	o := newOCI(t, h, 0)
	name := ociW + "/win"
	b := o.tok(fixture.TokenBob, pushTo(name))
	m := o.push(b, name, "v1", "before")
	if err := o.srv.SetCollectionWindow(ctx, fixture.Now.Add(time.Hour), "test"); err != nil {
		t.Fatal(err)
	}
	a := o.want("an upload", o.send(b, "POST", "/v2/"+name+"/blobs/uploads/", "", ""), 503)
	if a.head.Get("Retry-After") == "" || !strings.Contains(a.body, "UNAVAILABLE") {
		t.Fatalf("%v %s", a.head, a.body)
	}
	o.want("a manifest", o.send(b, "PUT", "/v2/"+name+"/manifests/v2", mtImage, m), 503)
	o.want("a pull", o.send(b, "GET", "/v2/"+name+"/manifests/v1", "", ""), 200)
	if err := o.srv.SetCollectionWindow(ctx, time.Time{}, "test"); err != nil {
		t.Fatal(err)
	}
	o.want("after", o.send(b, "PUT", "/v2/"+name+"/manifests/v2", mtImage, m), 201)
}
