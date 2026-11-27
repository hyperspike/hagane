package typescript

import (
	"regexp"
	"strings"

	"vouchersecurity.com/codeboard/internal/extract"
	ts "vouchersecurity.com/codeboard/internal/extract/treesitter"
)

// gRPC in TypeScript and JavaScript beyond Connect-ES (rpc.go):
//
//   - Generated method descriptors carry the full procedure,
//     path: "/shop.v1.PetService/GetPet" (ts-proto's grpc-js output,
//     grpc_tools_node_protoc). The declaration holding one references the
//     rpc, extracted.
//   - Servers: @grpc/grpc-js server.addService(PetServiceService, { getPet(...)
//     {...} }), whose keys name rpcs, and classes implementing
//     PetServiceServer, IPetServiceServer or nice-grpc's
//     PetServiceImplementation, whose methods do. They implement the rpc.
//   - Clients: a variable or field holding new PetServiceClient(...)
//     (grpc-js, grpc-web, also PetServicePromiseClient) or nice-grpc's
//     createClient(PetServiceDefinition, channel) calls the rpc of each
//     method called on it.
//
// Naming links find the rpc by its qualified name's suffix
// (PetService.GetPet, from getPet) among rpcs, inferred.

var procedurePath = regexp.MustCompile(`^/([A-Za-z_][\w.]*)/([A-Za-z_]\w*)$`)

// grpcService is the service a generated type or value is named after:
// PetServiceClient, PetServicePromiseClient, PetServiceDefinition,
// PetServiceServer, IPetServiceServer, PetServiceImplementation,
// PetServiceService (ts-proto's grpc-js definition), or "".
func grpcService(name string) string {
	name = name[strings.LastIndexAny(name, ".")+1:]
	for _, suf := range []string{"PromiseClient", "Client", "Definition", "Implementation", "Server"} {
		if s, ok := strings.CutSuffix(name, suf); ok && strings.HasSuffix(s, "Service") {
			if len(s) > 1 && s[0] == 'I' && s[1] >= 'A' && s[1] <= 'Z' && suf == "Server" {
				s = s[1:] // IPetServiceServer
			}
			return s
		}
	}
	if s, ok := strings.CutSuffix(name, "Service"); ok && strings.HasSuffix(s, "Service") {
		return s // PetServiceService
	}
	return ""
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func (f *file) grpc(root ts.Node) {
	clients := map[string]string{} // variable or field -> service
	root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "pair":
			// path: "/shop.v1.PetService/GetPet"
			if memberName(n.ChildByField("key")) == "path" {
				if m := procedurePath.FindStringSubmatch(unquote(n.ChildByField("value"))); m != nil {
					line := n.StartLine()
					f.refs = append(f.refs, extract.Ref{Src: f.innermost(line), Kind: "references", Line: line,
						Qualified: m[1] + "." + m[2], NodeKind: "rpc"})
				}
			}
		case "variable_declarator", "public_field_definition", "field_definition", "assignment_expression":
			var name string
			var value ts.Node
			switch n.Kind() {
			case "variable_declarator":
				name, value = n.ChildByField("name").Text(), n.ChildByField("value")
			case "assignment_expression":
				l := n.ChildByField("left")
				name, value = l.Text(), n.ChildByField("right")
				if l.Kind() == "member_expression" && l.ChildByField("object").Kind() == "this" {
					name = l.ChildByField("property").Text()
				}
			default:
				name, value = n.ChildByField("name").Text(), n.ChildByField("value")
			}
			if value.Kind() == "await_expression" {
				value = value.NamedChildren()[0]
			}
			switch value.Kind() {
			case "new_expression":
				if svc := grpcService(value.ChildByField("constructor").Text()); svc != "" {
					clients[name] = svc
				}
			case "call_expression":
				// nice-grpc: createClient(PetServiceDefinition, channel)
				if fn := value.ChildByField("function").Text(); fn == "createClient" {
					if as := value.ChildByField("arguments").NamedChildren(); len(as) > 0 {
						if svc := grpcService(as[0].Text()); svc != "" && strings.HasSuffix(as[0].Text(), "Definition") {
							clients[name] = svc
						}
					}
				}
			}
		case "call_expression":
			fn := n.ChildByField("function")
			if fn.Kind() != "member_expression" {
				return true
			}
			method := fn.ChildByField("property").Text()
			as := n.ChildByField("arguments").NamedChildren()
			if method == "addService" && len(as) >= 2 && as[1].Kind() == "object" {
				svc := grpcService(as[0].Text())
				if svc == "" && strings.HasSuffix(as[0].Text(), ".service") {
					// proto-loader: proto.shop.v1.PetService.service
					t := strings.TrimSuffix(as[0].Text(), ".service")
					svc = t[strings.LastIndexByte(t, '.')+1:]
				}
				if svc != "" {
					for _, p := range as[1].NamedChildren() {
						var key string
						switch p.Kind() {
						case "pair", "method_definition":
							key = memberName(p.ChildByField("key"))
							if p.Kind() == "method_definition" {
								key = memberName(p.ChildByField("name"))
							}
						case "shorthand_property_identifier":
							key = p.Text()
						}
						if key != "" {
							line := p.StartLine()
							f.refs = append(f.refs, extract.Ref{Src: f.innermost(line), Kind: "implements", Line: line,
								Span: svc + "." + upperFirst(key), NodeKind: "rpc"})
						}
					}
				}
				return true
			}
			obj := fn.ChildByField("object")
			name := obj.Text()
			if obj.Kind() == "member_expression" && obj.ChildByField("object").Kind() == "this" {
				name = obj.ChildByField("property").Text()
			}
			if svc, ok := clients[name]; ok && method != "close" && method != "waitForReady" {
				line := n.StartLine()
				f.refs = append(f.refs, extract.Ref{Src: f.innermost(line), Kind: "calls", Line: line,
					Span: svc + "." + upperFirst(method), NodeKind: "rpc"})
			}
		}
		return true
	})
	// Classes implementing a generated server interface.
	for _, d := range f.mod.Defs {
		if d.Kind != "class" {
			continue
		}
		var svc string
		for _, b := range d.Bases {
			if s := grpcService(b.Path[len(b.Path)-1]); s != "" && !strings.HasSuffix(b.Path[len(b.Path)-1], "Client") {
				svc = s
			}
		}
		if svc == "" {
			continue
		}
		for _, m := range f.mod.Defs {
			if m.Parent == d && m.Kind == "method" && m.Name != "constructor" {
				f.refs = append(f.refs, extract.Ref{Src: m.Key, Kind: "implements", Line: m.StartLine,
					Span: svc + "." + upperFirst(m.Name), NodeKind: "rpc"})
			}
		}
	}
}
