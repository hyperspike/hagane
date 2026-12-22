package swift

import (
	"regexp"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// gRPC in Swift, as grpc-swift (1 and 2) and Connect-Swift generate it. A
// generated type carries the proto package in its name: package shop.v1's
// PetService is Shop_V1_PetService.
//
//   - Types conforming to a provider protocol (Shop_V1_PetServiceProvider,
//     ...AsyncProvider in grpc-swift 1; Shop_V1_PetService.ServiceProtocol,
//     .SimpleServiceProtocol or .StreamingServiceProtocol in grpc-swift 2),
//     directly or in an extension, implement the rpcs their methods are
//     named after: getPet is GetPet.
//   - A constant or variable holding a generated client
//     (Shop_V1_PetServiceAsyncClient, ...NIOClient, Connect-Swift's
//     Shop_V1_PetServiceClient, grpc-swift 2's Shop_V1_PetService.Client)
//     calls the rpc of each method called on it.
//
// The rpc is found by its qualified name's suffix (PetService.GetPet)
// among rpcs, inferred.

var (
	providerSuffixes = []string{"AsyncProvider", "Provider"}
	protocols2       = map[string]bool{"ServiceProtocol": true, "SimpleServiceProtocol": true, "StreamingServiceProtocol": true}
	clientSuffixes   = []string{"AsyncClient", "NIOClient", "ClientProtocol", "ClientInterface", "Client"}
	clientDecl       = regexp.MustCompile(`\b(?:let|var)\s+(\w+)\s*(?::\s*(?:any\s+|some\s+)?([\w.]+)[^=\n]*)?(?:=\s*([\w.]+)\s*(?:<[^>]*>)?\s*\()?`)
	memberCall       = regexp.MustCompile(`\b(?:self\.)?(\w+)\s*\.\s*([a-z]\w*)\s*\(`)
)

// grpcName strips the proto package prefix from a generated type name:
// Shop_V1_PetService is PetService.
func grpcName(s string) string { return s[strings.LastIndexByte(s, '_')+1:] }

// providerService is the service a conformance names, or "".
func providerService(p []string) string {
	last := p[len(p)-1]
	if len(p) >= 2 && protocols2[last] {
		return grpcName(p[len(p)-2])
	}
	for _, suf := range providerSuffixes {
		if s, ok := strings.CutSuffix(last, suf); ok && strings.Contains(s, "_") {
			return grpcName(s)
		}
	}
	return ""
}

// clientService is the service a client type names, or "".
func clientService(t string) string {
	p := strings.Split(t, ".")
	last := p[len(p)-1]
	if len(p) >= 2 && last == "Client" {
		return grpcName(p[len(p)-2])
	}
	for _, suf := range clientSuffixes {
		if s, ok := strings.CutSuffix(last, suf); ok && strings.Contains(s, "_") {
			return grpcName(s)
		}
	}
	return ""
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func (f *file) grpc(src []byte) {
	// Conformances by type name, from declarations and extensions.
	conforms := map[string]string{}
	for _, d := range f.r.mod.Defs {
		for _, b := range d.Bases {
			if s := providerService(b.Path); s != "" {
				conforms[d.Name] = s
			}
		}
	}
	for _, x := range f.r.mod.Extensions {
		for _, b := range x.Bases {
			if s := providerService(b.Path); s != "" {
				conforms[x.Of.Path[len(x.Of.Path)-1]] = s
			}
		}
	}
	for _, d := range f.r.mod.Defs {
		if d.Kind != "method" || d.Name == "init" || d.Name == "deinit" {
			continue
		}
		var owner string
		switch {
		case d.Parent != nil:
			owner = d.Parent.Name
		case d.ImplOf != nil:
			owner = d.ImplOf.Path[len(d.ImplOf.Path)-1]
		}
		if svc, ok := conforms[owner]; ok && owner != "" {
			f.refs = append(f.refs, extract.Ref{Src: d.Key, Kind: "implements", Line: d.StartLine,
				Span: svc + "." + upperFirst(d.Name), NodeKind: "rpc"})
		}
	}
	text := string(src)
	clients := map[string]string{}
	for _, m := range clientDecl.FindAllStringSubmatch(text, -1) {
		for _, t := range m[2:] {
			if s := clientService(t); s != "" && t != "" {
				clients[m[1]] = s
			}
		}
	}
	if len(clients) == 0 {
		return
	}
	for _, m := range memberCall.FindAllStringSubmatchIndex(text, -1) {
		svc, ok := clients[text[m[2]:m[3]]]
		if !ok {
			continue
		}
		line := 1 + strings.Count(text[:m[0]], "\n")
		f.refs = append(f.refs, extract.Ref{Src: f.innermost(line), Kind: "calls", Line: line,
			Span: svc + "." + upperFirst(text[m[4]:m[5]]), NodeKind: "rpc"})
	}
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
