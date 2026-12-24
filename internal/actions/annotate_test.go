package actions

import "testing"

func TestParseCommand(t *testing.T) {
	for in, want := range map[string]annotation{
		"::error file=a.go,line=3,col=2,endColumn=5,title=Vet%3A x::unused %25 x": {level: "failure", path: "a.go", start: 3, end: 3,
			startCol: 2, endCol: 5, title: "Vet: x", message: "unused % x"},
		"  ::warning file=./b/c.ts,line=1,endLine=4::two%0Alines": {level: "warning", path: "b/c.ts", start: 1, end: 4, message: "two\nlines"},
		"::notice::the whole run":                                {level: "notice", message: "the whole run"},
		"::warning line=7::no file, so no line":                  {level: "warning", message: "no file, so no line"},
		"::error file=a.go,line=9,endLine=2::end before start":   {level: "failure", path: "a.go", start: 9, end: 9, message: "end before start"},
	} {
		got, ok := parseCommand(in)
		if !ok || got != want {
			t.Errorf("%q: %+v %v", in, got, ok)
		}
	}
	for _, in := range []string{"plain", "::set-output name=x::y", "::error::", "::debug::x", ":: error::x", "error::x"} {
		if a, ok := parseCommand(in); ok {
			t.Errorf("%q read as %+v", in, a)
		}
	}
	as := annotationsIn(10, []string{"a", "::error::x", "b", "::notice::y"})
	if len(as) != 2 || as[0].line != 11 || as[1].line != 13 {
		t.Errorf("annotationsIn: %+v", as)
	}
}
