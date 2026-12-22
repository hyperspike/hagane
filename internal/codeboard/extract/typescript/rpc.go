package typescript

import (
	"regexp"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Links from Connect-ES and protobuf-es code to the protobuf declarations
// it was generated from, and from client calls to rpcs.
//
// protoc-gen-es (v1 and v2) and connect-es mark what they generate with
// comments naming the protobuf declaration exactly:
//
//	/** @generated from service shop.v1.CartService */
//	export const CartService: GenService<{
//	  /** @generated from rpc shop.v1.CartService.Add */
//	  add: { methodKind: "unary"; ... },
//	}> = ...
//
// A declaration under such a comment references the protobuf node. A
// member under an rpc comment inside a generated service maps its local
// name ("add") to the rpc. A client made from the service
// (createClient(CartService, transport), also createPromiseClient and
// createCallbackClient) calls the rpc wherever a method is called on it
// (client.add(...), this.client.add(...)), and a method descriptor
// (CartService.method.add, as connect-query v2 takes) references it. The
// service is found through the caller's imports, so these are resolved
// after every file is parsed (resolveRPCs).

var generatedFrom = regexp.MustCompile(`@generated from (service|rpc|message|enum) ([A-Za-z_][A-Za-z0-9_.]*)`)

// memberLine is a property name at the start of a line: `add: {`.
var memberLine = regexp.MustCompile(`^\s*["']?([A-Za-z_$][A-Za-z0-9_$]*)["']?\??\s*:`)

var clientMakers = map[string]bool{"createClient": true, "createPromiseClient": true, "createCallbackClient": true}

// genService is a generated service declaration in one file.
type genService struct {
	full    string            // shop.v1.CartService
	methods map[string]string // local name -> rpc qualified name
}

// rpcUse is a client call or descriptor waiting for its service to be
// found: the service is name in file.
type rpcUse struct {
	src, kind  string
	line       int
	file, name string
	method     string
}

// generated reads a file's @generated comments.
func (f *file) generated() {
	lines := strings.Split(string(f.tree.Source()), "\n")
	for _, c := range f.mod.Comments {
		m := generatedFrom.FindStringSubmatch(c.Text)
		if m == nil {
			continue
		}
		kind, full := m[1], m[2]
		end := c.Line + strings.Count(c.Text, "\n")
		if d := f.defAt(end + 1); d != "" {
			f.refs = append(f.refs, extract.Ref{Src: d, Kind: "references", Line: end + 1, Qualified: full, NodeKind: kind})
			if kind == "service" {
				f.addService(d, full)
			}
			continue
		}
		if kind != "rpc" || end >= len(lines) {
			continue
		}
		// A method inside a generated service: the comment's next line
		// names it, and the service declaration spans it.
		mm := memberLine.FindStringSubmatch(lines[end])
		if mm == nil {
			continue
		}
		if s := f.serviceAround(c.Line); s != nil {
			s.methods[mm[1]] = full
		}
	}
}

// defAt is the key of a top-level declaration starting on line, or "".
func (f *file) defAt(line int) string {
	for _, d := range f.mod.Defs {
		if d.StartLine == line && d.Parent == nil {
			return d.Key
		}
	}
	return ""
}

func (f *file) addService(key, full string) {
	if f.services == nil {
		f.services = map[string]*genService{}
	}
	f.services[strings.TrimPrefix(key, f.rel+"::")] = &genService{full: full, methods: map[string]string{}}
}

// serviceAround is the generated service whose declaration spans line.
func (f *file) serviceAround(line int) *genService {
	for _, d := range f.mod.Defs {
		if s := f.services[d.Name]; s != nil && d.Parent == nil && d.StartLine <= line && line <= d.EndLine {
			return s
		}
	}
	return nil
}

// rpcUses records client calls and method descriptors.
func (f *file) rpcUses(root ts.Node) {
	clients := map[string]string{} // variable or field name -> service expression
	root.Walk(func(n ts.Node) bool {
		var name string
		var value ts.Node
		switch n.Kind() {
		case "variable_declarator":
			if id := n.ChildByField("name"); id.Kind() == "identifier" {
				name, value = id.Text(), n.ChildByField("value")
			}
		case "public_field_definition", "field_definition":
			name, value = n.ChildByField("name").Text(), n.ChildByField("value")
		case "assignment_expression":
			// this.client = createClient(...)
			if l := n.ChildByField("left"); l.Kind() == "member_expression" && l.ChildByField("object").Kind() == "this" {
				name, value = l.ChildByField("property").Text(), n.ChildByField("right")
			}
		}
		if name == "" || value.IsNull() || value.Kind() != "call_expression" || !clientMakers[value.ChildByField("function").Text()] {
			return true
		}
		if args := value.ChildByField("arguments").NamedChildren(); len(args) > 0 {
			clients[name] = args[0].Text()
		}
		return true
	})
	root.Walk(func(n ts.Node) bool {
		if n.Kind() != "member_expression" {
			return true
		}
		obj, prop := n.ChildByField("object"), n.ChildByField("property").Text()
		switch {
		case obj.Kind() == "member_expression" && obj.ChildByField("property").Text() == "method":
			// CartService.method.add
			f.rpcUse("references", n.StartLine(), obj.ChildByField("object").Text(), prop)
		case n.Parent().Kind() == "call_expression" && sameNode(n.Parent().ChildByField("function"), n):
			// client.add(...) or this.client.add(...)
			name := obj.Text()
			if obj.Kind() == "member_expression" && obj.ChildByField("object").Kind() == "this" {
				name = obj.ChildByField("property").Text()
			} else if obj.Kind() != "identifier" {
				return true
			}
			if svc, ok := clients[name]; ok {
				f.rpcUse("calls", n.StartLine(), svc, prop)
			}
		}
		return true
	})
}

// rpcUse finds what a service expression (CartService, pb.CartService)
// names: a binding of this file's imports, or a declaration of its own.
func (f *file) rpcUse(kind string, line int, svc, method string) {
	var file, name string
	head, rest, dotted := strings.Cut(svc, ".")
	for _, imp := range f.mod.Imports {
		switch {
		case !dotted && imp.Local == svc && len(imp.Names) == 1:
			file, name = imp.File, imp.Names[0]
		case dotted && imp.Local == head && len(imp.Names) == 0 && !strings.Contains(rest, "."):
			file, name = imp.File, rest
		default:
			continue
		}
		break
	}
	if file == "" && !dotted && f.declares(svc) {
		file, name = f.rel, svc
	}
	if file == "" {
		return
	}
	f.pending = append(f.pending, rpcUse{src: f.innermost(line), kind: kind, line: line, file: file, name: name, method: method})
}

func sameNode(a, b ts.Node) bool {
	return a.StartByte() == b.StartByte() && a.EndByte() == b.EndByte() && a.Kind() == b.Kind()
}

// declares reports whether the file declares a top-level name.
func (f *file) declares(name string) bool {
	for _, d := range f.mod.Defs {
		if d.Parent == nil && d.Name == name {
			return true
		}
	}
	return false
}

// resolveRPCs turns uses into refs once every file's generated services
// are known.
func resolveRPCs(uses []rpcUse, services map[string]map[string]*genService) []extract.Ref {
	var refs []extract.Ref
	for _, u := range uses {
		s := services[u.file][u.name]
		if s == nil {
			continue
		}
		rpc, ok := s.methods[u.method]
		if !ok {
			// protobuf-es names methods lowerCamel: Add -> add.
			rpc = s.full + "." + strings.ToUpper(u.method[:1]) + u.method[1:]
		}
		refs = append(refs, extract.Ref{Src: u.src, Kind: u.kind, Line: u.line, Qualified: rpc, NodeKind: "rpc"})
	}
	return refs
}
