package protobuf

import (
	"regexp"
	"strings"

	"github.com/bufbuild/protocompile/ast"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// HTTP mappings of rpcs: option (google.api.http) = { get: "/v1/pets/{id}" },
// which grpc-gateway, Envoy's transcoder, Connect and Google's APIs serve.
// Each binding (get, post, put, delete, patch, custom { kind, path }, and
// every additional_bindings entry) is a route node keyed
// `<file>::route:<METHOD> <path>` that implements its rpc, extracted. So a
// browser's fetch('/v1/pets/42') reaches the rpc, and the Go, Java or
// other code that implements it, through extract.Link's request matching.
//
// Path templates are written as the other routes are: {id} stays,
// {name=shelves/*} is shelves/{name}, {path=**} is a subtree, and a
// custom verb (/v1/{name}:cancel) is kept on its segment.

var (
	templateVar = regexp.MustCompile(`\{([A-Za-z_][\w.]*)=([^}]*)\}`)
	httpVerbs   = map[string]string{"get": "GET", "post": "POST", "put": "PUT", "delete": "DELETE", "patch": "PATCH"}
)

func (f *file) httpRoutes(r *ast.RPCNode, rpcKey string, line int) {
	for _, d := range r.Decls {
		o, ok := d.(*ast.OptionNode)
		if !ok || o.Name == nil || len(o.Name.Parts) == 0 {
			continue
		}
		if name := string(o.Name.Parts[0].Name.AsIdentifier()); name != "google.api.http" {
			continue
		}
		if lit, ok := o.Val.(*ast.MessageLiteralNode); ok {
			f.httpBinding(lit, rpcKey, line, 0)
		}
	}
}

func (f *file) httpBinding(lit *ast.MessageLiteralNode, rpcKey string, line, depth int) {
	for _, e := range lit.Elements {
		if e.Name == nil {
			continue
		}
		field := string(e.Name.Name.AsIdentifier())
		switch {
		case httpVerbs[field] != "":
			if s, ok := e.Val.(ast.StringValueNode); ok {
				f.httpRoute(httpVerbs[field], s.AsString(), rpcKey, line)
			}
		case field == "custom":
			if m, ok := e.Val.(*ast.MessageLiteralNode); ok {
				var kind, p string
				for _, ce := range m.Elements {
					if s, ok := ce.Val.(ast.StringValueNode); ok && ce.Name != nil {
						switch string(ce.Name.Name.AsIdentifier()) {
						case "kind":
							kind = s.AsString()
						case "path":
							p = s.AsString()
						}
					}
				}
				if kind != "" && p != "" {
					f.httpRoute(strings.ToUpper(kind), p, rpcKey, line)
				}
			}
		case field == "additional_bindings" && depth == 0:
			switch v := e.Val.(type) {
			case *ast.MessageLiteralNode:
				f.httpBinding(v, rpcKey, line, depth+1)
			case *ast.ArrayLiteralNode:
				for _, el := range v.Elements {
					if m, ok := el.(*ast.MessageLiteralNode); ok {
						f.httpBinding(m, rpcKey, line, depth+1)
					}
				}
			}
		}
	}
}

func (f *file) httpRoute(method, tmpl, rpcKey string, line int) {
	p := httpTemplate(tmpl)
	if !strings.HasPrefix(p, "/") {
		return
	}
	qual := method + " " + p
	key := f.rel + "::route:" + qual
	if _, seen := f.index[key]; !seen {
		f.node(codegraph.Node{Key: key, Kind: "route", Name: qual, QualifiedName: qual, Signature: qual, StartLine: line, EndLine: line})
		f.edge(f.rel, key, "contains", certain, line)
	}
	f.edge(key, rpcKey, "implements", certain, line)
}

// httpTemplate writes a google.api.http path template with {name}
// parameters: {name=shelves/*} is shelves/{name}, {path=**} a subtree.
func httpTemplate(t string) string {
	return templateVar.ReplaceAllStringFunc(t, func(m string) string {
		s := templateVar.FindStringSubmatch(m)
		name, pat := s[1], s[2]
		switch {
		case pat == "*":
			return "{" + name + "}"
		case pat == "**" || strings.HasSuffix(pat, "/**"):
			return strings.TrimSuffix(strings.TrimSuffix(pat, "**"), "/") + pathSep(pat) + "{" + name + "...}"
		case strings.HasSuffix(pat, "/*"):
			return strings.TrimSuffix(pat, "*") + "{" + name + "}"
		}
		return "{" + name + "}"
	})
}

func pathSep(pat string) string {
	if pat == "**" {
		return ""
	}
	return "/"
}
