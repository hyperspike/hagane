package rust

import (
	"regexp"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// gRPC in Rust, as tonic-build generates it (into OUT_DIR):
//
//   - Methods of an impl of a service trait from a generated ..._server
//     module, named so (impl pet_service_server::PetService for Pets) or
//     imported from one (use ...::greeter_server::{Greeter, GreeterServer}),
//     implement the rpc of their name: get_pet is GetPet.
//   - A let variable or struct field holding a ...Client
//     (PetServiceClient::connect(...), GreeterClient<Channel>) calls the rpc
//     of each method called on it.
//
// The rpc is found by its qualified name, inferred: in the proto package
// the file includes (tonic::include_proto!("shop.v1")) when it includes
// one, otherwise by its suffix (PetService.GetPet) among rpcs.

var (
	clientLet    = regexp.MustCompile(`let\s+(?:mut\s+)?(\w+)\s*(?::[^=;]+)?=\s*(?:[\w:]+::)?(\w+)Client\s*(?:::<[^>]*>)?\s*::\s*(?:connect|new|with_origin|with_interceptor)\b`)
	clientField  = regexp.MustCompile(`(\w+)\s*:\s*(?:[\w:]+::)?(\w+)Client\s*<`)
	includeProto = regexp.MustCompile(`include_proto!\s*\(\s*"([\w.]+)"\s*\)`)
)

// rpcRef refers to the rpc svc.rpc: in the one proto package the file
// includes (tonic::include_proto!("grpc.examples.echo")) when there is
// one, otherwise by name.
func rpcRef(src, kind string, line int, pkg, svc, rpc string) extract.Ref {
	r := extract.Ref{Src: src, Kind: kind, Line: line, NodeKind: "rpc"}
	if pkg != "" {
		r.Qualified, r.Inferred = pkg+"."+svc+"."+rpc, true
	} else {
		r.Span = svc + "." + rpc
	}
	return r
}

// pascal turns an rpc method's snake_case name into the rpc's: get_pet is
// GetPet.
func pascal(s string) string {
	var b strings.Builder
	for _, part := range strings.Split(s, "_") {
		if part != "" {
			b.WriteString(strings.ToUpper(part[:1]) + part[1:])
		}
	}
	return b.String()
}

func (f *file) grpc(root ts.Node, src []byte) {
	text := string(src)
	var pkg string
	if ms := includeProto.FindAllStringSubmatch(text, -1); len(ms) == 1 {
		pkg = ms[0][1]
	}
	for _, d := range f.r.mod.Defs {
		if d.Kind != "method" || d.ImplTrait == nil {
			continue
		}
		p := d.ImplTrait.Path
		svc := p[len(p)-1]
		server := len(p) > 1 && strings.HasSuffix(p[len(p)-2], "_server")
		if !server {
			imported := regexp.MustCompile(`_server::(?:\{[^}]*\b` + regexp.QuoteMeta(svc) + `\b|` + regexp.QuoteMeta(svc) + `\b)`)
			server = imported.MatchString(text)
		}
		if server {
			f.r.refs = append(f.r.refs, rpcRef(d.Key, "implements", d.StartLine, pkg, svc, pascal(d.Name)))
		}
	}
	clients := map[string]string{}
	for _, m := range clientLet.FindAllStringSubmatch(text, -1) {
		clients[m[1]] = m[2]
	}
	for _, m := range clientField.FindAllStringSubmatch(text, -1) {
		clients[m[1]] = m[2]
	}
	if len(clients) == 0 {
		return
	}
	root.Walk(func(n ts.Node) bool {
		if n.Kind() != "call_expression" {
			return true
		}
		fn := n.ChildByField("function")
		if fn.Kind() != "field_expression" {
			return true
		}
		obj := fn.ChildByField("value")
		name := obj.Text()
		if obj.Kind() == "field_expression" {
			name = obj.ChildByField("field").Text() // self.client
		}
		svc, ok := clients[name]
		method := fn.ChildByField("field").Text()
		if !ok || method == "clone" {
			return true
		}
		line := n.StartLine()
		f.r.refs = append(f.r.refs, rpcRef(f.innermost(line), "calls", line, pkg, svc, pascal(method)))
		return true
	})
}
