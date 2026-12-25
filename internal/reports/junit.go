package reports

import (
	"bytes"
	"encoding/xml"
	"io"
	"strconv"
	"strings"
)

type junitSuite struct {
	File   string       `xml:"file,attr"`
	Suites []junitSuite `xml:"testsuite"`
	Cases  []junitCase  `xml:"testcase"`
}

type junitCase struct {
	Name      string        `xml:"name,attr"`
	Class     string        `xml:"classname,attr"`
	File      string        `xml:"file,attr"`
	Line      string        `xml:"line,attr"`
	Time      string        `xml:"time,attr"`
	Failures  []junitResult `xml:"failure"`
	Errors    []junitResult `xml:"error"`
	Skipped   *struct{}     `xml:"skipped"`
	SystemOut string        `xml:"system-out"`
	SystemErr string        `xml:"system-err"`
}

type junitResult struct {
	Message string `xml:"message,attr"`
	Type    string `xml:"type,attr"`
	Text    string `xml:",chardata"`
}

// ParseJUnit reads a JUnit XML report: a <testsuites> or a <testsuite>.
func ParseJUnit(b []byte) (*Tests, error) {
	d := xml.NewDecoder(bytes.NewReader(b))
	d.Strict = false
	var root xml.StartElement
	for {
		t, err := d.Token()
		if err == io.EOF {
			return nil, ErrFormat
		}
		if err != nil {
			return nil, ErrFormat
		}
		if se, ok := t.(xml.StartElement); ok {
			root = se
			break
		}
	}
	var s junitSuite
	switch root.Name.Local {
	case "testsuites", "testsuite":
		if err := d.DecodeElement(&s, &root); err != nil {
			return nil, ErrFormat
		}
	default:
		return nil, ErrFormat
	}
	t := &Tests{}
	t.walk(s, "")
	return t, nil
}

func (t *Tests) walk(s junitSuite, file string) {
	if s.File != "" {
		file = s.File
	}
	for _, c := range s.Cases {
		t.Total++
		if f, err := strconv.ParseFloat(c.Time, 64); err == nil && f > 0 {
			t.Time += f
		}
		var r *junitResult
		isErr := false
		switch {
		case len(c.Failures) > 0:
			t.Failed++
			r = &c.Failures[0]
		case len(c.Errors) > 0:
			t.Errored++
			r, isErr = &c.Errors[0], true
		case c.Skipped != nil:
			t.Skipped++
		}
		if r == nil {
			continue
		}
		if len(t.Failures) == MaxFailures {
			t.MoreFailures = true
			continue
		}
		f := Failure{Name: c.Name, Class: c.Class, File: cleanPath(c.File), Error: isErr, Message: strings.TrimSpace(r.Message)}
		if f.File == "" {
			f.File = cleanPath(file)
		}
		if n, err := strconv.Atoi(strings.TrimSpace(c.Line)); err == nil && n > 0 {
			f.Line = n
		}
		f.Details = strings.TrimSpace(r.Text)
		if out := strings.TrimSpace(c.SystemOut + "\n" + c.SystemErr); out != "" {
			f.Details = strings.TrimSpace(f.Details + "\n\n" + out)
		}
		if f.Message == "" {
			f.Message, _, _ = strings.Cut(f.Details, "\n")
		}
		if f.Message == "" {
			f.Message = r.Type
		}
		t.Failures = append(t.Failures, f)
	}
	for _, sub := range s.Suites {
		t.walk(sub, file)
	}
}
