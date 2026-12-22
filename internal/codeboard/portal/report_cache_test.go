package portal

import "testing"

func TestETagMatch(t *testing.T) {
	const etag = `W/"g.1.2.3.json"`
	for header, want := range map[string]bool{
		"":                                 false,
		etag:                               true,
		`"g.1.2.3.json"`:                   true, // weak comparison ignores W/
		`W/"other", W/"g.1.2.3.json"`:      true,
		` W/"other" ,  "g.1.2.3.json"  `:   true,
		"*":                                true,
		`W/"g.1.2.3.md"`:                   false,
		`W/"g.1.2.3.json`:                  false,
		`W/"g.1.2.3.json", W/"g.1.2.4.md"`: true,
	} {
		if got := etagMatch(header, etag); got != want {
			t.Errorf("etagMatch(%q) = %v, want %v", header, got, want)
		}
	}
	if c := reportCache("", "json", "*"); c.etag != "" || c.notModified {
		t.Errorf("untagged report cacheable: %+v", c)
	}
	if c := reportCache("g.1.2.3", "md", `W/"g.1.2.3.json"`); c.etag != `W/"g.1.2.3.md"` || c.notModified {
		t.Errorf("markdown matched by the json tag: %+v", c)
	}
}
