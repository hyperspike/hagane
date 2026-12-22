package golang

import (
	"go/constant"
	"go/types"
	"regexp"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Links from generated RPC code to the protobuf rpcs it serves and calls.
//
// connect-go and grpc-go generate one string constant per rpc that holds
// its procedure, "/codeboard.v1.GraphService/Ingest":
// GraphServiceIngestProcedure (connect-go) and
// GraphService_Ingest_FullMethodName (grpc-go). The procedure names the
// rpc exactly, and the generated interfaces beside it are named after its
// service: GraphServiceHandler (connect-go) and GraphServiceServer
// (grpc-go) on the serving side, GraphServiceClient on the calling side.
// So each rpc gets edges, extracted, through extract.Link's qualified-name
// refs:
//
//   - the constant references the rpc;
//   - the serving interface's method implements it, and so does the method
//     of every corpus type that satisfies that interface;
//   - the client interface's method references it, so calls to the client
//     (which go/types already resolves to that method) lead to the rpc,
//     and so does the generated client struct's (graphServiceClient).
//
// Twirp generates one PathPrefix constant per service,
// PetServicePathPrefix = "/twirp/shop.v1.PetService/", and one interface
// named after the service (PetService) that both its clients and servers
// satisfy. The interface's methods are the rpcs: they reference them, so
// calls through the interface lead to the rpc; corpus types satisfying it
// implement them, except the generated clients (petServiceProtobufClient,
// petServiceJSONClient), which reference them. Each rpc is also served
// over HTTP as POST <prefix><Method> (POST /twirp/shop.v1.PetService/GetPet):
// a route node in the generated package that implements the rpc, so
// front-end requests to it reach the rpc and its implementations.

// procedure matches a generated procedure value: "/package.Service/Method".
var procedure = regexp.MustCompile(`^/((?:[A-Za-z_][A-Za-z0-9_]*\.)*([A-Za-z_][A-Za-z0-9_]*))/([A-Za-z_][A-Za-z0-9_]*)$`)

// twirpPrefix matches a Twirp service's path prefix: "/twirp/shop.v1.PetService/".
var twirpPrefix = regexp.MustCompile(`^(?:/[A-Za-z0-9_.-]+)*/((?:[A-Za-z_][A-Za-z0-9_]*\.)*([A-Za-z_][A-Za-z0-9_]*))/$`)

// rpcService is a service whose generated code is in one package.
type rpcService struct {
	pkg     *types.Package
	short   string            // GraphService
	methods map[string]string // Go method name -> rpc qualified name
	twirp   bool              // the service interface is named short
}

// emitRPCs records the refs described above. It runs after
// emitImplements, over the same library packages.
func (e *emitter) emitRPCs(importPaths []string) {
	var services []*rpcService
	for _, ip := range importPaths {
		tp := e.s.libs[ip]
		if tp == nil {
			continue
		}
		scope := tp.Scope()
		byService := map[string]*rpcService{}
		for _, name := range scope.Names() {
			c, ok := scope.Lookup(name).(*types.Const)
			if !ok || c.Val().Kind() != constant.String {
				continue
			}
			if strings.HasSuffix(name, "PathPrefix") {
				if s := e.twirpService(tp, c); s != nil {
					services = append(services, s)
				}
				continue
			}
			if !strings.HasSuffix(name, "Procedure") && !strings.HasSuffix(name, "_FullMethodName") {
				continue
			}
			m := procedure.FindStringSubmatch(constant.StringVal(c.Val()))
			if m == nil {
				continue
			}
			full, short, method := m[1], m[2], m[3]
			rpc := full + "." + method
			if key, ok := e.keyOf(c); ok {
				e.rpcRef(key, "references", rpc, c)
			}
			s := byService[full]
			if s == nil {
				s = &rpcService{pkg: tp, short: short, methods: map[string]string{}}
				byService[full] = s
				services = append(services, s)
			}
			s.methods[method] = rpc
		}
	}
	if len(services) == 0 {
		return
	}
	type handler struct {
		iface *types.Interface
		svc   *rpcService
	}
	var handlers []handler
	for _, s := range services {
		suffixes := []string{"Handler", "Server", "Client"}
		if s.twirp {
			suffixes = []string{""}
		}
		for _, suffix := range suffixes {
			tn, ok := s.pkg.Scope().Lookup(s.short + suffix).(*types.TypeName)
			if !ok {
				continue
			}
			it, ok := tn.Type().Underlying().(*types.Interface)
			if !ok {
				continue
			}
			kind := "implements"
			if suffix == "Client" || s.twirp {
				kind = "references"
			}
			for i := range it.NumMethods() {
				m := it.Method(i)
				if rpc, ok := s.methods[m.Name()]; ok {
					if key, ok := e.keyOf(m); ok {
						e.rpcRef(key, kind, rpc, m)
					}
				}
			}
			if suffix != "Client" && it.NumMethods() > 0 {
				handlers = append(handlers, handler{it, s})
			}
		}
	}
	// Every corpus type that serves a service implements its rpcs.
	for _, ip := range importPaths {
		tp := e.s.libs[ip]
		if tp == nil {
			continue
		}
		scope := tp.Scope()
		for _, name := range scope.Names() {
			tn, ok := scope.Lookup(name).(*types.TypeName)
			if !ok || tn.IsAlias() {
				continue
			}
			n, ok := tn.Type().(*types.Named)
			if !ok || n.TypeParams().Len() > 0 || types.IsInterface(n) || !validType(n.Underlying()) {
				continue
			}
			mset := types.NewMethodSet(types.NewPointer(n))
			for _, h := range handlers {
				if !satisfies(mset, h.iface) {
					continue
				}
				// connect-go gives the client and the handler the same
				// signatures, so the generated client struct
				// (graphServiceClient) satisfies the handler: it calls
				// the rpcs rather than serving them.
				kind := "implements"
				if tp == h.svc.pkg && (name == lowerFirst(h.svc.short)+"Client" ||
					h.svc.twirp && strings.HasPrefix(name, lowerFirst(h.svc.short)) && strings.HasSuffix(name, "Client")) {
					kind = "references"
				}
				for i := range h.iface.NumMethods() {
					m := h.iface.Method(i)
					rpc, ok := h.svc.methods[m.Name()]
					if !ok {
						continue
					}
					sel := mset.Lookup(m.Pkg(), m.Name())
					if sel == nil {
						continue
					}
					if key, ok := e.keyOf(sel.Obj()); ok {
						e.rpcRef(key, kind, rpc, sel.Obj())
					}
				}
			}
		}
	}
	slices.SortFunc(e.rpcs, func(a, b extract.Ref) int {
		return strings.Compare(a.Src+"\x00"+a.Kind+"\x00"+a.Qualified, b.Src+"\x00"+b.Kind+"\x00"+b.Qualified)
	})
	e.rpcs = slices.CompactFunc(e.rpcs, func(a, b extract.Ref) bool {
		return a.Src == b.Src && a.Kind == b.Kind && a.Qualified == b.Qualified
	})
}

// twirpService is the service a Twirp PathPrefix constant names, with the
// rpcs its service interface declares, or nil.
func (e *emitter) twirpService(tp *types.Package, c *types.Const) *rpcService {
	m := twirpPrefix.FindStringSubmatch(constant.StringVal(c.Val()))
	if m == nil {
		return nil
	}
	full, short := m[1], m[2]
	tn, ok := tp.Scope().Lookup(short).(*types.TypeName)
	if !ok {
		return nil
	}
	it, ok := tn.Type().Underlying().(*types.Interface)
	if !ok || it.NumMethods() == 0 {
		return nil
	}
	s := &rpcService{pkg: tp, short: short, methods: map[string]string{}, twirp: true}
	for i := range it.NumMethods() {
		s.methods[it.Method(i).Name()] = full + "." + it.Method(i).Name()
	}
	key, ok := e.keyOf(c)
	if !ok {
		return s
	}
	rel, id := e.keyFile[key], e.ids[tp.Path()]
	line := e.line(c.Pos())
	prefix := constant.StringVal(c.Val())
	for i := range it.NumMethods() {
		method := it.Method(i).Name()
		rpc := s.methods[method]
		e.rpcRef(key, "references", rpc, c)
		qual := "POST " + prefix + method
		route := id + "::route:" + qual
		if _, seen := e.keyFile[route]; !seen && e.node(rel, codegraph.Node{Key: route, Kind: "route", Name: qual,
			QualifiedName: qual, StartLine: line, EndLine: line}) {
			e.extracted(rel, route, "contains", line)
			e.extracted(key, route, "references", line)
			e.rpcRef(route, "implements", rpc, c)
		}
	}
	return s
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

func (e *emitter) rpcRef(src, kind, rpc string, obj types.Object) {
	e.rpcs = append(e.rpcs, extract.Ref{Src: src, Kind: kind, Line: e.line(obj.Pos()), Qualified: rpc, NodeKind: "rpc"})
}
