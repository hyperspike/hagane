package python

import (
	"bytes"
	"io/fs"
	"path"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// AWS Lambda handlers. Python code does not register a Lambda handler,
// so they come from the repository's deployment templates:
//
//   - AWS SAM and CloudFormation (any .yaml or .yml naming
//     AWS::Serverless::Function or AWS::Lambda::Function): a function's
//     Handler ("app.lambda_handler") in its CodeUri (Code, for
//     AWS::Lambda::Function), relative to the template, with SAM's
//     Globals.Function as defaults;
//   - the Serverless Framework (serverless.yml): functions.<name>.handler
//     ("src/handler.main"), relative to the file.
//
// A function counts when its runtime is unset or python*, and its handler
// is a module-level function of a Python file of the corpus. It is a
// consumer of the handler's file, framework "aws-lambda", QualifiedName
// the function's name in the template (the logical ID or the Serverless
// function's key): `<file>::consumer:<name> <handler>`. Its schedule
// events (SAM Schedule and ScheduleV2, Serverless schedule) are schedule
// nodes instead, `<file>::schedule:<rate or cron> <handler>`, and the
// consumer is left out when they are its only events. attrs.config is the
// template's path and attrs.events the event types.

// lambdaFn is a Lambda function a template declares.
type lambdaFn struct {
	config, name string // the template, the function's name in it
	file, fn     string // the handler's module file and function
	handler      string // as written
	events       []string
	schedules    []string
}

// lambdaFunctions reads the corpus's SAM, CloudFormation and Serverless
// templates.
func lambdaFunctions(fsys fs.FS, opts extract.Options, ix *index) []lambdaFn {
	var out []lambdaFn
	_ = extract.WalkFiles(fsys, opts, func(name string) bool {
		return strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml")
	}, func(rel string) error {
		if isTest(rel) {
			return nil
		}
		src, err := fs.ReadFile(fsys, rel)
		if err != nil || len(src) > ts.MaxSource {
			return nil
		}
		base := path.Base(rel)
		serverless := base == "serverless.yml" || base == "serverless.yaml"
		if !serverless && !bytes.Contains(src, []byte("AWS::Serverless::Function")) && !bytes.Contains(src, []byte("AWS::Lambda::Function")) {
			return nil
		}
		var doc yaml.Node
		if yaml.Unmarshal(src, &doc) != nil || len(doc.Content) == 0 {
			return nil
		}
		if serverless {
			out = append(out, serverlessFunctions(rel, doc.Content[0], ix)...)
		} else {
			out = append(out, samFunctions(rel, doc.Content[0], ix)...)
		}
		return nil
	})
	return out
}

// ykey is the value of key in a mapping node, or nil.
func ykey(n *yaml.Node, key string) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			v := n.Content[i+1]
			for v.Kind == yaml.AliasNode && v.Alias != nil {
				v = v.Alias
			}
			return v
		}
	}
	return nil
}

// yscalar is a plain scalar's value: not an intrinsic function (!Ref,
// !Sub) or a variable (${self:custom.x}).
func yscalar(n *yaml.Node) (string, bool) {
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "" && !strings.HasPrefix(n.Tag, "!!") || strings.Contains(n.Value, "${") {
		return "", false
	}
	return n.Value, n.Value != ""
}

// ypairs are a mapping's keys and values.
func ypairs(n *yaml.Node) [][2]*yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	var out [][2]*yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		out = append(out, [2]*yaml.Node{n.Content[i], n.Content[i+1]})
	}
	return out
}

func pythonRuntime(r string) bool { return r == "" || strings.HasPrefix(r, "python") }

// samFunctions are a SAM or CloudFormation template's Python functions.
func samFunctions(rel string, root *yaml.Node, ix *index) []lambdaFn {
	globals := ykey(ykey(root, "Globals"), "Function")
	var out []lambdaFn
	for _, r := range ypairs(ykey(root, "Resources")) {
		typ, _ := yscalar(ykey(r[1], "Type"))
		props := ykey(r[1], "Properties")
		get := func(k string) (string, bool) {
			v := ykey(props, k)
			if v == nil && typ == "AWS::Serverless::Function" {
				v = ykey(globals, k)
			}
			if v == nil {
				return "", true
			}
			return yscalar(v)
		}
		code := "CodeUri"
		switch typ {
		case "AWS::Serverless::Function":
		case "AWS::Lambda::Function":
			code = "Code"
		default:
			continue
		}
		handler, ok1 := get("Handler")
		runtime, _ := get("Runtime") // a !Ref runtime is unknown
		uri, ok2 := get(code)
		if !ok1 || !ok2 || handler == "" || !pythonRuntime(runtime) || strings.Contains(uri, "://") {
			continue
		}
		l := lambdaFn{config: rel, name: r[0].Value, handler: handler}
		if l.file, l.fn = lambdaModule(ix, path.Join(path.Dir(rel), uri), handler); l.file == "" {
			continue
		}
		for _, ev := range ypairs(ykey(props, "Events")) {
			t, _ := yscalar(ykey(ev[1], "Type"))
			if t == "" {
				continue
			}
			if !slices.Contains(l.events, t) {
				l.events = append(l.events, t)
			}
			if t == "Schedule" || t == "ScheduleV2" {
				p := ykey(ev[1], "Properties")
				s, ok := yscalar(ykey(p, "Schedule"))
				if !ok {
					s, ok = yscalar(ykey(p, "ScheduleExpression"))
				}
				if ok {
					l.schedules = append(l.schedules, s)
				}
			}
		}
		out = append(out, l)
	}
	return out
}

// serverlessFunctions are a serverless.yml's Python functions.
func serverlessFunctions(rel string, root *yaml.Node, ix *index) []lambdaFn {
	runtime, _ := yscalar(ykey(ykey(root, "provider"), "runtime"))
	fns := ypairs(ykey(root, "functions"))
	if f := ykey(root, "functions"); f != nil && f.Kind == yaml.SequenceNode {
		for _, m := range f.Content {
			fns = append(fns, ypairs(m)...)
		}
	}
	var out []lambdaFn
	for _, fn := range fns {
		handler, ok := yscalar(ykey(fn[1], "handler"))
		rt := runtime
		if r, ok := yscalar(ykey(fn[1], "runtime")); ok {
			rt = r
		}
		if !ok || !pythonRuntime(rt) {
			continue
		}
		l := lambdaFn{config: rel, name: fn[0].Value, handler: handler}
		if l.file, l.fn = lambdaModule(ix, path.Dir(rel), handler); l.file == "" {
			continue
		}
		if evs := ykey(fn[1], "events"); evs != nil && evs.Kind == yaml.SequenceNode {
			for _, ev := range evs.Content {
				for _, p := range ypairs(ev) {
					if !slices.Contains(l.events, p[0].Value) {
						l.events = append(l.events, p[0].Value)
					}
					if p[0].Value != "schedule" {
						continue
					}
					v := p[1]
					if r := ykey(v, "rate"); r != nil {
						v = r
					}
					vals := []*yaml.Node{v}
					if v.Kind == yaml.SequenceNode {
						vals = v.Content
					}
					for _, x := range vals {
						if s, ok := yscalar(x); ok {
							l.schedules = append(l.schedules, s)
						}
					}
				}
			}
		}
		out = append(out, l)
	}
	return out
}

// lambdaModule is the file and function of a Python handler
// ("app.lambda_handler", "src/handlers/orders.main", "pkg.mod.handler")
// in the directory dir.
func lambdaModule(ix *index, dir, handler string) (string, string) {
	i := strings.LastIndexByte(handler, '.')
	if i <= 0 || i == len(handler)-1 {
		return "", ""
	}
	mod, fn := handler[:i], handler[i+1:]
	d, base := path.Split(mod)
	p := path.Join(dir, d, strings.ReplaceAll(base, ".", "/"))
	if p == ".." || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "/") {
		return "", ""
	}
	for _, c := range []string{p + ".py", p + "/__init__.py"} {
		if ix.files[c] {
			return c, fn
		}
	}
	return "", ""
}

// addLambdas adds the Lambda functions' nodes to their handlers' modules.
func addLambdas(fns []lambdaFn, mods map[string]*resolve.Module) {
	slices.SortFunc(fns, func(a, b lambdaFn) int {
		return strings.Compare(a.config+"\x00"+a.name, b.config+"\x00"+b.name)
	})
	for _, l := range fns {
		m := mods[l.file]
		if m == nil || m.Test {
			continue
		}
		i := slices.IndexFunc(m.Defs, func(d *resolve.Def) bool { return d.Key == l.file+"::"+l.fn && d.Kind == "function" })
		if i < 0 {
			continue
		}
		h := m.Defs[i]
		add := func(kind, source string) {
			key := l.file + "::" + kind + ":" + source + " " + l.fn
			if slices.ContainsFunc(m.Defs, func(d *resolve.Def) bool { return d.Key == key }) {
				return
			}
			attrs := map[string]any{"framework": "aws-lambda", "config": l.config}
			if len(l.events) > 0 {
				attrs["events"] = strings.Join(l.events, ",")
			}
			if kind == extract.ScheduleKind {
				attrs["function"] = l.name
			}
			d := &resolve.Def{Key: key, Kind: kind, Name: l.fn, Qualified: source, StartLine: h.StartLine, EndLine: h.StartLine,
				Signature: "Handler: " + l.handler, Summary: h.Summary, Attrs: attrs}
			d.AddUse(resolve.Use{From: l.file, Path: []string{l.fn}, Line: h.StartLine})
			m.Defs = append(m.Defs, d)
		}
		for _, s := range l.schedules {
			add(extract.ScheduleKind, s)
		}
		if len(l.schedules) == 0 || slices.ContainsFunc(l.events, func(e string) bool {
			return e != "Schedule" && e != "ScheduleV2" && e != "schedule"
		}) {
			add(extract.ConsumerKind, l.name)
		}
	}
}
