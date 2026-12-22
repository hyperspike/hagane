package java

import (
	"regexp"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// HTTP routes, client requests and OpenAPI links in Java.
//
// Routes are route nodes keyed `<file>::route:<METHOD> <path>`, which
// extract.Link matches client requests and OpenAPI operations against. A
// route is a member of its class and references its handler method:
//
//   - Spring: @GetMapping, @PostMapping, @PutMapping, @DeleteMapping,
//     @PatchMapping and @RequestMapping(value or path, method) on methods,
//     under the class's @RequestMapping prefixes. Controllers and the
//     interfaces openapi-generator writes for them both count. A
//     ${property:default} placeholder is its default.
//   - JAX-RS (Jakarta EE, Quarkus): @GET, @POST, ... with @Path on the
//     method and the class.
//   - Micronaut: @Get, @Post, ... under @Controller("/x").
//
// Client interfaces declare requests rather than routes: Spring Cloud
// OpenFeign's @FeignClient (with its path), Spring's HTTP interfaces
// (@GetExchange under @HttpExchange), Micronaut's @Client and Retrofit's
// @GET("pets/{id}") (a verb with a path, which JAX-RS's never has). Calls
// are requests too:
//
//   - RestTemplate: getForObject, getForEntity, postForObject,
//     postForEntity, postForLocation, put, patchForObject, delete and
//     exchange(url, HttpMethod.X, ...);
//   - WebClient, RestClient and WebTestClient: get().uri(url) and
//     method(HttpMethod.X).uri(url);
//   - get, post, put, patch, delete and head with a URL first, as MockMvc's
//     request builders and RestAssured take it.
//
// OpenAPI: @Operation(operationId = "x") (springdoc, swagger) on a method
// implements that operation, extracted; @Schema(name = "Pet") on a class
// references the schema, extracted, and a model class openapi-generator
// marked @Generated references the schema of its name, inferred.

var (
	mappingVerbs = map[string]string{"GetMapping": "GET", "PostMapping": "POST", "PutMapping": "PUT", "DeleteMapping": "DELETE",
		"PatchMapping": "PATCH", "RequestMapping": "",
		"GetExchange": "GET", "PostExchange": "POST", "PutExchange": "PUT", "DeleteExchange": "DELETE", "PatchExchange": "PATCH",
		"HttpExchange": ""}
	jaxrsVerbs      = map[string]string{"GET": "GET", "POST": "POST", "PUT": "PUT", "DELETE": "DELETE", "PATCH": "PATCH", "HEAD": "HEAD", "OPTIONS": "OPTIONS"}
	micronautVerbs  = map[string]string{"Get": "GET", "Post": "POST", "Put": "PUT", "Delete": "DELETE", "Patch": "PATCH", "Head": "HEAD", "Options": "OPTIONS"}
	restTemplate    = map[string]string{"getForObject": "GET", "getForEntity": "GET", "postForObject": "POST", "postForEntity": "POST", "postForLocation": "POST", "put": "PUT", "patchForObject": "PATCH", "delete": "DELETE"}
	callVerbs       = map[string]string{"get": "GET", "post": "POST", "put": "PUT", "patch": "PATCH", "delete": "DELETE", "head": "HEAD"}
	placeholder     = regexp.MustCompile(`\$\{[^:}]*(?::([^}]*))?\}`)
	regexParam      = regexp.MustCompile(`\{\s*([A-Za-z_]\w*)\s*:[^}]*\}`)
	openAPIGenerate = regexp.MustCompile(`openapitools|swagger-codegen|io\.swagger\.codegen`)
)

// webClass is what a type's annotations say about its methods' routes.
type webClass struct {
	prefixes []string
	client   bool   // a client interface: its mappings are requests
	jaxrs    string // the class's JAX-RS @Path
	server   bool   // Micronaut @Controller
}

// annotation is a parsed annotation, Java's or Kotlin's: its simple name
// and its arguments.
type annotation struct {
	name string
	// qual is the name as written: "Scheduled", "CommandLine.Command" or
	// fully qualified (entrypoints.go).
	qual  string
	value []ts.Node            // the positional value (or values of an array)
	pairs map[string][]ts.Node // named arguments
	line  int
	// str reads a constant string value in the annotation's language.
	str func(ts.Node) (string, bool)
}

func annotationsOf(n ts.Node) []annotation {
	var out []annotation
	for _, a := range n.ChildOfKind("modifiers").NamedChildren() {
		if a.Kind() != "annotation" && a.Kind() != "marker_annotation" {
			continue
		}
		qual := strings.Join(strings.Fields(a.ChildByField("name").Text()), "")
		name := qual[strings.LastIndexByte(qual, '.')+1:]
		an := annotation{name: name, qual: qual, pairs: map[string][]ts.Node{}, line: a.StartLine(), str: javaString}
		for _, arg := range a.ChildByField("arguments").NamedChildren() {
			if arg.Kind() == "element_value_pair" {
				an.pairs[arg.ChildByField("key").Text()] = values(arg.ChildByField("value"))
			} else {
				an.value = append(an.value, values(arg)...)
			}
		}
		out = append(out, an)
	}
	return out
}

func values(v ts.Node) []ts.Node {
	if v.Kind() == "element_value_array_initializer" {
		return v.NamedChildren()
	}
	return []ts.Node{v}
}

// strings is an annotation's string values for the first of keys that it
// has (the positional value counts as "value").
func (a annotation) strings(keys ...string) ([]string, bool) {
	for _, k := range keys {
		vs, ok := a.pairs[k]
		if k == "value" && !ok && a.value != nil {
			vs, ok = a.value, true
		}
		if !ok {
			continue
		}
		var out []string
		for _, v := range vs {
			if s, ok := a.str(v); ok {
				out = append(out, s)
			}
		}
		return out, true
	}
	return nil, false
}

// javaString is a string literal's value, or a constant concatenation of
// literals.
func javaString(n ts.Node) (string, bool) {
	switch n.Kind() {
	case "string_literal":
		t := n.Text()
		if strings.HasPrefix(t, `"""`) {
			return "", false
		}
		return strings.Trim(t, `"`), true
	case "binary_expression":
		l, ok1 := javaString(n.ChildByField("left"))
		r, ok2 := javaString(n.ChildByField("right"))
		return l + r, ok1 && ok2
	}
	return "", false
}

// webClassOf reads a type's annotations.
func webClassOf(n ts.Node) *webClass { return webClassFrom(annotationsOf(n)) }

// webClassFrom reads a type's annotations, Java's or Kotlin's.
func webClassFrom(anns []annotation) *webClass {
	w := &webClass{}
	found := false
	for _, a := range anns {
		switch a.name {
		case "RequestMapping", "HttpExchange":
			if ps, ok := a.strings("value", "path", "url"); ok && len(ps) > 0 {
				w.prefixes = ps
			}
			w.client = w.client || a.name == "HttpExchange"
			found = true
		case "FeignClient":
			w.client, found = true, true
			if ps, ok := a.strings("path"); ok {
				w.prefixes = ps
			}
		case "Path":
			if ps, ok := a.strings("value"); ok && len(ps) > 0 {
				w.jaxrs, found = ps[0], true
			}
		case "Controller":
			if ps, ok := a.strings("value"); ok && len(ps) > 0 {
				w.prefixes, w.server, found = ps, true, true
			}
		case "Client":
			w.client, found = true, true
			if ps, ok := a.strings("value", "path"); ok {
				w.prefixes = ps
			}
		}
	}
	if !found {
		return nil
	}
	return w
}

// methodRoutes records the routes (or, in a client, the requests) a
// method's annotations declare.
func (f *file) methodRoutes(n ts.Node, d *resolve.Def, cls *webClass) {
	f.r.annotatedRoutes(annotationsOf(n), d, cls)
}

// annotatedRoutes records the routes (or, in a client, the requests) a
// method's annotations declare, in Java or Kotlin. Retrofit's @GET("x")
// and the other verbs with a path, and @HTTP(method, path), are requests
// relative to the client's base URL; JAX-RS's take no argument.
func (r *raw) annotatedRoutes(anns []annotation, d *resolve.Def, cls *webClass) {
	type mapping struct {
		methods, paths []string
		line           int
	}
	var maps []mapping
	jaxPath, jaxMethods, jaxLine := "", []string(nil), 0
	for _, a := range anns {
		if verb, ok := mappingVerbs[a.name]; ok {
			paths, _ := a.strings("value", "path", "url")
			if len(paths) == 0 {
				paths = []string{""}
			}
			methods := []string{verb}
			if verb == "" {
				methods = nil
				for _, m := range a.pairs["method"] {
					t := m.Text()
					methods = append(methods, strings.ToUpper(t[strings.LastIndexByte(t, '.')+1:]))
				}
				if len(methods) == 0 {
					methods = []string{""}
				}
			}
			maps = append(maps, mapping{methods, paths, a.line})
			continue
		}
		if verb, ok := jaxrsVerbs[a.name]; ok && len(a.value) == 0 && len(a.pairs) == 0 {
			jaxMethods, jaxLine = append(jaxMethods, verb), a.line
			continue
		}
		if verb, ok := jaxrsVerbs[a.name]; ok || a.name == "HTTP" {
			// Retrofit.
			paths, _ := a.strings("value", "path")
			if a.name == "HTTP" {
				ms, _ := a.strings("method")
				if len(ms) != 1 {
					continue
				}
				verb = strings.ToUpper(ms[0])
			}
			for _, p := range paths {
				if !strings.Contains(p, "://") {
					p = "/" + strings.TrimPrefix(p, "/")
				}
				if rp := extract.RequestPath(routePath(p)); rp != "" {
					r.refs = append(r.refs, extract.Ref{Src: d.Key, Kind: "calls", Line: a.line, Route: verb + " " + rp})
				}
			}
			continue
		}
		if verb, ok := micronautVerbs[a.name]; ok {
			paths, _ := a.strings("value", "uri")
			if len(paths) == 0 {
				paths = []string{""}
			}
			maps = append(maps, mapping{[]string{verb}, paths, a.line})
			continue
		}
		switch a.name {
		case "Path":
			if ps, ok := a.strings("value"); ok && len(ps) > 0 {
				jaxPath = ps[0]
			}
		case "Operation", "ApiOperation":
			key := "operationId"
			if a.name == "ApiOperation" {
				key = "nickname"
			}
			if ids, ok := a.strings(key); ok && len(ids) == 1 && ids[0] != "" {
				r.refs = append(r.refs, extract.Ref{Src: d.Key, Kind: "implements", Line: a.line, NodeKind: "operation", Name: ids[0]})
			}
		}
	}
	if len(jaxMethods) > 0 {
		prefix := ""
		if cls != nil {
			prefix = cls.jaxrs
		}
		maps = append(maps, mapping{jaxMethods, []string{joinPath(prefix, jaxPath)}, jaxLine})
	}
	prefixes := []string{""}
	if cls != nil && len(cls.prefixes) > 0 {
		prefixes = cls.prefixes
	}
	for _, m := range maps {
		for _, prefix := range prefixes {
			for _, p := range m.paths {
				full := routePath(joinPath(prefix, p))
				for _, method := range m.methods {
					if cls != nil && cls.client {
						if rp := extract.RequestPath(full); rp != "" {
							if method == "" {
								method = "GET"
							}
							r.refs = append(r.refs, extract.Ref{Src: d.Key, Kind: "calls", Line: m.line, Route: method + " " + rp})
						}
						continue
					}
					r.route(d, method, full, m.line)
				}
			}
		}
	}
}

// generatedAPI links an overriding method of a class that implements an
// openapi-generator interface (PetsApi, generated at build time and often
// not in the repository) to the operation the method is named after:
// openapi-generator names each interface method by its operationId.
func (f *file) generatedAPI(n ts.Node, d *resolve.Def) {
	f.r.generatedAPI(d, hasAnnotation(n, "Override"))
}

func (r *raw) generatedAPI(d *resolve.Def, override bool) {
	cls := d.Parent
	if cls == nil || !override {
		return
	}
	for _, b := range cls.Bases {
		// Kotlin leaves a bare supertype's kind to the resolver.
		if (b.Kind == "implements" || b.Kind == "") && strings.HasSuffix(b.Path[len(b.Path)-1], "Api") {
			r.refs = append(r.refs, extract.Ref{Src: d.Key, Kind: "implements", Line: d.StartLine,
				NodeKind: "operation", Name: d.Name, Inferred: true})
			return
		}
	}
}

func hasAnnotation(n ts.Node, name string) bool {
	for _, a := range annotationsOf(n) {
		if a.name == name {
			return true
		}
	}
	return false
}

// route declares a route node in d's class that references d.
func (r *raw) route(handler *resolve.Def, method, p string, line int) {
	qual := strings.TrimSpace(method + " " + p)
	key := r.mod.Path + "::route:" + qual
	for _, d := range r.mod.Defs {
		if d.Key == key {
			return
		}
	}
	d := &resolve.Def{Key: key, Kind: "route", Name: qual, Qualified: qual, Signature: qual, StartLine: line, EndLine: line,
		Parent: handler.Parent}
	d.AddUse(resolve.Use{Path: []string{handler.Name}, Line: line})
	r.mod.Defs = append(r.mod.Defs, d)
}

// typeSchema links a model class to its OpenAPI schema.
func (f *file) typeSchema(n ts.Node, d *resolve.Def) { f.r.typeSchema(annotationsOf(n), d) }

func (r *raw) typeSchema(anns []annotation, d *resolve.Def) {
	for _, a := range anns {
		switch a.name {
		case "Schema", "ApiModel":
			names, _ := a.strings("name", "value")
			if len(names) == 1 && names[0] != "" && !strings.Contains(names[0], " ") {
				r.refs = append(r.refs, extract.Ref{Src: d.Key, Kind: "references", Line: a.line, NodeKind: "schema", Name: names[0]})
				return
			}
		case "Generated":
			if gen, _ := a.strings("value"); len(gen) > 0 && openAPIGenerate.MatchString(gen[0]) {
				r.refs = append(r.refs, extract.Ref{Src: d.Key, Kind: "references", Line: a.line, NodeKind: "schema", Name: d.Name, Inferred: true})
				return
			}
		}
	}
}

// requests records the HTTP client calls in a file.
func (f *file) requests(root ts.Node) {
	root.Walk(func(n ts.Node) bool {
		if n.Kind() != "method_invocation" {
			return true
		}
		name := n.ChildByField("name").Text()
		args := n.ChildByField("arguments").NamedChildren()
		var method string
		var url ts.Node
		switch {
		case name == "uri" && len(args) > 0:
			// client.get().uri(url), client.method(HttpMethod.X).uri(url)
			obj := n.ChildByField("object")
			if obj.Kind() != "method_invocation" {
				return true
			}
			on := obj.ChildByField("name").Text()
			if v := callVerbs[on]; v != "" && len(obj.ChildByField("arguments").NamedChildren()) == 0 {
				method = v
			} else if on == "method" {
				if oa := obj.ChildByField("arguments").NamedChildren(); len(oa) == 1 {
					t := oa[0].Text()
					method = strings.ToUpper(t[strings.LastIndexByte(t, '.')+1:])
				}
			}
			url = args[0]
		case restTemplate[name] != "" && len(args) > 0:
			method, url = restTemplate[name], args[0]
		case name == "exchange" && len(args) > 1:
			t := args[1].Text()
			method, url = strings.ToUpper(t[strings.LastIndexByte(t, '.')+1:]), args[0]
		case callVerbs[name] != "" && len(args) > 0:
			method, url = callVerbs[name], args[0]
		}
		if method == "" || url.IsNull() {
			return true
		}
		s := urlText(url)
		if s == "" {
			return true
		}
		if p := extract.RequestPath(s); p != "" {
			line := n.StartLine()
			f.r.refs = append(f.r.refs, extract.Ref{Src: f.innermost(line), Kind: "calls", Line: line, Route: method + " " + p})
		}
		return true
	})
}

// urlText writes a URL expression with * for computed parts: a string or a
// concatenation (baseUrl + "/pets/" + id), whose leading base URL is
// dropped.
func urlText(n ts.Node) string {
	switch n.Kind() {
	case "string_literal":
		s, _ := javaString(n)
		return s
	case "binary_expression":
		if n.ChildByField("operator").Text() != "+" {
			return ""
		}
		l, r := n.ChildByField("left"), n.ChildByField("right")
		left := urlText(l)
		if left == "" && l.Kind() != "string_literal" && l.Kind() != "binary_expression" && !extract.IsBaseURL(l.Text()) {
			left = "*"
		}
		right := urlText(r)
		if right == "" && r.Kind() != "string_literal" {
			right = "*"
		}
		return left + right
	}
	return ""
}

// innermost is the key of the narrowest declaration spanning line, or the
// file's.
func (f *file) innermost(line int) string {
	key, span := f.rel, -1
	for _, d := range f.r.mod.Defs {
		if d.Kind != "route" && d.StartLine <= line && line <= d.EndLine && (span < 0 || d.EndLine-d.StartLine < span) {
			key, span = d.Key, d.EndLine-d.StartLine
		}
	}
	return key
}

// routePath writes a path with {name} parameters (Spring's {id:\d+} and
// JAX-RS's {id: [0-9]+} are {id}), /** as a subtree, a leading slash and
// no trailing one. A ${property:default} placeholder is its default.
func routePath(p string) string {
	p = placeholder.ReplaceAllString(p, "$1")
	p = regexParam.ReplaceAllString(p, "{$1}")
	if strings.HasSuffix(p, "/**") {
		p = strings.TrimSuffix(p, "/**") + "/{rest...}"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if len(p) > 1 {
		p = strings.TrimSuffix(p, "/")
	}
	return p
}

func joinPath(prefix, p string) string {
	prefix = placeholder.ReplaceAllString(prefix, "$1")
	switch {
	case p == "":
		return prefix
	case prefix == "":
		return p
	}
	return strings.TrimSuffix(prefix, "/") + "/" + strings.TrimPrefix(p, "/")
}
