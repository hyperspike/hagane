package licences

import "testing"

func TestParse(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ in, out, key string }{
		{"MIT", "MIT", "mit"},
		{"mit or Apache-2.0", "mit OR Apache-2.0", "apache-2.0 or mit"},
		{"(Apache-2.0 OR MIT)", "Apache-2.0 OR MIT", "apache-2.0 or mit"},
		{"GPL-2.0+", "GPL-2.0-or-later", "gpl-2.0-or-later"},
		{"GPL-2.0-only WITH Classpath-exception-2.0", "GPL-2.0-only WITH Classpath-exception-2.0", "gpl-2.0-only with classpath-exception-2.0"},
		{"MIT AND (BSD-3-Clause OR Apache-2.0)", "MIT AND (BSD-3-Clause OR Apache-2.0)", "(apache-2.0 or bsd-3-clause) and mit"},
		{"(MIT OR ISC) OR Zlib", "MIT OR ISC OR Zlib", "isc or mit or zlib"},
		{"A AND B OR C", "A AND B OR C", "(a and b) or c"},
		{"LicenseRef-acme", "LicenseRef-acme", "licenseref-acme"},
	} {
		n, err := Parse(c.in)
		if err != nil {
			t.Errorf("%q: %v", c.in, err)
			continue
		}
		if n.String() != c.out || n.Key() != c.key {
			t.Errorf("%q: %q %q, want %q %q", c.in, n.String(), n.Key(), c.out, c.key)
		}
	}
	for _, bad := range []string{"", "MIT OR", "(MIT", "MIT)", "AND MIT", "MIT MIT", "SEE LICENSE IN x", "MIT WITH", "(MIT OR ISC) WITH X",
		"BSD*", "MIT WITH (X)"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func layer(level string, unlisted, unknown Action, rules ...Rule) Layer {
	return Layer{Level: level, Name: level, Unlisted: unlisted, Unknown: unknown, Rules: rules}
}

func TestDecide(t *testing.T) {
	t.Parallel()
	ent := layer("enterprise", Allow, Review, Rule{Licence: "GPL-3.0-only", Action: Deny, Note: "copyleft"}, Rule{Licence: "AGPL-3.0-only", Action: Deny})
	org := layer("org", Deny, Deny, Rule{Licence: "MIT", Action: Allow}, Rule{Licence: "Apache-2.0", Action: Allow},
		Rule{Licence: "GPL-3.0-only", Action: Allow}, Rule{Licence: "LGPL-2.1-only", Action: Review},
		Rule{Licence: "GPL-2.0-only WITH Classpath-exception-2.0", Action: Allow})
	p := Policy{ent, org}.Prepare()
	for _, c := range []struct {
		licence string
		want    Action
		kind    Kind
		level   string
	}{
		{"MIT", Allow, ByRule, "org"},
		{"BSD-3-Clause", Deny, ByUnlisted, "org"},
		{"GPL-3.0-only", Deny, ByRule, "enterprise"}, // the org's allow doesn't loosen the enterprise's deny
		{"MIT OR GPL-3.0-only", Allow, ByRule, "org"},
		{"GPL-3.0-only OR AGPL-3.0-only", Deny, ByRule, "enterprise"},
		{"MIT AND LGPL-2.1-only", Review, ByRule, "org"},
		{"MIT AND GPL-3.0-only", Deny, ByRule, "enterprise"},
		{"GPL-2.0-only WITH Classpath-exception-2.0", Allow, ByRule, "org"},
		{"GPL-2.0-only", Deny, ByUnlisted, "org"},
		{"Apache-2.0 WITH LLVM-exception", Allow, ByRule, "org"}, // Apache-2.0's own rule
		{"", Deny, ByUnknown, "org"},
		{"not an expression", Deny, ByUnknown, "org"},
	} {
		d := p.Decide(Dep{Key: "npm:x", Licence: c.licence})
		if d.Action != c.want || d.Kind != c.kind || d.Level != c.level {
			t.Errorf("%q: %+v, want %s by %s of %s", c.licence, d, c.want, c.kind, c.level)
		}
	}
	// An OR is satisfied only by a choice every layer allows: the
	// enterprise allows only ISC, the org only MIT.
	split := Policy{layer("enterprise", Deny, Allow, Rule{Licence: "ISC", Action: Allow}), layer("org", Deny, Allow, Rule{Licence: "MIT", Action: Allow})}.Prepare()
	if d := split.Decide(Dep{Licence: "MIT OR ISC"}); d.Action != Deny {
		t.Errorf("split OR: %+v", d)
	}
	// A rule for the whole expression decides it, in any order.
	whole := Policy{layer("org", Deny, Allow, Rule{Licence: "MIT OR Apache-2.0", Action: Review})}.Prepare()
	if d := whole.Decide(Dep{Licence: "(Apache-2.0 OR MIT)"}); d.Action != Review || d.Rule != "MIT OR Apache-2.0" {
		t.Errorf("whole: %+v", d)
	}
	// Exemptions are each layer's own.
	ex := ent
	ex.Ignored = []string{"npm:x"}
	p2 := Policy{ex, org}.Prepare()
	if d := p2.Decide(Dep{Key: "npm:x", Licence: "GPL-3.0-only"}); d.Action != Allow || d.Level != "org" {
		t.Errorf("ignored by the enterprise: %+v", d)
	}
	o2 := org
	o2.SkipDevelopment = true
	p3 := Policy{o2}.Prepare()
	if d := p3.Decide(Dep{Key: "npm:x", Licence: "BSD-3-Clause", Development: true}); d.Action != Allow || !d.Exempt {
		t.Errorf("development: %+v", d)
	}
	if d := p.Decide(Dep{Key: "maven:x", Licence: "GPL-3.0-only", Excluded: true}); d.Action != Allow || !d.Exempt {
		t.Errorf("excluded: %+v", d)
	}
	if d := (Policy{}).Decide(Dep{Licence: "GPL-3.0-only"}); d.Action != Allow || d.Kind != ByNone || d.Exempt {
		t.Errorf("no policy: %+v", d)
	}
	if r := p.Decide(Dep{Licence: "GPL-3.0-only"}).Reason(); r != "enterprise's policy denies GPL-3.0-only: copyleft" {
		t.Errorf("reason %q", r)
	}
}

func TestCheck(t *testing.T) {
	t.Parallel()
	l := Layer{Unlisted: Allow, Unknown: Review, Rules: []Rule{{Licence: "gpl-2.0+", Action: Deny, Note: " x "}}}
	if f, m := Check(&l); f != "" || l.Rules[0].Licence != "GPL-2.0-or-later" || l.Rules[0].Note != "x" {
		t.Fatalf("%s %s %+v", f, m, l)
	}
	for _, c := range []struct {
		l     Layer
		field string
	}{
		{Layer{Unlisted: "maybe", Unknown: Allow}, "unlisted"},
		{Layer{Unlisted: Allow, Unknown: ""}, "unknown"},
		{Layer{Unlisted: Allow, Unknown: Allow, Rules: []Rule{{Licence: "BSD", Action: "nope"}}}, "rules[0].action"},
		{Layer{Unlisted: Allow, Unknown: Allow, Rules: []Rule{{Licence: "MIT OR", Action: Deny}}}, "rules[0].licence"},
		{Layer{Unlisted: Allow, Unknown: Allow, Rules: []Rule{{Licence: "MIT OR ISC", Action: Deny}, {Licence: "isc or mit", Action: Allow}}}, "rules[1].licence"},
		{Layer{Unlisted: Allow, Unknown: Allow, Ignored: []string{"left-pad"}}, "ignored[0]"},
	} {
		if f, _ := Check(&c.l); f != c.field {
			t.Errorf("%+v: %q, want %q", c.l, f, c.field)
		}
	}
}
