package java

import (
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// gRPC in Java, as grpc-java generates it (PetServiceGrpc, usually at
// build time):
//
//   - A class extending PetServiceGrpc.PetServiceImplBase (or implementing
//     PetServiceGrpc.AsyncService) implements the rpcs its methods are
//     named after: getPet is GetPet.
//   - A variable or field holding PetServiceGrpc.newBlockingStub(channel)
//     (also newStub, newFutureStub, newBlockingV2Stub) calls the rpc of
//     each method called on it.
//   - Committed generated code names each rpc exactly:
//     generateFullMethodName(SERVICE_NAME, "GetPet") with SERVICE_NAME =
//     "shop.v1.PetService". The method holding it references the rpc,
//     extracted.
//
// Naming links find the rpc by its qualified name's suffix among rpcs,
// inferred.

var stubFactories = map[string]bool{"newBlockingStub": true, "newStub": true, "newFutureStub": true, "newBlockingV2Stub": true}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// grpcBase is the service a base type names: PetServiceGrpc.PetServiceImplBase
// and PetServiceGrpc.AsyncService are PetService.
func grpcBase(p []string) string {
	last := p[len(p)-1]
	if s, ok := strings.CutSuffix(last, "ImplBase"); ok && s != "" {
		return s
	}
	if last == "AsyncService" && len(p) > 1 {
		if s, ok := strings.CutSuffix(p[len(p)-2], "Grpc"); ok {
			return s
		}
	}
	return ""
}

func (f *file) grpc(root ts.Node) {
	serviceName := map[string]string{} // constant -> literal (SERVICE_NAME)
	stubs := map[string]string{}       // variable or field -> service
	root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "variable_declarator":
			if v := n.ChildByField("value"); !v.IsNull() {
				if s, ok := javaString(v); ok && strings.Contains(s, ".") && !strings.ContainsAny(s, " /") {
					serviceName[n.ChildByField("name").Text()] = s
				}
				if svc := stubOf(v); svc != "" {
					stubs[n.ChildByField("name").Text()] = svc
				}
			}
		case "assignment_expression":
			if svc := stubOf(n.ChildByField("right")); svc != "" {
				l := n.ChildByField("left")
				name := l.Text()
				if l.Kind() == "field_access" {
					name = l.ChildByField("field").Text()
				}
				stubs[name] = svc
			}
		}
		return true
	})
	root.Walk(func(n ts.Node) bool {
		if n.Kind() != "method_invocation" {
			return true
		}
		name := n.ChildByField("name").Text()
		args := n.ChildByField("arguments").NamedChildren()
		line := n.StartLine()
		if name == "generateFullMethodName" && len(args) == 2 {
			svc, ok1 := serviceName[args[0].Text()]
			if !ok1 {
				svc, ok1 = javaString(args[0])
			}
			if rpc, ok2 := javaString(args[1]); ok1 && ok2 {
				f.r.refs = append(f.r.refs, extract.Ref{Src: f.innermost(line), Kind: "references", Line: line,
					Qualified: svc + "." + rpc, NodeKind: "rpc"})
			}
			return true
		}
		// stub.withDeadlineAfter(...).getPet(req): the stub under the
		// with... calls.
		obj := n.ChildByField("object")
		for obj.Kind() == "method_invocation" && strings.HasPrefix(obj.ChildByField("name").Text(), "with") {
			obj = obj.ChildByField("object")
		}
		key := obj.Text()
		if obj.Kind() == "field_access" {
			key = obj.ChildByField("field").Text()
		}
		if svc, ok := stubs[key]; ok && !strings.HasPrefix(name, "with") {
			f.r.refs = append(f.r.refs, extract.Ref{Src: f.innermost(line), Kind: "calls", Line: line,
				Span: svc + "." + upperFirst(name), NodeKind: "rpc"})
		}
		return true
	})
	for _, d := range f.r.mod.Defs {
		if d.Kind != "class" {
			continue
		}
		svc := ""
		for _, b := range d.Bases {
			if s := grpcBase(b.Path); s != "" {
				svc = s
			}
		}
		if svc == "" {
			continue
		}
		for _, m := range f.r.mod.Defs {
			if m.Parent == d && m.Kind == "method" && m.Name != "<init>" {
				f.r.refs = append(f.r.refs, extract.Ref{Src: m.Key, Kind: "implements", Line: m.StartLine,
					Span: svc + "." + upperFirst(m.Name), NodeKind: "rpc"})
			}
		}
	}
}

// stubOf is the service of a PetServiceGrpc.newBlockingStub(channel)
// call, through .withDeadlineAfter(...) and the like, or "".
func stubOf(v ts.Node) string {
	for v.Kind() == "method_invocation" {
		name := v.ChildByField("name").Text()
		obj := v.ChildByField("object")
		if stubFactories[name] {
			t := obj.Text()
			t = t[strings.LastIndexByte(t, '.')+1:]
			if s, ok := strings.CutSuffix(t, "Grpc"); ok && s != "" {
				return s
			}
			return ""
		}
		v = obj
	}
	return ""
}
