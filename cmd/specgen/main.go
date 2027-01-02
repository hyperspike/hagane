// Command specgen checks the forge conventions Redocly can't express and
// generates what the server and agents need from the spec's extensions:
//
//   - internal/specmeta/specmeta.gen.go: per-operation permission, resource
//     kind, surface, audit event and agent mode, plus the permission
//     catalogue and the built-in roles flattened from permissions.yaml.
//
//   - mcp/tools.json: an MCP tool per operation agents may call
//     (x-agent allow or approve), with an input schema built from the
//     operation's parameters and request body.
//
//     go run ./cmd/specgen            # check and write
//     go run ./cmd/specgen -check     # check, and fail if the outputs are stale
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/format"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"go.yaml.in/yaml/v3"
)

var (
	specPath  = flag.String("spec", "dist/openapi.yaml", "bundled spec")
	permsPath = flag.String("permissions", "spec/permissions.yaml", "permission catalogue")
	goOut     = flag.String("go", "internal/specmeta/specmeta.gen.go", "generated Go table")
	mcpOut    = flag.String("mcp", "mcp/tools.json", "generated MCP tools")
	check     = flag.Bool("check", false, "fail if the generated files are not current")
	base      = flag.String("base", "", "compare policy extensions with this base bundle and fail on loosening")
	basePerms = flag.String("base-permissions", "", "with -base: the base permissions.yaml, to compare roles and scopes")
)

type catalogue struct {
	Permissions map[string]struct {
		Resource    string `yaml:"resource"`
		Description string `yaml:"description"`
	} `yaml:"permissions"`
	Roles map[string]map[string]struct {
		Extends     string   `yaml:"extends"`
		Permissions []string `yaml:"permissions"`
	} `yaml:"roles"`
	Scopes map[string]struct {
		Extends     string   `yaml:"extends"`
		Permissions []string `yaml:"permissions"`
	} `yaml:"scopes"`
}

// taintedPerms are the permissions whose reads give an agent what people
// wrote: a read of one says whether it marks the run untrusted.
var taintedPerms = map[string]bool{
	"repo.contents.read": true, "repo.issues.read": true, "repo.pulls.read": true,
	"repo.actions.read": true, "repo.agenttasks.read": true,
}

type op struct {
	Scopes                               []string // OAuth scopes that grant Permission
	ID, Method, Path, Summary            string
	Permission, Resource, Surface, Agent string
	PullPermission                       string // x-permission-pull: what else counts on a pull request
	AuditEvent, Taint                    string
	Maintenance                          string // x-maintenance: licence, window, lease, or empty
	StepUp                               bool   // x-step-up: a session must have signed in recently
	Passkey                              string // x-passkey: required, two-person, or-step-up, or empty
	PasskeyService                       string // x-passkey-service: allow, or empty
	op                                   *openapi3.Operation
	pathParams                           openapi3.Parameters
}

func main() {
	flag.Parse()
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "specgen:", err)
		os.Exit(1)
	}
}

func run() error {
	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromFile(*specPath)
	if err != nil {
		return err
	}
	if err := doc.Validate(context.Background()); err != nil {
		return fmt.Errorf("spec: %w", err)
	}
	cat, err := loadCatalogue(*permsPath)
	if err != nil {
		return err
	}

	var problems []string
	bad := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	checkComponentNames(doc, bad)
	roles := flattenRoles(cat, bad)
	scopes := flattenScopes(doc, cat, bad)
	ops := collect(doc, cat, bad)
	for i := range ops {
		for name, perms := range scopes {
			if slices.Contains(perms, ops[i].Permission) || ops[i].PullPermission != "" && slices.Contains(perms, ops[i].PullPermission) {
				ops[i].Scopes = append(ops[i].Scopes, name)
			}
		}
		sort.Strings(ops[i].Scopes)
		if len(ops[i].Scopes) == 0 && ops[i].Resource != "anyone" {
			bad("%s: no OAuth scope grants %s", ops[i].ID, ops[i].Permission)
		}
	}
	if len(problems) > 0 {
		return errors.New("convention violations:\n  " + strings.Join(problems, "\n  "))
	}

	if *base != "" {
		return policyDiff(*base, *basePerms, ops, cat, roles, scopes)
	}
	goSrc, err := renderGo(ops, cat, roles, scopes)
	if err != nil {
		return err
	}
	tools, err := renderMCP(ops)
	if err != nil {
		return err
	}
	return writeOrCheck(map[string][]byte{*goOut: goSrc, *mcpOut: tools})
}

// pullCounterpart is the pull request permission that counts as each issue
// permission on a pull request (internal/server's pullCounterpart, and
// 00620's hagane_issue_kind_perms).
var pullCounterpart = map[string]string{
	"repo.issues.read":   "repo.pulls.read",
	"repo.issues.create": "repo.pulls.create",
	"repo.issues.triage": "repo.pulls.triage",
}

var (
	permPattern  = regexp.MustCompile(`^[a-z]+(\.[a-z]+)+$`)
	eventPattern = regexp.MustCompile(`^[a-z]+(\.[a-z]+)+$`)
)

// checkComponentNames enforces distinct suffixes per component kind:
// oapi-codegen makes one Go type per name across schemas, parameters and
// responses, and a collision stops generation.
func checkComponentNames(doc *openapi3.T, bad func(string, ...any)) {
	seen := map[string]string{}
	add := func(kind, name string) {
		if prev, ok := seen[name]; ok {
			bad("component %q is both a %s and a %s", name, prev, kind)
		}
		seen[name] = kind
	}
	for name := range doc.Components.Parameters {
		if !strings.HasSuffix(name, "Param") {
			bad("parameter component %q must end in Param", name)
		}
		add("parameter", name)
	}
	for name := range doc.Components.Responses {
		if !strings.HasSuffix(name, "Response") {
			bad("response component %q must end in Response", name)
		}
		add("response", name)
	}
	for name, ref := range doc.Components.Schemas {
		if strings.HasSuffix(name, "Param") || strings.HasSuffix(name, "Response") {
			bad("schema %q must not end in Param or Response", name)
		}
		add("schema", name)
		// Partial updates need pointers, or false and "" can't be sent.
		if strings.HasPrefix(name, "Update") && ref.Value != nil {
			for prop, p := range ref.Value.Properties {
				if p.Value == nil || p.Value.Extensions["x-go-type-skip-optional-pointer"] != false {
					bad("schema %s.%s: partial-update fields need x-go-type-skip-optional-pointer: false", name, prop)
				}
			}
		}
	}
}

// flattenRoles resolves extends chains into "level/role" -> permissions.
// flattenScopes resolves scope extends chains, and checks the spec's oauth2
// scheme lists exactly the catalogue's scopes (the catalogue is the source).
func flattenScopes(doc *openapi3.T, cat catalogue, bad func(string, ...any)) map[string][]string {
	out := map[string][]string{}
	var resolve func(name string, depth int) []string
	resolve = func(name string, depth int) []string {
		sc, ok := cat.Scopes[name]
		if !ok || depth > len(cat.Scopes) {
			bad("scope %s: unknown or an extends cycle", name)
			return nil
		}
		var perms []string
		if sc.Extends != "" {
			perms = resolve(sc.Extends, depth+1)
		}
		for _, p := range sc.Permissions {
			if _, ok := cat.Permissions[p]; !ok {
				bad("scope %s: unknown permission %q", name, p)
			}
			perms = append(perms, p)
		}
		return perms
	}
	for name := range cat.Scopes {
		// Not nil: an OpenID Connect scope grants no permission, which is
		// an empty list (token_scopes.permissions is NOT NULL), never all.
		perms := append([]string{}, resolve(name, 0)...)
		sort.Strings(perms)
		out[name] = slices.Compact(perms)
	}
	var specScopes []string
	if ss := doc.Components.SecuritySchemes["oauth2"]; ss != nil && ss.Value.Flows != nil &&
		ss.Value.Flows.AuthorizationCode != nil {
		for name := range ss.Value.Flows.AuthorizationCode.Scopes {
			specScopes = append(specScopes, name)
		}
	}
	catScopes := make([]string, 0, len(out))
	for name := range out {
		catScopes = append(catScopes, name)
	}
	sort.Strings(specScopes)
	sort.Strings(catScopes)
	if !slices.Equal(specScopes, catScopes) {
		bad("oauth2 scopes in the spec %v differ from permissions.yaml %v", specScopes, catScopes)
	}
	return out
}

func flattenRoles(cat catalogue, bad func(string, ...any)) map[string][]string {
	out := map[string][]string{}
	for level, roles := range cat.Roles {
		var resolve func(name string, depth int) []string
		resolve = func(name string, depth int) []string {
			r, ok := roles[name]
			if !ok {
				bad("role %s/%s does not exist", level, name)
				return nil
			}
			if depth > len(roles) {
				bad("role %s/%s: extends cycle", level, name)
				return nil
			}
			var perms []string
			if r.Extends != "" {
				perms = append(perms, resolve(r.Extends, depth+1)...)
			}
			for _, p := range r.Permissions {
				if _, ok := cat.Permissions[p]; !ok {
					bad("role %s/%s: unknown permission %q", level, name, p)
				}
				perms = append(perms, p)
			}
			return perms
		}
		for name := range roles {
			perms := resolve(name, 0)
			sort.Strings(perms)
			out[level+"/"+name] = slices.Compact(perms)
		}
	}
	return out
}

func collect(doc *openapi3.T, cat catalogue, bad func(string, ...any)) []op {
	var ops []op
	for _, path := range doc.Paths.InMatchingOrder() {
		item := doc.Paths.Value(path)
		for method, o := range item.Operations() {
			x := op{ID: o.OperationID, Method: method, Path: path, Summary: o.Summary, op: o}
			where := fmt.Sprintf("%s %s (%s)", method, path, o.OperationID)
			str := func(key string) string {
				v, ok := o.Extensions[key]
				if !ok {
					return ""
				}
				s, _ := v.(string)
				return s
			}
			x.Permission, x.Surface, x.Agent = str("x-permission"), str("x-surface"), str("x-agent")
			x.PullPermission = str("x-permission-pull")

			perm, ok := cat.Permissions[x.Permission]
			switch {
			case x.Permission == "":
				bad("%s: no x-permission", where)
			case !permPattern.MatchString(x.Permission):
				bad("%s: x-permission %q is not dotted lowercase", where, x.Permission)
			case !ok:
				bad("%s: x-permission %q is not in the catalogue", where, x.Permission)
			default:
				x.Resource = perm.Resource
			}
			// x-permission-pull (docs/design/s4-actions.md, "Pull requests
			// are issues too"): a single x-permission can't say "either".
			// An issue operation on {number} names the pull request
			// permission that does as well when {number} is a pull request,
			// as GitHub's pull-requests permission does; the middleware
			// looks the row's kind up before it lets it count. Without
			// {number} the operation is on what issues and pull requests
			// share (labels, milestones), and it counts outright.
			if x.PullPermission != "" {
				pp, ok := cat.Permissions[x.PullPermission]
				switch {
				case !ok:
					bad("%s: x-permission-pull %q is not in the catalogue", where, x.PullPermission)
				case pp.Resource != "repo" || !strings.HasPrefix(x.PullPermission, "repo.pulls."):
					bad("%s: x-permission-pull %q is not a repo.pulls permission", where, x.PullPermission)
				case !strings.HasPrefix(x.Permission, "repo.issues."):
					bad("%s: x-permission-pull is for issue operations, not %s", where, x.Permission)
				case pullCounterpart[x.Permission] != x.PullPermission:
					bad("%s: on a pull request %s is %s, not %s", where, x.Permission, pullCounterpart[x.Permission], x.PullPermission)
				}
			}
			if !slices.Contains([]string{"both", "public", "ui"}, x.Surface) {
				bad("%s: x-surface %q", where, x.Surface)
			}
			if !slices.Contains([]string{"allow", "approve", "deny"}, x.Agent) {
				bad("%s: x-agent %q", where, x.Agent)
			}
			// x-agent-taint (security-signals.md §6): an agent's read whose
			// response carries what people wrote marks its run untrusted.
			// Every read an agent can make of a repo's content, issues,
			// pulls, runs or tasks says whether it does.
			x.Taint = str("x-agent-taint")
			if !slices.Contains([]string{"", "untrusted", "none"}, x.Taint) {
				bad("%s: x-agent-taint %q is untrusted or none", where, x.Taint)
			}
			if x.Taint != "" && (method != "GET" || x.Agent == "deny") {
				bad("%s: x-agent-taint is for reads agents may make", where)
			}
			if x.Taint == "" && method == "GET" && x.Agent != "deny" && taintedPerms[x.Permission] {
				bad("%s: an agent's read of %s needs x-agent-taint (untrusted or none)", where, x.Permission)
			}
			if a, ok := o.Extensions["x-audit"].(map[string]any); ok {
				x.AuditEvent, _ = a["event"].(string)
			}
			write := method != "GET" && method != "HEAD"
			if write && !eventPattern.MatchString(x.AuditEvent) {
				bad("%s: write operation without x-audit.event", where)
			}
			// x-maintenance (docs/design/maintenance-and-upgrades.md): a
			// write still allowed while the only thing keeping the cell
			// read-only is an expired licence (licence); or that, and in
			// any read-only state through the maintenance window (window:
			// revoking, which mustn't wait); or in every mode, answered
			// without writing while the database can't be written (lease:
			// a scale set's heartbeat, whose lease mustn't run out because
			// of the window).
			x.Maintenance = str("x-maintenance")
			if !slices.Contains([]string{"", "licence", "window", "lease"}, x.Maintenance) {
				bad("%s: x-maintenance %q is licence, window, lease or nothing", where, x.Maintenance)
			}
			if x.Maintenance != "" && x.AuditEvent == "" {
				bad("%s: x-maintenance is for writes (audited operations)", where)
			}
			// x-step-up (docs/design/step-up-ssf-dbsc.md §1): a risky write,
			// which a session makes only having signed in at its IdP
			// within the enterprise's step-up max age.
			if v, ok := o.Extensions["x-step-up"]; ok {
				b, isBool := v.(bool)
				if !isBool || !b {
					bad("%s: x-step-up is true or absent", where)
				}
				if !write {
					bad("%s: x-step-up is for writes", where)
				}
				x.StepUp = true
			}
			// x-passkey (docs/design/passkey-admin-approval.md §2): a
			// sensitive write, which a session makes only with a passkey
			// check bound to the request; two-person, with the
			// enterprise's two-person rule, also a second admin's.
			x.Passkey = str("x-passkey")
			if !slices.Contains([]string{"", "required", "two-person", "or-step-up"}, x.Passkey) {
				bad("%s: x-passkey %q is required, two-person or or-step-up", where, x.Passkey)
			}
			if x.Passkey != "" && !write {
				bad("%s: x-passkey is for writes", where)
			}
			// x-passkey-service (passkey-admin-approval.md, Service
			// accounts): while the enterprise requires passkeys, an
			// enterprise's own bot's token may still call it.
			x.PasskeyService = str("x-passkey-service")
			if !slices.Contains([]string{"", "allow"}, x.PasskeyService) {
				bad("%s: x-passkey-service %q is allow or absent", where, x.PasskeyService)
			}
			if x.PasskeyService != "" && (x.Passkey == "" || x.Resource != "enterprise") {
				bad("%s: x-passkey-service is for x-passkey enterprise operations", where)
			}

			// The resource kind must be findable in the path.
			params := append(slices.Clone(item.Parameters), o.Parameters...)
			has := func(name string) bool {
				for _, p := range params {
					if p.Value != nil && p.Value.In == "path" && p.Value.Name == name {
						return true
					}
				}
				return false
			}
			switch x.Resource {
			case "repo":
				if !(has("owner") && has("repo")) && !has("repo_id") {
					bad("%s: repo permission but no {owner}/{repo} or {repo_id} in the path", where)
				}
			case "org":
				if !has("org") {
					bad("%s: org permission but no {org} in the path", where)
				}
			case "team":
				if !has("org") || !has("team") {
					bad("%s: team permission but no {org}/{team} in the path", where)
				}
			case "project":
				if !has("owner") || !has("project_number") {
					bad("%s: project permission but no {owner}/{project_number} in the path", where)
				}
			case "enterprise":
				if !has("enterprise") {
					bad("%s: enterprise permission but no {enterprise} in the path", where)
				}
			case "anyone":
				if write {
					bad("%s: anyone may call it, so it must not write", where)
				}
			}
			// A second admin is found by the org's or the enterprise's
			// permission (00540's hagane_passkey_may_approve).
			if x.Passkey == "two-person" && x.Resource != "org" && x.Resource != "enterprise" {
				bad("%s: x-passkey two-person is for org and enterprise operations", where)
			}
			if x.Agent == "approve" {
				hasHeader := slices.ContainsFunc(params, func(p *openapi3.ParameterRef) bool {
					return strings.HasSuffix(p.Ref, "/ApprovalHeaderParam")
				})
				r202 := o.Responses.Status(202)
				if !hasHeader || r202 == nil || !strings.HasSuffix(r202.Ref, "/ApprovalRequiredResponse") {
					bad("%s: x-agent approve needs the ApprovalHeaderParam and a 202 ApprovalRequiredResponse", where)
				}
			}
			x.pathParams = params
			ops = append(ops, x)
		}
	}
	sort.Slice(ops, func(i, j int) bool { return ops[i].ID < ops[j].ID })
	return ops
}

func renderGo(ops []op, cat catalogue, roles, scopes map[string][]string) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(`// Code generated by cmd/specgen from the OpenAPI spec and permissions.yaml. DO NOT EDIT.

// Package specmeta holds what the spec's extensions say about each operation.
package specmeta

// Operation is one API operation's x-permission, x-surface, x-audit and
// x-agent, with the resource kind its permission is checked against.
type Operation struct {
	ID, Method, Path string
	Permission       string
	PullPermission   string // x-permission-pull: counts too when the path's {number} is a pull request
	Resource         string // repo, org, team, enterprise, self or anyone
	Surface          string // both, public or ui
	AuditEvent       string // empty for reads
	Agent            string // allow, approve or deny
	Taint            string // x-agent-taint: untrusted, none or empty
	Maintenance      string // x-maintenance: licence, window, lease, or empty
	StepUp           bool   // x-step-up: a session must have signed in recently
	Passkey          string // x-passkey: required, two-person, or-step-up, or empty
	PasskeyService   string // x-passkey-service: allow (an enterprise's own bot's token may, while passkeys are required), or empty
	Scopes           []string // OAuth scopes that grant Permission (or PullPermission)
}

// Operations by operationId.
var Operations = map[string]Operation{
`)
	for _, o := range ops {
		fmt.Fprintf(&b, "\t%q: {ID: %q, Method: %q, Path: %q, Permission: %q, PullPermission: %q, Resource: %q, Surface: %q, AuditEvent: %q, Agent: %q, Taint: %q, Maintenance: %q, StepUp: %t, Passkey: %q, PasskeyService: %q, Scopes: %#v},\n",
			o.ID, o.ID, o.Method, o.Path, o.Permission, o.PullPermission, o.Resource, o.Surface, o.AuditEvent, o.Agent, o.Taint, o.Maintenance, o.StepUp, o.Passkey, o.PasskeyService, o.Scopes)
	}
	b.WriteString("}\n\n// ByHandler maps the name oapi-codegen passes to strict middleware (the\n// operationId with its first letter upper-cased) to the operation.\nvar ByHandler = map[string]Operation{\n")
	for _, o := range ops {
		fmt.Fprintf(&b, "\t%q: Operations[%q],\n", strings.ToUpper(o.ID[:1])+o.ID[1:], o.ID)
	}
	b.WriteString("}\n\n// Permissions in the catalogue, with the resource kind each applies to.\nvar Permissions = map[string]string{\n")
	names := make([]string, 0, len(cat.Permissions))
	for n := range cat.Permissions {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(&b, "\t%q: %q,\n", n, cat.Permissions[n].Resource)
	}
	b.WriteString("}\n\n// Roles are the built-in presets, as \"level/role\", flattened through extends.\nvar Roles = map[string][]string{\n")
	keys := make([]string, 0, len(roles))
	for k := range roles {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "\t%q: {", k)
		for i, p := range roles[k] {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "%q", p)
		}
		b.WriteString("},\n")
	}
	b.WriteString("}\n\n// Scopes are OAuth scopes, flattened through extends to their permissions.\nvar Scopes = map[string][]string{\n")
	skeys := make([]string, 0, len(scopes))
	for k := range scopes {
		skeys = append(skeys, k)
	}
	sort.Strings(skeys)
	for _, k := range skeys {
		fmt.Fprintf(&b, "\t%q: %#v,\n", k, scopes[k])
	}
	b.WriteString("}\n")
	return format.Source(b.Bytes())
}

type mcpTool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations"`
	// Not MCP: how the MCP server maps the tool back to the API.
	Operation map[string]any `json:"x-operation"`
}

func renderMCP(ops []op) ([]byte, error) {
	var tools []mcpTool
	for _, o := range ops {
		if o.Agent == "deny" {
			continue
		}
		props := map[string]any{}
		var required []string
		where := map[string]any{}
		for _, p := range o.pathParams {
			name := p.Value.Name
			if p.Value.In == "header" {
				// Headers become snake_case arguments: If-Match -> if_match.
				name = strings.ToLower(strings.ReplaceAll(p.Value.Name, "-", "_"))
			}
			where[name] = map[string]string{"in": p.Value.In, "name": p.Value.Name}
			s := inline(p.Value.Schema)
			if p.Value.Description != "" {
				s["description"] = p.Value.Description
			}
			props[name] = s
			if p.Value.Required {
				required = append(required, name)
			}
		}
		if rb := o.op.RequestBody; rb != nil && rb.Value != nil {
			if mt := rb.Value.Content.Get("application/json"); mt != nil {
				props["body"] = inline(mt.Schema)
				if rb.Value.Required {
					required = append(required, "body")
				}
			}
		}
		schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		if len(required) > 0 {
			sort.Strings(required)
			schema["required"] = required
		}
		desc := o.Summary + "."
		if o.op.Description != "" {
			desc += " " + strings.TrimSpace(o.op.Description)
		}
		if o.Agent == "approve" {
			desc += " Needs a human's approval before it runs."
		}
		tools = append(tools, mcpTool{
			Name:        snake(o.ID),
			Title:       o.Summary,
			Description: desc,
			InputSchema: schema,
			Annotations: map[string]any{
				"readOnlyHint":    o.Method == "GET",
				"destructiveHint": o.Method == "DELETE",
				"idempotentHint":  o.Method == "GET" || o.Method == "PUT" || o.Method == "DELETE",
			},
			Operation: map[string]any{"id": o.ID, "method": o.Method, "path": o.Path, "agent": o.Agent, "args": where},
		})
	}
	out, err := json.MarshalIndent(tools, "", "  ")
	return append(out, '\n'), err
}

// inline turns a schema into plain JSON Schema with every $ref expanded,
// since MCP clients take a self-contained inputSchema.
func inline(ref *openapi3.SchemaRef) map[string]any {
	if ref == nil || ref.Value == nil {
		return map[string]any{}
	}
	s := ref.Value
	out := map[string]any{}
	if s.Type != nil && len(*s.Type) > 0 {
		t := (*s.Type)[0]
		if s.Nullable {
			out["type"] = []string{t, "null"}
		} else {
			out["type"] = t
		}
	}
	set := func(k string, v any, ok bool) {
		if ok {
			out[k] = v
		}
	}
	set("description", s.Description, s.Description != "")
	set("format", s.Format, s.Format != "")
	set("pattern", s.Pattern, s.Pattern != "")
	set("enum", s.Enum, len(s.Enum) > 0)
	set("default", s.Default, s.Default != nil)
	set("minimum", s.Min, s.Min != nil)
	set("maximum", s.Max, s.Max != nil)
	set("minLength", s.MinLength, s.MinLength > 0)
	set("maxLength", s.MaxLength, s.MaxLength != nil)
	set("maxItems", s.MaxItems, s.MaxItems != nil)
	set("minProperties", s.MinProps, s.MinProps > 0)
	if len(s.Properties) > 0 {
		props := map[string]any{}
		for k, v := range s.Properties {
			props[k] = inline(v)
		}
		out["properties"] = props
	}
	if len(s.Required) > 0 {
		out["required"] = s.Required
	}
	if s.Items != nil {
		out["items"] = inline(s.Items)
	}
	if len(s.OneOf) > 0 {
		var alts []any
		for _, a := range s.OneOf {
			alts = append(alts, inline(a))
		}
		out["oneOf"] = alts
	}
	if ap := s.AdditionalProperties; ap.Schema != nil {
		out["additionalProperties"] = inline(ap.Schema)
	}
	return out
}

func snake(s string) string {
	var b strings.Builder
	for i, r := range s {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				b.WriteByte('_')
			}
			r += 'a' - 'A'
		}
		b.WriteRune(r)
	}
	return b.String()
}

func writeOrCheck(files map[string][]byte) error {
	var stale []string
	for path, want := range files {
		if *check {
			have, err := os.ReadFile(path) // #nosec G304 -- a generated file in the repo, by a name specgen makes
			if err != nil || !bytes.Equal(have, want) {
				stale = append(stale, path)
			}
			continue
		}
		if err := os.MkdirAll(dir(path), 0o755); err != nil { // #nosec G301 -- the repo's own source directories
			return err
		}
		if err := os.WriteFile(path, want, 0o644); err != nil { // #nosec G306 -- generated source, checked in
			return err
		}
		fmt.Println("wrote", path)
	}
	if len(stale) > 0 {
		sort.Strings(stale)
		return fmt.Errorf("stale generated files (run make generate): %s", strings.Join(stale, ", "))
	}
	return nil
}

func dir(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i]
	}
	return "."
}

// policyDiff reports changes to x-permission, x-agent, x-surface and x-audit
// against a base bundle. oasdiff treats extensions as opaque, so a change
// that loosens access is not an API break to it; here it fails the build
// until a reviewer accepts it (in CI, the security-review label on the pull
// request: .github/workflows/policy.yaml).
func loadCatalogue(path string) (catalogue, error) {
	var cat catalogue
	raw, err := os.ReadFile(path) // #nosec G304 -- the catalogue file named on specgen's command line
	if err != nil {
		return cat, err
	}
	if err := yaml.Unmarshal(raw, &cat); err != nil {
		return cat, fmt.Errorf("%s: %w", path, err)
	}
	return cat, nil
}

// widened lists permissions a role or scope gained against base. Adding a
// permission to an existing role or scope widens every grant or token that
// already holds it, so it needs review like an x-permission change.
func widened(kind string, base, head map[string][]string) (out []string) {
	names := make([]string, 0, len(head))
	for n := range head {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		old, ok := base[n]
		if !ok {
			continue // a new role or scope grants nothing until someone holds it
		}
		for _, p := range head[n] {
			if !slices.Contains(old, p) {
				out = append(out, fmt.Sprintf("%s %s: gains %s", kind, n, p))
			}
		}
	}
	return out
}

func policyDiff(basePath, basePermsPath string, head []op, cat catalogue, roles, scopes map[string][]string) error {
	doc, err := openapi3.NewLoader().LoadFromFile(basePath)
	if err != nil {
		return err
	}
	var discard []string
	baseOps := collect(doc, cat, func(f string, a ...any) { discard = append(discard, fmt.Sprintf(f, a...)) })
	old := map[string]op{}
	for _, o := range baseOps {
		old[o.ID] = o
	}
	rank := map[string]int{"deny": 0, "approve": 1, "allow": 2}
	var loosened, changed []string
	for _, n := range head {
		o, ok := old[n.ID]
		if !ok {
			changed = append(changed, fmt.Sprintf("%s: new operation (permission %s, agent %s)", n.ID, n.Permission, n.Agent))
			continue
		}
		if n.Permission != o.Permission {
			loosened = append(loosened, fmt.Sprintf("%s: x-permission %s -> %s", n.ID, o.Permission, n.Permission))
		}
		// Another permission that also lets the operation through.
		if n.PullPermission != "" && n.PullPermission != o.PullPermission {
			loosened = append(loosened, fmt.Sprintf("%s: x-permission-pull %q -> %q", n.ID, o.PullPermission, n.PullPermission))
		}
		if rank[n.Agent] > rank[o.Agent] {
			loosened = append(loosened, fmt.Sprintf("%s: x-agent %s -> %s", n.ID, o.Agent, n.Agent))
		} else if n.Agent != o.Agent {
			changed = append(changed, fmt.Sprintf("%s: x-agent %s -> %s", n.ID, o.Agent, n.Agent))
		}
		if n.Surface != o.Surface {
			changed = append(changed, fmt.Sprintf("%s: x-surface %s -> %s", n.ID, o.Surface, n.Surface))
		}
		if o.AuditEvent != "" && n.AuditEvent != o.AuditEvent {
			loosened = append(loosened, fmt.Sprintf("%s: x-audit %q -> %q", n.ID, o.AuditEvent, n.AuditEvent))
		}
	}
	if basePermsPath != "" {
		baseCat, err := loadCatalogue(basePermsPath)
		if err != nil {
			return err
		}
		ignore := func(string, ...any) {}
		loosened = append(loosened, widened("role", flattenRoles(baseCat, ignore), roles)...)
		loosened = append(loosened, widened("scope", flattenScopes(doc, baseCat, ignore), scopes)...)
	}
	for _, c := range changed {
		fmt.Println("policy change:", c)
	}
	for _, l := range loosened {
		fmt.Println("policy LOOSENED:", l)
	}
	if len(loosened) > 0 {
		return fmt.Errorf("%d policy change(s) need security review", len(loosened))
	}
	return nil
}
