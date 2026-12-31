package refs

import (
	"fmt"
	"strings"
	"syscall"
	"testing"
	"time"
)

const base = "https://hagane.example"

func show(src string, f Found) string {
	var out []string
	for _, r := range f.Refs {
		s := fmt.Sprintf("%s/%s#%d", r.Owner, r.Repo, r.Number)
		if r.Owner == "" {
			s = fmt.Sprintf("#%d", r.Number)
		}
		if r.Closes {
			s = "closes " + s
		}
		out = append(out, s)
	}
	for _, m := range f.Mentions {
		s := "@" + m.Login
		if m.Team != "" {
			s += "/" + m.Team
		}
		if src[m.Start:m.End] != s {
			s += " misplaced: " + src[m.Start:m.End]
		}
		out = append(out, s)
	}
	return strings.Join(out, ", ")
}

func TestMarkdown(t *testing.T) {
	for _, c := range []struct{ name, src, want string }{
		{"issue", "See #12.", "#12"},
		{"pull", "See !12", "#12"},
		{"another repo", "acme/widgets#3, and acme/a.b-c#4", "acme/widgets#3, acme/a.b-c#4"},
		{"brackets and emphasis", "(#1) [#2] **#3** _#4_", "#1, #2, #3, #4"},
		{"our URL", "at https://hagane.example/acme/widgets/issues/7 now", "acme/widgets#7"},
		{"our URL with a fragment", "https://hagane.example/acme/widgets/pulls/7#comment-x", "acme/widgets#7"},
		{"another site", "https://github.com/acme/widgets/issues/7 https://x.com/a/b#12 https://x.com/@bob", ""},
		{"not a number", "#0 #abc #1a # 1 x#5 &#35; #12_", ""},
		{"escaped", `\#12 \@bob`, ""},
		{"code", "`#1` and\n\n```\nfixes #2 @bob\n```\n\n    #3\n", ""},
		{"links", "[#1](https://x.com) <https://hagane.example/acme/widgets/issues/7>", ""},
		{"html", "<!-- fixes #1 @bob -->\n\n<b title=\"#2\">x</b>", ""},
		{"lists and tables", "- [ ] #1\n- [x] #2\n\n| a |\n|---|\n| #3 |\n", "#1, #2, #3"},

		{"closing words", "close #1 closes #2 closed #3 fix #4 fixes #5 fixed #6 resolve #7 resolves #8 resolved #9",
			"closes #1, closes #2, closes #3, closes #4, closes #5, closes #6, closes #7, closes #8, closes #9"},
		{"any case, a colon", "FIXES: #1\n\nCloses acme/widgets#2", "closes #1, closes acme/widgets#2"},
		{"closing URL", "Fixes https://hagane.example/acme/widgets/issues/7", "closes acme/widgets#7"},
		{"only the next one", "Fixes #1, #2 and #3", "closes #1, #2, #3"},
		{"not closing", "prefixes #1. closing #2. fix the #3. reopens #4. bug-fix #5", "#1, #2, #3, #4, #5"},
		{"code between", "fixes `x` #1", "#1"},

		{"people", "@bob and (@Alice-2), thanks @dan.m.", "@bob, @Alice-2, @dan.m"},
		{"a team", "cc @acme/core-team", "@acme/core-team"},
		{"not a mention", "bob@example.com @ @- foo@bar @bob@example.com", ""},
		{"underscores", "@bob_smith and #1_2", "@bob_smith"},
		{"unicode", "é @bob – #4 ü", "#4, @bob"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := show(c.src, Markdown(c.src, base)); got != c.want {
				t.Errorf("%q:\n got %s\nwant %s", c.src, got, c.want)
			}
		})
	}
}

// TestText: a commit message is not Markdown.
func TestText(t *testing.T) {
	src := "Fix the tray\n\n    Fixes #4 `closes #5` @bob\n"
	if got, want := show(src, Text(src, base)), "closes #4, closes #5, @bob"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestLimits(t *testing.T) {
	f := Markdown(strings.Repeat("#1 @bob ", 200), base)
	if len(f.Refs) != MaxRefs || len(f.Mentions) != MaxMentions {
		t.Errorf("%d refs, %d mentions", len(f.Refs), len(f.Mentions))
	}
	// The longest body, made to backtrack. CPU time, not the wall clock:
	// a busy machine stretches the one but not the other. Each takes a few
	// milliseconds; a scan that reads the rest of the body from every place
	// a reference may open took 600ms ("((a", no spaces) and more on CI.
	for _, s := range []string{"a.", "((a", "@a.", "a/", "fixes ", "https://hagane.example/a/"} {
		start := cpuTime(t)
		Markdown(strings.Repeat(s, 65536/len(s)), base)
		if d := cpuTime(t) - start; d > 200*time.Millisecond {
			t.Errorf("%q took %s of CPU", s, d)
		}
	}
}

// cpuTime is the CPU the process has used, user and system.
func cpuTime(t *testing.T) time.Duration {
	t.Helper()
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		t.Fatal(err)
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

// FuzzMarkdown: offsets always hold, whatever the text.
func FuzzMarkdown(f *testing.F) {
	f.Add("fixes #1 @bob/x https://hagane.example/a/b/issues/3")
	f.Fuzz(func(t *testing.T, src string) {
		got := Markdown(src, base)
		for _, r := range got.Refs {
			if !strings.HasSuffix(src[r.Start:r.End], fmt.Sprint(r.Number)) {
				t.Fatalf("%q: %+v", src, r)
			}
		}
		for _, m := range got.Mentions {
			if src[m.Start] != '@' {
				t.Fatalf("%q: %+v", src, m)
			}
		}
	})
}
