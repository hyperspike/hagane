package cfamily

import (
	"regexp"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// gRPC in C++, as grpc_cpp_plugin generates it (pets.grpc.pb.h, usually
// build output):
//
//   - A class deriving from PetService::Service (or AsyncService or
//     CallbackService) implements the rpcs its methods are named after,
//     whether defined in the class or out of line.
//   - A stub, PetService::NewStub(channel) held in a variable or member
//     (or declared std::unique_ptr<PetService::Stub>), calls the rpc of each
//     method called on it: stub_->GetPet(...), stub_->async()->GetPet(...),
//     AsyncGetPet and PrepareAsyncGetPet.
//
// The rpc is found by its qualified name's suffix (PetService.GetPet)
// among rpcs, inferred.

var (
	stubInit = regexp.MustCompile(`(\w+)\s*(?:=|\(|\{)\s*(?:[\w:]+::)?(\w+)::NewStub\s*\(`)
	stubType = regexp.MustCompile(`(?:[\w:]+::)?(\w+)::Stub\s*>?\s*\*?\s*(\w+)\s*[;={(]`)
	services = map[string]bool{"Service": true, "AsyncService": true, "CallbackService": true}
)

func (f *file) grpc(root ts.Node, src []byte) {
	stubs := map[string]string{} // variable or member -> service
	for _, m := range stubInit.FindAllSubmatch(src, -1) {
		stubs[string(m[1])] = string(m[2])
	}
	for _, m := range stubType.FindAllSubmatch(src, -1) {
		stubs[string(m[2])] = string(m[1])
	}
	if len(stubs) > 0 {
		root.Walk(func(n ts.Node) bool {
			if n.Kind() != "call_expression" {
				return true
			}
			fn := n.ChildByField("function")
			if fn.Kind() != "field_expression" {
				return true
			}
			obj := fn.ChildByField("argument")
			// stub_->async()->GetPet(...)
			if obj.Kind() == "call_expression" {
				if of := obj.ChildByField("function"); of.Kind() == "field_expression" && of.ChildByField("field").Text() == "async" {
					obj = of.ChildByField("argument")
				}
			}
			name := obj.Text()
			if obj.Kind() == "field_expression" {
				name = obj.ChildByField("field").Text() // this->stub_
			}
			svc, ok := stubs[name]
			if !ok {
				return true
			}
			rpc := fn.ChildByField("field").Text()
			rpc = strings.TrimPrefix(strings.TrimPrefix(rpc, "PrepareAsync"), "Async")
			if rpc == "" || rpc == "async" {
				return true
			}
			line := n.StartLine()
			f.r.refs = append(f.r.refs, extract.Ref{Src: f.innermost(line), Kind: "calls", Line: line,
				Span: svc + "." + rpc, NodeKind: "rpc"})
			return true
		})
	}
	for _, d := range f.r.mod.Defs {
		if d.Kind != "class" && d.Kind != "struct" {
			continue
		}
		svc := ""
		for _, b := range d.Bases {
			if n := len(b.Path); n >= 2 && services[b.Path[n-1]] {
				svc = b.Path[n-2]
			}
		}
		if svc == "" {
			continue
		}
		for _, m := range f.r.mod.Defs {
			if m.Kind != "method" || !ownedBy(m, d) {
				continue
			}
			f.r.refs = append(f.r.refs, extract.Ref{Src: m.Key, Kind: "implements", Line: m.StartLine,
				Span: svc + "." + m.Name, NodeKind: "rpc"})
		}
	}
}

// ownedBy reports whether a method belongs to class d: declared in it, or
// defined out of line for it (Status PetServiceImpl::GetPet(...)).
func ownedBy(m, d *resolve.Def) bool {
	if m.Parent == d {
		return true
	}
	return m.ImplOf != nil && len(m.ImplOf.Path) > 0 && m.ImplOf.Path[len(m.ImplOf.Path)-1] == d.Name
}

// innermost is the key of the narrowest declaration spanning line, or the
// file's.
func (f *file) innermost(line int) string {
	key, span := f.rel, -1
	for _, d := range f.r.mod.Defs {
		if d.StartLine <= line && line <= d.EndLine && (span < 0 || d.EndLine-d.StartLine < span) {
			key, span = d.Key, d.EndLine-d.StartLine
		}
	}
	return key
}
