package csharp

import (
	"regexp"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// gRPC in C#, as Grpc.Tools generates it at build time:
//
//   - A class deriving from PetService.PetServiceBase implements the rpcs its
//     methods are named after (overrides of GetPet).
//   - A variable, field, property or parameter of type
//     PetService.PetServiceClient, or created with new
//     PetService.PetServiceClient(channel), calls the rpc of each method
//     called on it; GetPetAsync is GetPet.
//
// The rpc is found by its qualified name's suffix (PetService.GetPet)
// among rpcs, inferred.

// clientType matches Grpc.Tools' client type: PetService.PetServiceClient.
var clientType = regexp.MustCompile(`(?:^|\.)(\w+)\.(\w+)Client$`)

func grpcClient(typ string) string {
	typ = strings.TrimSuffix(strings.TrimSpace(typ), "?")
	if m := clientType.FindStringSubmatch(typ); m != nil && m[1] == m[2] {
		return m[1]
	}
	return ""
}

func (f *file) grpc(root ts.Node) {
	clients := map[string]string{} // name -> service
	root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "variable_declaration":
			svc := grpcClient(n.ChildByField("type").Text())
			for _, dc := range n.NamedChildren() {
				if dc.Kind() != "variable_declarator" {
					continue
				}
				s := svc
				if kids := dc.NamedChildren(); s == "" && len(kids) >= 2 && kids[len(kids)-1].Kind() == "object_creation_expression" {
					s = grpcClient(kids[len(kids)-1].ChildByField("type").Text())
				}
				if s != "" {
					clients[dc.ChildByField("name").Text()] = s
				}
			}
		case "parameter", "property_declaration":
			if svc := grpcClient(n.ChildByField("type").Text()); svc != "" {
				clients[n.ChildByField("name").Text()] = svc
			}
		case "assignment_expression":
			// _client = client, or _client = new PetService.PetServiceClient(ch)
			l, r := n.ChildByField("left"), n.ChildByField("right")
			name := l.Text()
			if l.Kind() == "member_access_expression" {
				name = memberName(l)
			}
			if r.Kind() == "object_creation_expression" {
				if svc := grpcClient(r.ChildByField("type").Text()); svc != "" {
					clients[name] = svc
				}
			} else if svc, ok := clients[r.Text()]; ok {
				clients[name] = svc
			}
		}
		return true
	})
	root.Walk(func(n ts.Node) bool {
		if n.Kind() != "invocation_expression" {
			return true
		}
		fn := n.ChildByField("function")
		if fn.Kind() != "member_access_expression" {
			return true
		}
		obj := fn.ChildByField("expression")
		name := obj.Text()
		if obj.Kind() == "member_access_expression" {
			name = memberName(obj)
		}
		svc, ok := clients[name]
		if !ok {
			return true
		}
		rpc := strings.TrimSuffix(memberName(fn), "Async")
		line := n.StartLine()
		f.refs = append(f.refs, extract.Ref{Src: f.innermost(line), Kind: "calls", Line: line, Span: svc + "." + rpc, NodeKind: "rpc"})
		return true
	})
	for _, d := range f.m.Defs {
		if d.Kind != "class" {
			continue
		}
		svc := ""
		for _, b := range d.Bases {
			last := b.Path[len(b.Path)-1]
			if s, ok := strings.CutSuffix(last, "Base"); ok && len(b.Path) > 1 && b.Path[len(b.Path)-2] == s {
				svc = s
			}
		}
		if svc == "" {
			continue
		}
		for _, m := range f.m.Defs {
			owner := m.Parent
			if owner == nil && m.ImplOf != nil && len(m.ImplOf.Path) == 1 && m.ImplOf.Path[0] == d.Name {
				owner = d
			}
			if owner == d && m.Kind == "method" && m.Name != ".ctor" {
				f.refs = append(f.refs, extract.Ref{Src: m.Key, Kind: "implements", Line: m.StartLine,
					Span: svc + "." + m.Name, NodeKind: "rpc"})
			}
		}
	}
}
