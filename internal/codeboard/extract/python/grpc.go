package python

import (
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// gRPC in Python, as grpcio-tools generates it (*_pb2_grpc.py):
//
//   - The stub sets one attribute per rpc from its full procedure:
//     self.GetPet = channel.unary_unary('/shop.v1.PetService/GetPet', ...).
//     That attribute references the rpc, extracted, and the generated
//     PetServiceServicer's methods of the same service implement theirs.
//   - A class based on a ...Servicer (class Pets(pets_pb2_grpc.PetServiceServicer))
//     implements the rpcs its methods are named after, inferred: the rpc is
//     found by its qualified name's suffix (PetService.GetPet) among rpcs.
//   - A variable or attribute holding a ...Stub(channel) calls the rpc of
//     each method called on it, inferred.

var stubCalls = map[string]bool{"unary_unary": true, "unary_stream": true, "stream_unary": true, "stream_stream": true}

func (f *file) grpc(root ts.Node) {
	services := map[string]string{} // short service name -> full proto name, from procedures
	stubs := map[string]string{}    // variable or self attribute -> service
	root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "assignment":
			left, right := n.ChildByField("left"), n.ChildByField("right")
			if right.Kind() != "call" {
				return true
			}
			fn := right.ChildByField("function")
			// self.GetPet = channel.unary_unary('/shop.v1.PetService/GetPet', ...)
			if fn.Kind() == "attribute" && stubCalls[fn.ChildByField("attribute").Text()] && left.Kind() == "attribute" {
				if proc, ok := firstString(right.ChildByField("arguments")); ok {
					if svc, rpc, ok := procedure(proc); ok {
						short := svc[strings.LastIndexByte(svc, '.')+1:]
						services[short] = svc
						if key := f.attrKey(n, left.ChildByField("attribute").Text()); key != "" {
							f.refs = append(f.refs, extract.Ref{Src: key, Kind: "references", Line: n.StartLine(),
								Qualified: svc + "." + rpc, NodeKind: "rpc"})
						}
					}
				}
				return true
			}
			// stub = pets_pb2_grpc.PetServiceStub(channel)
			name := fn.Text()
			name = name[strings.LastIndexByte(name, '.')+1:]
			if svc, ok := strings.CutSuffix(name, "Stub"); ok && svc != "" {
				stubs[left.Text()] = svc
			}
		case "call":
			fn := n.ChildByField("function")
			if fn.Kind() != "attribute" {
				return true
			}
			obj := fn.ChildByField("object").Text()
			if svc, ok := stubs[obj]; ok {
				rpc := fn.ChildByField("attribute").Text()
				if rpc != "" && isUpperFirst(rpc) {
					line := n.StartLine()
					f.refs = append(f.refs, extract.Ref{Src: f.innermost(line), Kind: "calls", Line: line,
						Span: svc + "." + strings.TrimSuffix(rpc, ".future"), NodeKind: "rpc"})
				}
			}
		}
		return true
	})
	for _, d := range f.mod.Defs {
		if d.Kind != "class" {
			continue
		}
		var svc string
		if s, ok := strings.CutSuffix(d.Name, "Servicer"); ok && len(d.Bases) > 0 && baseIsObject(d) {
			svc = s // the generated servicer itself
		} else {
			for _, b := range d.Bases {
				if s, ok := strings.CutSuffix(b.Path[len(b.Path)-1], "Servicer"); ok && s != "" {
					svc = s
				}
			}
		}
		if svc == "" {
			continue
		}
		for _, m := range f.mod.Defs {
			if m.Parent != d || m.Kind != "method" || !isUpperFirst(m.Name) {
				continue
			}
			r := extract.Ref{Src: m.Key, Kind: "implements", Line: m.StartLine, NodeKind: "rpc"}
			if full, ok := services[svc]; ok && baseIsObject(d) {
				r.Qualified = full + "." + m.Name
			} else {
				r.Span = svc + "." + m.Name
			}
			f.refs = append(f.refs, r)
		}
	}
}

// procedure splits "/shop.v1.PetService/GetPet".
func procedure(p string) (svc, rpc string, ok bool) {
	p = strings.TrimPrefix(p, "/")
	svc, rpc, ok = strings.Cut(p, "/")
	return svc, rpc, ok && svc != "" && rpc != "" && !strings.Contains(rpc, "/")
}

// attrKey is the key of the field an assignment to self.<name> declares
// in its class, or "".
func (f *file) attrKey(n ts.Node, name string) string {
	line := n.StartLine()
	for _, d := range f.mod.Defs {
		if d.Kind == resolve.FieldKind && d.Name == name && d.Parent != nil && d.Parent.StartLine <= line && line <= d.Parent.EndLine {
			return d.Key
		}
	}
	return ""
}

// baseIsObject reports a class based on object alone, as generated
// servicers are.
func baseIsObject(d *resolve.Def) bool {
	return len(d.Bases) == 1 && strings.Join(d.Bases[0].Path, ".") == "object"
}

func isUpperFirst(s string) bool { return s != "" && s[0] >= 'A' && s[0] <= 'Z' }
