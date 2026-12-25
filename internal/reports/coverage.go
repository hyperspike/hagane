package reports

import (
	"bufio"
	"bytes"
	"encoding/xml"
	"path"
	"strconv"
	"strings"
)

// Parse reads a coverage report in the format named.
func Parse(format string, b []byte) (*Coverage, error) {
	switch format {
	case Cobertura:
		return ParseCobertura(b)
	case LCOV:
		return ParseLCOV(b)
	case Go:
		return ParseGo(b)
	}
	return nil, ErrFormat
}

// ParseCobertura reads Cobertura XML. A class's filename is relative to
// one of the report's sources; an absolute one under a source loses it.
func ParseCobertura(b []byte) (*Coverage, error) {
	var r struct {
		XMLName xml.Name `xml:"coverage"`
		Sources []string `xml:"sources>source"`
		Classes []struct {
			File  string `xml:"filename,attr"`
			Lines []struct {
				Number string `xml:"number,attr"`
				Hits   string `xml:"hits,attr"`
			} `xml:"lines>line"`
		} `xml:"packages>package>classes>class"`
	}
	d := xml.NewDecoder(bytes.NewReader(b))
	d.Strict = false
	if err := d.Decode(&r); err != nil {
		return nil, ErrFormat
	}
	h := hits{}
	for _, c := range r.Classes {
		f := c.File
		for _, s := range r.Sources {
			s = strings.TrimRight(strings.TrimSpace(s), "/")
			if s != "" && s != "." && strings.HasPrefix(f, s+"/") {
				f = f[len(s)+1:]
				break
			}
		}
		for _, l := range c.Lines {
			n, err := strconv.Atoi(l.Number)
			if err != nil {
				continue
			}
			hit, _ := strconv.ParseFloat(l.Hits, 64)
			h.add(f, n, hit > 0)
		}
	}
	return h.coverage(), nil
}

// ParseLCOV reads an LCOV tracefile: SF, DA and end_of_record.
func ParseLCOV(b []byte) (*Coverage, error) {
	h, file, any := hits{}, "", false
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "SF:"):
			file, any = line[3:], true
		case strings.HasPrefix(line, "DA:") && file != "":
			parts := strings.Split(line[3:], ",")
			if len(parts) < 2 {
				continue
			}
			n, err := strconv.Atoi(parts[0])
			if err != nil {
				continue
			}
			hit, _ := strconv.ParseFloat(parts[1], 64)
			h.add(file, n, hit > 0)
		case line == "end_of_record":
			file = ""
		}
	}
	if !any {
		return nil, ErrFormat
	}
	return h.coverage(), nil
}

// ParseGo reads a profile from go test -coverprofile: after the mode,
// "file:start.col,end.col statements count" a block.
func ParseGo(b []byte) (*Coverage, error) {
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(nil, 1<<20)
	if !sc.Scan() || !strings.HasPrefix(sc.Text(), "mode: ") {
		return nil, ErrFormat
	}
	h := hits{}
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		i := strings.LastIndexByte(line, ':')
		if i < 0 {
			continue
		}
		file, rest := line[:i], strings.Fields(line[i+1:])
		if len(rest) != 3 || path.Ext(file) == "" {
			continue
		}
		span := strings.Split(rest[0], ",")
		if len(span) != 2 {
			continue
		}
		start, err1 := strconv.Atoi(strings.Split(span[0], ".")[0])
		end, err2 := strconv.Atoi(strings.Split(span[1], ".")[0])
		count, err3 := strconv.Atoi(rest[2])
		if err1 != nil || err2 != nil || err3 != nil || end < start || end-start > 10000 {
			continue
		}
		for n := start; n <= end; n++ {
			h.add(file, n, count > 0)
		}
	}
	return h.coverage(), nil
}
