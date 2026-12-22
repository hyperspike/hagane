package java

// gRPC and Connect in Kotlin:
//
//   - A class extending grpc-kotlin's
//     PetServiceGrpcKt.PetServiceCoroutineImplBase (or grpc-java's
//     PetServiceGrpc.PetServiceImplBase) implements the rpcs its methods
//     are named after: getPet is GetPet.
//   - A property, constructor parameter or local holding a stub calls the
//     rpc of each method called on it: grpc-kotlin's
//     PetServiceCoroutineStub(channel), grpc-java's
//     PetServiceGrpc.newBlockingStub(channel), Connect-Kotlin's
//     PetServiceClient(client), or a value of one of those types (also
//     PetServiceClientInterface). Calls through withDeadlineAfter(...) and
//     the other with... builders count.
//
// The links find the rpc by its qualified name's suffix, inferred.

import (
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// ktStubService is the service a stub type names, or "".
func ktStubService(t string) string {
	for _, suf := range []string{"CoroutineStub", "BlockingV2Stub", "BlockingStub", "FutureStub", "ClientInterface"} {
		if s, ok := strings.CutSuffix(t, suf); ok && s != "" {
			return s
		}
	}
	return ""
}

// ktStubOf is the service of an expression that makes a stub, or "".
// connect admits Connect-Kotlin's PetServiceClient(protocolClient).
func ktStubOf(v ts.Node, connect bool) string {
	for v.Kind() == "call_expression" {
		callee, _, _ := callParts(v)
		p := ktDotted(callee)
		if p == nil {
			// stub.withDeadlineAfter(...): the stub under the builder.
			if callee.Kind() != "navigation_expression" {
				return ""
			}
			nk := callee.NamedChildren()
			if !strings.HasPrefix(suffixName(nk[len(nk)-1]), "with") {
				return ""
			}
			v = nk[0]
			continue
		}
		last := p[len(p)-1]
		switch {
		case stubFactories[last] && len(p) > 1:
			if s, ok := strings.CutSuffix(p[len(p)-2], "Grpc"); ok && s != "" {
				return s
			}
			return ""
		case ktStubService(last) != "":
			return ktStubService(last)
		case connect && strings.HasSuffix(last, "Client") && len(last) > len("Client") && upper(last):
			return strings.TrimSuffix(last, "Client")
		}
		return ""
	}
	return ""
}

func (f *kfile) grpc(root ts.Node) {
	stubs := map[string]string{} // property, parameter or local -> service
	root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "property_declaration", "class_parameter", "parameter":
			var name string
			var typ []string
			var init ts.Node
			for _, c := range n.NamedChildren() {
				switch c.Kind() {
				case "variable_declaration":
					if id := c.ChildOfKind("simple_identifier"); !id.IsNull() {
						name = ktName(id)
					}
					for _, x := range c.NamedChildren() {
						if p := ktTypePath(x); p != nil {
							typ = p
						}
					}
				case "simple_identifier":
					name = ktName(c)
				case "user_type", "nullable_type":
					typ = ktTypePath(c)
				case "modifiers", "binding_pattern_kind", "receiver_type", "parameter_modifiers":
				default:
					if init.IsNull() {
						init = c
					}
				}
			}
			if name == "" {
				return true
			}
			svc := ""
			if typ != nil {
				t := typ[len(typ)-1]
				svc = ktStubService(t)
				if svc == "" && strings.HasSuffix(t, "Client") && len(typ) == 1 && f.importsConnect() {
					svc = strings.TrimSuffix(t, "Client")
				}
			}
			if svc == "" && !init.IsNull() {
				svc = ktStubOf(init, f.importsConnect())
			}
			if svc != "" {
				stubs[name] = svc
			}
		}
		return true
	})
	if len(stubs) > 0 {
		root.Walk(func(n ts.Node) bool {
			if n.Kind() != "call_expression" {
				return true
			}
			callee, _, _ := callParts(n)
			if callee.Kind() != "navigation_expression" {
				return true
			}
			nk := callee.NamedChildren()
			name := suffixName(nk[len(nk)-1])
			if name == "" || strings.HasPrefix(name, "with") {
				return true
			}
			obj := nk[0]
			for obj.Kind() == "call_expression" {
				c, _, _ := callParts(obj)
				if c.Kind() != "navigation_expression" {
					break
				}
				ck := c.NamedChildren()
				if !strings.HasPrefix(suffixName(ck[len(ck)-1]), "with") {
					break
				}
				obj = ck[0]
			}
			key := ""
			switch obj.Kind() {
			case "simple_identifier":
				key = ktName(obj)
			case "navigation_expression":
				// this.stub
				if k := obj.NamedChildren(); len(k) == 2 && k[0].Kind() == "this_expression" {
					key = suffixName(k[1])
				}
			}
			if svc, ok := stubs[key]; ok {
				line := n.StartLine()
				f.r.refs = append(f.r.refs, extract.Ref{Src: f.innermost(line), Kind: "calls", Line: line,
					Span: svc + "." + upperFirst(name), NodeKind: "rpc"})
			}
			return true
		})
	}
	for _, d := range f.r.mod.Defs {
		if d.Kind != "class" {
			continue
		}
		svc := ""
		for _, b := range d.Bases {
			if s := grpcBase(b.Path); s != "" {
				svc = strings.TrimSuffix(s, "Coroutine")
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

// importsConnect reports whether the file imports Connect-Kotlin, whose
// generated clients are named <Service>Client.
func (f *kfile) importsConnect() bool {
	for _, im := range f.r.imports {
		if strings.HasPrefix(im.pkg, "com.connectrpc") || strings.HasPrefix(im.pkg, "build.buf.connect") {
			return true
		}
	}
	return false
}
