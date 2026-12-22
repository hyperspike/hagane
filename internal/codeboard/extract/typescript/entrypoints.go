package typescript

import (
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// Entry points that run without an HTTP request (extract.ScheduleKind,
// extract.ConsumerKind) and command-line commands (extract.CommandKind).
// Each is a node its file contains, keyed under the file as routes are,
// that references the handler it runs:
//
//	src/jobs.ts::schedule:0 3 * * * cleanup
//	src/worker.ts::consumer:emails sendEmail
//	src/cli.ts::command:cli db migrate
//
// Frameworks are recognised by what the file imports or requires: a call
// counts only when it is made on, or through, a name bound to the
// package (a `.process(` or `.consume(` elsewhere is not taken). Test
// files are skipped.
//
// Schedules (Name the handler, QualifiedName the spec as written):
//
//   - node-cron: cron.schedule(spec, fn).
//   - cron: new CronJob(spec, fn), new CronJob({cronTime, onTick}),
//     CronJob.from({cronTime, onTick}), cron.job(spec, fn).
//   - node-schedule: schedule.scheduleJob([name,] spec, fn).
//   - @nestjs/schedule: @Cron(spec), @Interval([name,] ms) and
//     @Timeout([name,] ms) on a method; the spec of the last two is
//     "interval=<ms>" and "timeout=<ms>".
//
// Consumers (QualifiedName the source as written, or the framework when
// none is known):
//
//   - bull and bee-queue: q.process([name,] [concurrency,] fn) on a queue
//     the file makes (new Queue('emails'), held in a variable or field) or
//     on a receiver named like a queue (this.emailQueue), in a file that
//     imports the package. The source is the queue's name, with ":name"
//     for a named job.
//   - bullmq: new Worker(queue, fn); a processor file path that resolves
//     references the file.
//   - kafkajs: consumer.run({ eachMessage, eachBatch }), one node per
//     handler. The source is the topics the same receiver subscribes to
//     in the file, else its groupId, else "kafkajs".
//   - amqplib: channel.consume(queue, fn).
//   - nats: nc.subscribe(subject, { callback: fn }).
//   - sqs-consumer: Consumer.create({ queueUrl, handleMessage,
//     handleMessageBatch }) and new Consumer({...}).
//   - @nestjs/microservices: @MessagePattern(p) and @EventPattern(p) on a
//     method; an object pattern is its text.
//   - @nestjs/bull: @Process([name]) methods of a @Processor(queue)
//     class; @nestjs/bullmq: the process method of a @Processor(queue)
//     class.
//
// Commands (QualifiedName the command path, root first, as far as it is
// known in the file; Signature the spec, Summary the description):
//
//   - commander: program.command('serve <port>').action(fn), on the
//     imported program (or v6's default export), new Command([name]) or
//     createCommand([name]), followed through fluent chains and local
//     variables: program.command('db').command('migrate') and
//     const db = program.command('db'); db.command('migrate') are
//     "db migrate". parent.addCommand(child) nests a command made with a
//     name. The root's name, from .name('cli') or new Command('cli'),
//     starts the path; without one the path starts at the subcommand.
//     .command(spec, description) (a stand-alone executable) is a command
//     without a handler.
//   - yargs: .command(cmd, desc, builder, handler) and the module forms
//     .command({ command, describe, builder, handler }), also through a
//     local variable holding the object, on yargs(...) or the yargs
//     singleton. Commands a builder function adds on its argument are
//     nested under the command; .scriptName('cli') names the root.
//
// A parent command contains its subcommands. The key is
// "<file>::command:<path>"; a duplicate key in a file takes "#2", "#3".
//
// Commands made in another module are joined to their parent after
// parsing (linkEntries), so their paths are full ("tool db migrate"):
//
//   - commander: parent.addCommand(x), where x is a command, or a call of
//     a function returning one, that another module exports
//     (export const db = new Command('db'), export function makeDb() {
//     ...; return db }, module.exports = ..., exports.x = ...), through
//     imports, require() and re-exports. Such a module imports commander,
//     so its commands are nodes on their own when nothing adds them.
//   - yargs: .command(m) with a command module m imported or required
//     from another file, and .commandDir(dir[, { recurse: true }]), which
//     loads every .js, .cjs, .mjs, .ts, .cts and .mts module in dir
//     (relative to the file; subdirectories only with recurse). A command
//     module exports command (its first word names the subcommand) and a
//     handler or builder: module.exports = { command, describe, builder,
//     handler }, export default { ... }, export const x = { ... }, or
//     separate export const command / exports.command and handler
//     exports. Commands its builder adds on its argument, and directories
//     it loads, nest under it. A module in a file that does not import
//     yargs is a command only when a yargs program loads it.
//
// Topics, queues, subjects, patterns and schedule specs written as
// constants (TOPIC, Topics.Orders, topics.ORDERS, an enum member,
// `${PREFIX}.orders`) are resolved across files (consts.go); the key and
// QualifiedName take the value, and a spec that does not resolve keeps
// its text as written.
//
// AWS Lambda handlers (consumers, framework and QualifiedName
// "aws-lambda", in a file that imports aws-lambda or @middy/core): an
// exported function (export const, export function, exports.x =,
// module.exports.x =) typed with an aws-lambda handler type
// (Handler<E>, SQSHandler, APIGatewayProxyHandler, ...), an export named
// handler whose first parameter has an aws-lambda type (SQSEvent), and an
// export wrapping a function in middy (middy(fn), middy().handler(fn)).
// Attrs["event"] is the event type when known: the parameter's type, the
// handler type's argument, or its name with Handler as Event
// (SQSHandler, SQSEvent). serverless.yml and SAM templates are not read.
//
// Handlers: a named function or method (an identifier, a member chain,
// this.m as the enclosing class's method, x.bind(this) as x) is
// referenced by name; a decorated method directly. An inline function
// has no node of its own, so the entry takes the inline function's own
// calls and references, and walks from the entry reach what it runs. The
// declaration enclosing it names it in the key ("<enclosing>/inline", or
// "inline" at module level) but is not referenced, since it usually
// registers every handler.

// fwBinding is a local name bound to a package: name is the path inside
// it ("CronJob"), empty for the module itself (a default, namespace or
// require binding).
type fwBinding struct{ pkg, name string }

// entryPkgs are the packages entry points are recognised in.
var entryPkgs = map[string]bool{"node-cron": true, "cron": true, "node-schedule": true, "@nestjs/schedule": true,
	"bull": true, "bee-queue": true, "bullmq": true, "kafkajs": true, "amqplib": true, "nats": true,
	"@nats-io/transport-node": true, "@nats-io/nats-core": true, "sqs-consumer": true, "@nestjs/microservices": true,
	"@nestjs/bull": true, "@nestjs/bullmq": true, "commander": true, "@commander-js/extra-typings": true, "yargs": true,
	"aws-lambda": true, "@middy/core": true}

// handlerRef is what an entry point runs.
type handlerRef struct {
	label string
	// key is a node of this file to reference by qualified name
	// (Qualified), when known.
	qual string
	// node is a handler expression whose uses the entry takes.
	node ts.Node
	// inline is an inline function, whose body's uses the entry takes.
	inline ts.Node
	// file is a corpus file the handler names (a bullmq processor file).
	file string
	// self is a method on this whose class is not known.
	self string
}

type entry struct {
	kind, fw string
	spec     specExpr
	reg      ts.Node // the registration, for lines and span
	sig      string
	h        handlerRef
	attrs    map[string]any
}

// cmdObj is a command a commander or yargs program declares.
type cmdObj struct {
	fe         *fileEntries
	fw         string
	name, spec string
	desc       string
	parent     *cmdObj
	reg        ts.Node // the .command call, or the expression making a root
	start, end int
	h          *handlerRef
	pos        int
	def        *resolve.Def
	// module marks a yargs command module, a command only when loaded
	// or in a file that imports yargs.
	module bool
}

// specExpr is a spec as parts, each its text as written and, unless it
// is a literal, the constant it holds, resolved after parsing.
type specExpr []specPart

type specPart struct {
	text string
	v    *cval
}

func litSpec(s string) specExpr { return specExpr{{text: s}} }

// specOf is an argument's spec.
func specOf(n ts.Node) specExpr {
	t := specText(n)
	u := unwrapExpr(n)
	if u.IsNull() || u.Kind() == "string" {
		return litSpec(t)
	}
	return specExpr{{text: t, v: constOf(u, 0)}}
}

// text is the spec as written.
func (s specExpr) text() string {
	var b strings.Builder
	for _, p := range s {
		b.WriteString(p.text)
	}
	return b.String()
}

func (s specExpr) plus(o specExpr) specExpr { return append(append(specExpr{}, s...), o...) }

// joinSpecs joins specs with sep.
func joinSpecs(specs []specExpr, sep string) specExpr {
	var out specExpr
	for i, s := range specs {
		if i > 0 {
			out = append(out, specPart{text: sep})
		}
		out = append(out, s...)
	}
	return out
}

type cmdVar struct {
	name       string
	start, end int
	o          *cmdObj
}

type entries struct {
	f     *file
	fe    *fileEntries
	b     map[string]fwBinding
	pkgs  map[string]bool
	list  []entry
	keys  map[string]bool // node keys of the file
	queue map[string]specExpr
	// topics and groups by kafkajs consumer receiver text.
	topics map[string][]specExpr
	groups map[string]specExpr
	// Commands.
	memo   map[[2]int]*cmdObj
	vars   []cmdVar
	cmds   []*cmdObj
	single map[string]*cmdObj
	// modObjs are the yargs command modules declared as object literals,
	// by start byte; moduleCmds is set when the file declares one.
	modObjs    map[int]*cmdObj
	moduleCmds bool
}

// entryPoints records the file's schedules, consumers and commands, and
// what linkEntries needs of it.
func (f *file) entryPoints(root ts.Node) {
	if f.mod.Test {
		return
	}
	fe := &fileEntries{rel: f.rel, mod: f.mod, table: &constTable{consts: moduleConsts(root), imports: f.localImports},
		cmdExports: map[string]*cmdObj{}, modules: map[string]*cmdObj{}}
	for _, im := range f.mod.Imports {
		if im.Star && im.File != "" {
			fe.table.stars = append(fe.table.stars, im.File)
		}
	}
	f.entries = fe
	ep := &entries{f: f, fe: fe, b: map[string]fwBinding{}, pkgs: map[string]bool{}}
	ep.bindings(root)
	fe.yargs = ep.pkgs["yargs"]
	ep.keys = map[string]bool{}
	for _, d := range f.mod.Defs {
		ep.keys[d.Key] = true
	}
	ep.memo, ep.single, ep.modObjs = map[[2]int]*cmdObj{}, map[string]*cmdObj{}, map[int]*cmdObj{}
	ep.yargsModules(root)
	if len(ep.pkgs) == 0 && !ep.moduleCmds {
		return
	}
	ep.queue, ep.topics, ep.groups = map[string]specExpr{}, map[string][]specExpr{}, map[string]specExpr{}
	root.Walk(ep.prepass)
	root.Walk(ep.visit)
	ep.lambdas(root)
	ep.exportedCmds(root)
	ep.emit()
}

// bindings records the names the file binds to entryPkgs.
func (ep *entries) bindings(root ts.Node) {
	bind := func(local, spec, name string) {
		pkg, _, ok := splitSpec(spec)
		if !ok || !entryPkgs[pkg] || local == "" {
			return
		}
		if name == "default" {
			name = ""
		}
		ep.b[local] = fwBinding{pkg, name}
		ep.pkgs[pkg] = true
	}
	root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "import_statement":
			spec := unquote(n.ChildByField("source"))
			if req := n.ChildOfKind("import_require_clause"); !req.IsNull() {
				bind(req.ChildOfKind("identifier").Text(), unquote(req.ChildByField("source")), "")
				return false
			}
			for _, c := range n.ChildOfKind("import_clause").NamedChildren() {
				switch c.Kind() {
				case "identifier":
					bind(c.Text(), spec, "")
				case "namespace_import":
					bind(c.ChildOfKind("identifier").Text(), spec, "")
				case "named_imports":
					for _, s := range c.NamedChildren() {
						if s.Kind() != "import_specifier" {
							continue
						}
						name := unquoteName(s.ChildByField("name").Text())
						alias := s.ChildByField("alias").Text()
						if alias == "" {
							alias = name
						}
						bind(alias, spec, name)
					}
				}
			}
			return false
		case "variable_declarator":
			name, value := n.ChildByField("name"), n.ChildByField("value")
			member := ""
			if value.Kind() == "member_expression" {
				// const CronJob = require('cron').CronJob
				member, value = memberName(value.ChildByField("property")), value.ChildByField("object")
			}
			spec, ok := requireCall(value)
			if !ok {
				return true
			}
			switch name.Kind() {
			case "identifier":
				bind(name.Text(), spec, member)
			case "object_pattern":
				if member != "" {
					return true
				}
				for _, p := range name.NamedChildren() {
					switch p.Kind() {
					case "shorthand_property_identifier_pattern":
						bind(p.Text(), spec, p.Text())
					case "pair_pattern":
						if v := p.ChildByField("value"); v.Kind() == "identifier" {
							bind(v.Text(), spec, memberName(p.ChildByField("key")))
						}
					}
				}
			}
		}
		return true
	})
}

// entity is the package a name, member chain or require() call stands
// for, and the path inside it: cron.CronJob.from is ("cron",
// "CronJob.from").
func (ep *entries) entity(n ts.Node) (pkg, path string, ok bool) {
	n = unwrapExpr(n)
	if spec, isReq := requireCall(n); isReq {
		p, _, ok := splitSpec(spec)
		return p, "", ok && entryPkgs[p]
	}
	switch n.Kind() {
	case "identifier":
		b, ok := ep.b[n.Text()]
		return b.pkg, b.name, ok
	case "member_expression":
		pkg, path, ok := ep.entity(n.ChildByField("object"))
		if !ok {
			return "", "", false
		}
		prop := memberName(n.ChildByField("property"))
		if path == "" {
			return pkg, prop, true
		}
		return pkg, path + "." + prop, true
	}
	return "", "", false
}

// unwrapExpr strips parentheses, non-null and type assertions.
func unwrapExpr(n ts.Node) ts.Node {
	for {
		switch n.Kind() {
		case "parenthesized_expression", "non_null_expression", "as_expression", "satisfies_expression":
			k := n.NamedChildren()
			if len(k) == 0 {
				return n
			}
			n = k[0]
		default:
			return n
		}
	}
}

// specText is an argument as written: a string's value, else its text.
func specText(n ts.Node) string {
	n = unwrapExpr(n)
	var s string
	switch n.Kind() {
	case "string":
		s = unquote(n)
	case "template_string":
		s = strings.Trim(n.Text(), "`")
	default:
		s = resolve.Flatten(n.Text())
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// handler is what a handler expression runs, if it is one.
func (ep *entries) handler(n ts.Node) (handlerRef, bool) {
	n = unwrapExpr(n)
	if n.Kind() == "call_expression" {
		// fn.bind(this)
		if fn := n.ChildByField("function"); fn.Kind() == "member_expression" && memberName(fn.ChildByField("property")) == "bind" {
			n = unwrapExpr(fn.ChildByField("object"))
		}
	}
	switch n.Kind() {
	case "arrow_function", "function_expression", "function", "generator_function":
		// The enclosing declaration names the handler but is not
		// referenced: it is usually what registers every handler (a
		// main or start), and walks from it would reach all of them.
		h := handlerRef{label: "inline", inline: n}
		if k := ep.f.innermost(n.StartLine()); k != ep.f.rel {
			h.label = strings.TrimPrefix(k, ep.f.rel+"::") + "/inline"
		}
		return h, true
	case "identifier":
		if n.Text() == "undefined" {
			return handlerRef{}, false
		}
		return handlerRef{label: n.Text(), node: n}, true
	case "member_expression":
		p := chain(n)
		if p == nil {
			return handlerRef{}, false
		}
		if p[0] == resolve.Self {
			if len(p) != 2 {
				return handlerRef{}, false
			}
			if cls := ep.classAt(n.StartLine()); cls != nil && ep.keys[cls.Key+"."+p[1]] {
				q := cls.Qualified + "." + p[1]
				return handlerRef{label: q, qual: q}, true
			}
			return handlerRef{label: p[1], self: p[1]}, true
		}
		return handlerRef{label: strings.Join(p, "."), node: n}, true
	case "call_expression":
		// makeHandler(deps): what it returns.
		if p := chain(n.ChildByField("function")); p != nil {
			return handlerRef{label: strings.Join(p, ".") + "()", node: n}, true
		}
	case "string":
		if t := ep.f.r.resolve(ep.f.rel, unquote(n)); t != "" {
			return handlerRef{label: t, file: t}, true
		}
	}
	return handlerRef{}, false
}

// classAt is the narrowest class around line.
func (ep *entries) classAt(line int) *resolve.Def {
	var best *resolve.Def
	for _, d := range ep.f.mod.Defs {
		if d.Kind == "class" && d.StartLine <= line && line <= d.EndLine &&
			(best == nil || d.EndLine-d.StartLine < best.EndLine-best.StartLine) {
			best = d
		}
	}
	return best
}

func (ep *entries) add(kind, fw string, spec specExpr, reg ts.Node, hn ts.Node) {
	h, ok := ep.handler(hn)
	if !ok {
		return
	}
	if spec.text() == "" {
		spec = litSpec(fw)
	}
	ep.list = append(ep.list, entry{kind: kind, spec: spec, fw: fw, reg: reg, h: h})
}

// prepass records bull queues and kafkajs subscriptions by receiver.
func (ep *entries) prepass(n ts.Node) bool {
	switch n.Kind() {
	case "new_expression", "call_expression":
		fn := n.ChildByField("constructor")
		if n.Kind() == "call_expression" {
			fn = n.ChildByField("function")
		}
		args := n.ChildByField("arguments").NamedChildren()
		if pkg, path, ok := ep.entity(fn); ok && (pkg == "bull" || pkg == "bee-queue") && path == "" && len(args) > 0 {
			if holder := holderOf(n); holder != "" {
				ep.queue[holder] = specOf(args[0])
			}
		}
		if n.Kind() != "call_expression" || fn.Kind() != "member_expression" || !ep.pkgs["kafkajs"] || len(args) == 0 ||
			args[0].Kind() != "object" {
			return true
		}
		recv := receiverText(fn.ChildByField("object"))
		switch memberName(fn.ChildByField("property")) {
		case "subscribe":
			if t := propValue(args[0], "topic"); !t.IsNull() {
				ep.topics[recv] = append(ep.topics[recv], specOf(t))
			}
			if t := propValue(args[0], "topics"); t.Kind() == "array" {
				for _, e := range t.NamedChildren() {
					ep.topics[recv] = append(ep.topics[recv], specOf(e))
				}
			}
		case "consumer":
			if g := propValue(args[0], "groupId"); !g.IsNull() {
				if holder := holderOf(n); holder != "" {
					ep.groups[holder] = specOf(g)
				}
			}
		}
	}
	return true
}

// holderOf is the variable or member an expression's value is stored in:
// x for const x = e, this.x for this.x = e or a class field x = e.
func holderOf(n ts.Node) string {
	p := n.Parent()
	if p.Kind() == "await_expression" {
		p = p.Parent()
	}
	switch p.Kind() {
	case "variable_declarator":
		if name := p.ChildByField("name"); name.Kind() == "identifier" {
			return name.Text()
		}
	case "assignment_expression":
		return receiverText(p.ChildByField("left"))
	case "public_field_definition":
		return "this." + memberName(p.ChildByField("name"))
	}
	return ""
}

// receiverText is a receiver's text without whitespace or non-null marks.
func receiverText(n ts.Node) string {
	return strings.ReplaceAll(compact(unwrapExpr(n).Text()), "!", "")
}

func (ep *entries) visit(n ts.Node) bool {
	switch n.Kind() {
	case "call_expression":
		ep.call(n)
		ep.cmd(n)
	case "new_expression":
		ep.newExpr(n)
		ep.cmd(n)
	case "variable_declarator":
		if v := n.ChildByField("value"); !v.IsNull() && n.ChildByField("name").Kind() == "identifier" {
			if o := ep.cmd(v); o != nil {
				end := ep.f.tree.Root().EndByte()
				for p := n.Parent(); !p.IsNull(); p = p.Parent() {
					if p.Kind() == "statement_block" {
						end = p.EndByte()
						break
					}
				}
				ep.vars = append(ep.vars, cmdVar{name: n.ChildByField("name").Text(), start: n.StartByte(), end: end, o: o})
			}
		}
	case "assignment_expression":
		if l := n.ChildByField("left"); l.Kind() == "identifier" || l.Kind() == "member_expression" {
			if o := ep.cmd(n.ChildByField("right")); o != nil {
				ep.vars = append(ep.vars, cmdVar{name: receiverText(l), start: n.StartByte(), end: ep.f.tree.Root().EndByte(), o: o})
			}
		}
	case "class_declaration", "class", "abstract_class_declaration":
		ep.nestClass(n)
	}
	return true
}

func (ep *entries) newExpr(n ts.Node) {
	pkg, path, ok := ep.entity(n.ChildByField("constructor"))
	if !ok {
		return
	}
	args := n.ChildByField("arguments").NamedChildren()
	switch pkg + ":" + path {
	case "cron:CronJob":
		ep.cronJob(n, args)
	case "bullmq:Worker":
		if len(args) >= 2 {
			ep.add(extract.ConsumerKind, "bullmq", specOf(args[0]), n, args[1])
		}
	case "sqs-consumer:Consumer":
		ep.sqs(n, args)
	}
}

func (ep *entries) cronJob(n ts.Node, args []ts.Node) {
	switch {
	case len(args) == 1 && args[0].Kind() == "object":
		ep.add(extract.ScheduleKind, "cron", specOf(propValue(args[0], "cronTime")), n, propValue(args[0], "onTick"))
	case len(args) >= 2:
		ep.add(extract.ScheduleKind, "cron", specOf(args[0]), n, args[1])
	}
}

func (ep *entries) sqs(n ts.Node, args []ts.Node) {
	if len(args) == 0 || args[0].Kind() != "object" {
		return
	}
	var src specExpr
	if q := propValue(args[0], "queueUrl"); !q.IsNull() {
		src = specOf(q)
	}
	for _, k := range []string{"handleMessage", "handleMessageBatch"} {
		if v := propValue(args[0], k); !v.IsNull() {
			ep.add(extract.ConsumerKind, "sqs-consumer", src, n, v)
		}
	}
}

func (ep *entries) call(n ts.Node) {
	fn := n.ChildByField("function")
	args := n.ChildByField("arguments").NamedChildren()
	if pkg, path, ok := ep.entity(fn); ok {
		switch pkg + ":" + path {
		case "node-cron:schedule":
			if len(args) >= 2 {
				ep.add(extract.ScheduleKind, "node-cron", specOf(args[0]), n, args[1])
			}
		case "cron:CronJob.from":
			if len(args) == 1 && args[0].Kind() == "object" {
				ep.cronJob(n, args)
			}
		case "cron:job":
			ep.cronJob(n, args)
		case "node-schedule:scheduleJob":
			if len(args) >= 2 {
				ep.add(extract.ScheduleKind, "node-schedule", specOf(args[len(args)-2]), n, args[len(args)-1])
			}
		case "sqs-consumer:Consumer.create":
			ep.sqs(n, args)
		}
		return
	}
	if fn.Kind() != "member_expression" || len(args) == 0 {
		return
	}
	recv := unwrapExpr(fn.ChildByField("object"))
	switch memberName(fn.ChildByField("property")) {
	case "process":
		ep.bullProcess(n, recv, args)
	case "run":
		if !ep.pkgs["kafkajs"] || args[0].Kind() != "object" {
			return
		}
		r := receiverText(recv)
		src := joinSpecs(ep.topics[r], ",")
		if src.text() == "" {
			src = ep.groups[r]
		}
		for _, k := range []string{"eachMessage", "eachBatch"} {
			if v := propValue(args[0], k); !v.IsNull() {
				ep.add(extract.ConsumerKind, "kafkajs", src, n, v)
			}
		}
	case "consume":
		if ep.pkgs["amqplib"] && len(args) >= 2 && args[1].Kind() != "string" {
			ep.add(extract.ConsumerKind, "amqplib", specOf(args[0]), n, args[1])
		}
	case "subscribe":
		fw := ""
		for _, p := range []string{"nats", "@nats-io/transport-node", "@nats-io/nats-core"} {
			if ep.pkgs[p] {
				fw = "nats"
			}
		}
		if fw == "" || len(args) < 2 || args[1].Kind() != "object" {
			return
		}
		if cb := propValue(args[1], "callback"); !cb.IsNull() {
			ep.add(extract.ConsumerKind, fw, specOf(args[0]), n, cb)
		}
	}
}

// bullProcess records q.process([name,] [concurrency,] fn) on a bull or
// bee-queue queue.
func (ep *entries) bullProcess(n, recv ts.Node, args []ts.Node) {
	fw := ""
	for _, p := range []string{"bull", "bee-queue"} {
		if ep.pkgs[p] {
			fw = p
			break
		}
	}
	if fw == "" {
		return
	}
	var queue specExpr
	known := false
	if recv.Kind() == "new_expression" {
		if pkg, path, ok := ep.entity(recv.ChildByField("constructor")); ok && path == "" && (pkg == "bull" || pkg == "bee-queue") {
			if a := recv.ChildByField("arguments").NamedChildren(); len(a) > 0 {
				queue, known, fw = specOf(a[0]), true, pkg
			}
		}
	}
	if !known {
		r := receiverText(recv)
		if q, ok := ep.queue[r]; ok {
			queue = q
		} else {
			p := chain(recv)
			if p == nil || !strings.Contains(strings.ToLower(p[len(p)-1]), "queue") {
				return
			}
		}
	}
	last := args[len(args)-1]
	if last.Kind() == "number" {
		return
	}
	if args[0].Kind() == "string" && len(args) > 1 {
		if queue.text() == "" {
			queue = litSpec(fw)
		}
		queue = queue.plus(litSpec(":" + unquote(args[0])))
	}
	ep.add(extract.ConsumerKind, fw, queue, n, last)
}

// decorator is a decorator's package, name and arguments.
func (ep *entries) decorator(d ts.Node) (pkg, name string, args []ts.Node, ok bool) {
	k := d.NamedChildren()
	if len(k) == 0 {
		return "", "", nil, false
	}
	x := k[0]
	if x.Kind() == "call_expression" {
		args = x.ChildByField("arguments").NamedChildren()
		x = x.ChildByField("function")
	}
	pkg, name, ok = ep.entity(x)
	return pkg, name, args, ok
}

// nestClass records the entry points a NestJS class declares through
// decorators.
func (ep *entries) nestClass(n ts.Node) {
	var decos []ts.Node
	for _, c := range n.Children() {
		if c.Kind() == "decorator" {
			decos = append(decos, c)
		}
	}
	if p := n.Parent(); p.Kind() == "export_statement" {
		for _, c := range p.Children() {
			if c.Kind() == "decorator" {
				decos = append(decos, c)
			}
		}
	}
	var queue specExpr
	processor := ""
	for _, d := range decos {
		if pkg, name, args, ok := ep.decorator(d); ok && name == "Processor" && (pkg == "@nestjs/bull" || pkg == "@nestjs/bullmq") {
			processor = pkg
			if len(args) > 0 {
				queue = specOf(args[0])
				if args[0].Kind() == "object" {
					queue = specOf(propValue(args[0], "name"))
				}
			}
			if queue.text() == "" {
				queue = litSpec(pkg)
			}
		}
	}
	cls := ""
	for _, d := range ep.f.mod.Defs {
		if d.Kind == "class" && d.StartLine == n.StartLine() && d.EndLine == n.EndLine() {
			cls = d.Qualified
			break
		}
	}
	if cls == "" {
		return
	}
	var pending []ts.Node
	for _, m := range n.ChildByField("body").Children() {
		switch m.Kind() {
		case "decorator":
			pending = append(pending, m)
			continue
		case "method_definition":
		default:
			if m.Named() {
				pending = nil
			}
			continue
		}
		name := memberName(m.ChildByField("name"))
		q := cls + "." + name
		if !ep.keys[ep.f.rel+"::"+q] {
			pending = nil
			continue
		}
		h := handlerRef{label: q, qual: q}
		for _, c := range m.Children() {
			if c.Kind() == "decorator" {
				pending = append(pending, c)
			}
		}
		taken := false
		for _, d := range pending {
			pkg, dn, args, ok := ep.decorator(d)
			if !ok {
				continue
			}
			kind := ""
			var spec specExpr
			switch pkg + ":" + dn {
			case "@nestjs/schedule:Cron":
				if len(args) > 0 {
					kind, spec = extract.ScheduleKind, specOf(args[0])
				}
			case "@nestjs/schedule:Interval", "@nestjs/schedule:Timeout":
				if len(args) > 0 {
					kind, spec = extract.ScheduleKind, litSpec(strings.ToLower(dn)+"=").plus(specOf(args[len(args)-1]))
				}
			case "@nestjs/microservices:MessagePattern", "@nestjs/microservices:EventPattern":
				kind = extract.ConsumerKind
				if len(args) > 0 {
					spec = specOf(args[0])
				}
			case "@nestjs/bull:Process":
				if processor != "@nestjs/bull" {
					continue
				}
				kind, spec = extract.ConsumerKind, queue
				if len(args) > 0 {
					job := specOf(args[0])
					if args[0].Kind() == "object" {
						job = specOf(propValue(args[0], "name"))
					}
					if job.text() != "" {
						spec = spec.plus(litSpec(":")).plus(job)
					}
				}
			}
			if kind == "" {
				continue
			}
			if spec.text() == "" {
				spec = litSpec(pkg)
			}
			taken = true
			ep.list = append(ep.list, entry{kind: kind, spec: spec, fw: pkg, reg: d, h: h,
				sig: resolve.Flatten(clipLine(d.Text())) + " " + name})
		}
		if !taken && processor == "@nestjs/bullmq" && name == "process" {
			ep.list = append(ep.list, entry{kind: extract.ConsumerKind, spec: queue, fw: processor, reg: m, h: h,
				sig: resolve.Flatten(clipLine(m.Text()))})
		}
		pending = nil
	}
}

// Commands.

func commanderPkg(pkg string) bool { return pkg == "commander" || pkg == "@commander-js/extra-typings" }

// cmd is the command object an expression evaluates to, if any. Fluent
// calls on a command return it; .command(spec) returns the subcommand.
func (ep *entries) cmd(n ts.Node) *cmdObj {
	if !ep.pkgs["commander"] && !ep.pkgs["@commander-js/extra-typings"] && !ep.pkgs["yargs"] && !ep.moduleCmds {
		return nil
	}
	n = unwrapExpr(n)
	k := [2]int{n.StartByte(), n.EndByte()}
	if o, ok := ep.memo[k]; ok {
		return o
	}
	ep.memo[k] = nil
	o := ep.cmd0(n)
	ep.memo[k] = o
	return o
}

func (ep *entries) newCmd(fw, name string, reg ts.Node) *cmdObj {
	o := &cmdObj{fe: ep.fe, fw: fw, name: name, reg: reg, start: reg.StartLine(), end: reg.EndLine(), pos: len(ep.cmds)}
	ep.cmds = append(ep.cmds, o)
	return o
}

// singleton is the file's commander program or yargs instance, used
// through the package's own export.
func (ep *entries) singleton(fw string, n ts.Node) *cmdObj {
	if o := ep.single[fw]; o != nil {
		return o
	}
	o := ep.newCmd(fw, "", n)
	ep.single[fw] = o
	return o
}

func (ep *entries) lookupVar(name string, at int) *cmdObj {
	var best *cmdVar
	for i := range ep.vars {
		v := &ep.vars[i]
		if v.name == name && v.start <= at && at < v.end && (best == nil || v.end-v.start <= best.end-best.start) {
			best = v
		}
	}
	if best == nil {
		return nil
	}
	return best.o
}

func (ep *entries) cmd0(n ts.Node) *cmdObj {
	switch n.Kind() {
	case "identifier", "member_expression", "this":
		if o := ep.lookupVar(receiverText(n), n.StartByte()); o != nil {
			return o
		}
		pkg, path, ok := ep.entity(n)
		switch {
		case !ok:
		case commanderPkg(pkg) && (path == "" || path == "program"):
			return ep.singleton("commander", n)
		case pkg == "yargs" && path == "":
			return ep.singleton("yargs", n)
		}
	case "new_expression":
		pkg, path, ok := ep.entity(n.ChildByField("constructor"))
		if ok && commanderPkg(pkg) && path == "Command" {
			return ep.newCmd("commander", firstStringArg(n), n)
		}
	case "call_expression":
		fn := unwrapExpr(n.ChildByField("function"))
		if pkg, path, ok := ep.entity(fn); ok {
			switch {
			case commanderPkg(pkg) && path == "createCommand":
				return ep.newCmd("commander", firstStringArg(n), n)
			case pkg == "yargs" && path == "":
				return ep.newCmd("yargs", "", n) // yargs(hideBin(process.argv))
			}
		}
		if fn.Kind() != "member_expression" {
			return nil
		}
		obj := unwrapExpr(fn.ChildByField("object"))
		recv := ep.cmd(obj)
		if recv == nil {
			return nil
		}
		if obj.Kind() == "call_expression" && recv.reg.StartByte() == n.StartByte() {
			recv.end = max(recv.end, n.EndLine()) // the chain registering it
		}
		prop := fn.ChildByField("property")
		args := n.ChildByField("arguments").NamedChildren()
		if recv.fw == "yargs" {
			return ep.yargsCall(recv, n, prop, args)
		}
		return ep.commanderCall(recv, n, prop, args)
	}
	return nil
}

func firstStringArg(n ts.Node) string {
	if a := n.ChildByField("arguments").NamedChildren(); len(a) > 0 && a[0].Kind() == "string" {
		return unquote(a[0])
	}
	return ""
}

// commandWord is a command spec's name: its first word.
func commandWord(spec string) string {
	f := strings.Fields(spec)
	if len(f) == 0 || !extract.CommandName(f[0]) {
		return ""
	}
	return f[0]
}

func (ep *entries) commanderCall(recv *cmdObj, n, prop ts.Node, args []ts.Node) *cmdObj {
	str := func(i int) string {
		if i < len(args) && args[i].Kind() == "string" {
			return unquote(args[i])
		}
		return ""
	}
	switch prop.Text() {
	case "command":
		spec := str(0)
		name := commandWord(spec)
		if name == "" {
			return nil
		}
		c := ep.newCmd("commander", name, n)
		c.spec, c.parent, c.start = spec, recv, prop.StartLine()
		if d := str(1); d != "" {
			c.desc = d // a stand-alone executable: .command returns the parent
			return recv
		}
		return c
	case "addCommand":
		if len(args) > 0 {
			if c := ep.cmd(args[0]); c != nil {
				if c != recv && c.parent == nil && c.name != "" {
					c.parent = recv
				}
			} else if file, p, ok := ep.xref(args[0], true); ok {
				// Made in another module, or by a function of this one.
				ep.fe.links = append(ep.fe.links, cmdLink{parent: recv, file: file, path: p})
			}
		}
	case "action":
		if len(args) > 0 {
			if h, ok := ep.handler(args[0]); ok {
				recv.h = &h
			}
		}
	case "name":
		if s := str(0); s != "" && commandWord(s) == s {
			recv.name = s
		}
	case "description", "summary":
		if s := str(0); s != "" && (recv.desc == "" || prop.Text() == "description") {
			recv.desc = s
		}
	case "opts", "optsWithGlobals", "args", "getOptionValue", "helpInformation":
		return nil
	}
	return recv
}

func (ep *entries) yargsCall(recv *cmdObj, n, prop ts.Node, args []ts.Node) *cmdObj {
	switch prop.Text() {
	case "command", "commands":
		if len(args) == 0 {
			return recv
		}
		var spec, desc string
		var builder, handler, mod ts.Node
		cmdSpec := yargsSpec
		if a0 := unwrapExpr(args[0]); len(args) == 1 {
			// A command module of another file.
			if s, ok := requireCall(a0); ok {
				if t := ep.f.r.resolve(ep.f.rel, s); t != "" {
					ep.fe.links = append(ep.fe.links, cmdLink{parent: recv, file: t, yargs: true})
				}
				return recv
			}
			if a := ep.object(a0); a.Kind() != "object" && (a0.Kind() == "identifier" || a0.Kind() == "member_expression") {
				if file, p, ok := ep.xref(a0, false); ok {
					ep.fe.links = append(ep.fe.links, cmdLink{parent: recv, file: file, path: p, yargs: true})
				}
				return recv
			}
		}
		switch a := ep.object(args[0]); a.Kind() {
		case "object":
			if c := ep.modObjs[a.StartByte()]; c != nil {
				// An exported module this file also uses.
				if c != recv && c.parent == nil {
					c.parent = recv
				}
				return recv
			}
			mod = a
			spec = cmdSpec(propValue(a, "command"))
		default:
			spec = cmdSpec(args[0])
			if len(args) > 1 && args[1].Kind() == "string" {
				desc = unquote(args[1])
			}
			if len(args) > 2 {
				if m := ep.object(args[2]); m.Kind() == "object" && len(args) == 3 {
					mod = m
				} else {
					builder = args[2]
				}
			}
			if len(args) > 3 {
				handler = args[3]
			}
		}
		if !mod.IsNull() {
			for _, k := range []string{"describe", "description", "desc"} {
				if v := propValue(mod, k); v.Kind() == "string" && desc == "" {
					desc = unquote(v)
				}
			}
			if v := propValue(mod, "builder"); !v.IsNull() {
				builder = v
			}
			if v := propValue(mod, "handler"); !v.IsNull() {
				handler = v
			}
		}
		name := commandWord(spec)
		if name == "" {
			return recv
		}
		c := ep.newCmd("yargs", name, n)
		c.spec, c.desc, c.parent, c.start = spec, desc, recv, prop.StartLine()
		if !handler.IsNull() {
			if h, ok := ep.handler(handler); ok {
				c.h = &h
			}
		}
		if b := unwrapExpr(builder); isFunction(b) {
			if p := firstParam(b); p != "" {
				ep.vars = append(ep.vars, cmdVar{name: p, start: b.StartByte(), end: b.EndByte(), o: c})
			}
		}
	case "commandDir":
		if len(args) > 0 {
			if dir, ok := dirArg(args[0]); ok {
				recurse := len(args) > 1 && unwrapExpr(propValue(ep.object(args[1]), "recurse")).Kind() == "true"
				ep.fe.dirs = append(ep.fe.dirs, dirLink{parent: recv, dir: path.Join(path.Dir(ep.f.rel), dir), recurse: recurse})
			}
		}
	case "scriptName":
		if a := firstStringArg(n); a != "" && commandWord(a) == a {
			recv.name = a
		}
	case "parse", "parseSync", "parseAsync":
		return nil
	}
	return recv
}

// object is an object literal, directly or through an identifier bound
// to one in the file.
func (ep *entries) object(n ts.Node) ts.Node {
	n = unwrapExpr(n)
	if n.Kind() != "identifier" {
		return n
	}
	var out ts.Node
	ep.f.tree.Root().Walk(func(x ts.Node) bool {
		if !out.IsNull() {
			return false
		}
		if x.Kind() == "variable_declarator" && x.ChildByField("name").Text() == n.Text() {
			if v := unwrapExpr(x.ChildByField("value")); v.Kind() == "object" {
				out = v
			}
		}
		return true
	})
	if out.IsNull() {
		return n
	}
	return out
}

// cmdPath is a command's words, root first.
func cmdPath(o *cmdObj) []string {
	var words []string
	seen := map[*cmdObj]bool{}
	for ; o != nil && !seen[o]; o = o.parent {
		seen[o] = true
		if o.name != "" {
			words = append(words, o.name)
		}
	}
	slices.Reverse(words)
	return words
}

// emit adds the entry and command nodes.
func (ep *entries) emit() {
	f := ep.f
	used := map[string]int{}
	unique := func(key string) string {
		used[key]++
		if n := used[key]; n > 1 {
			key += "#" + strconv.Itoa(n)
		}
		return key
	}
	newDef := func(key, kind, qual, sig, fw string, reg ts.Node, start, end int) *resolve.Def {
		// The node's Name is the key until the corpus is resolved, so the
		// entry is no top-level name of the module (nameEntries). The key
		// is provisional until linkEntries.
		d := &resolve.Def{Key: key, Kind: kind, Name: key, Qualified: qual, Signature: sig, StartLine: start, EndLine: max(end, start),
			SpanStart: reg.StartByte(), SpanEnd: reg.EndByte(), Attrs: map[string]any{"framework": fw}}
		f.mod.Defs = append(f.mod.Defs, d)
		return d
	}
	for _, e := range ep.list {
		spec := e.spec.text()
		key := unique(f.rel + "::" + e.kind + ":" + spec + " " + e.h.label)
		sig := e.sig
		if sig == "" {
			sig = resolve.Flatten(clipLine(e.reg.Text()))
		}
		d := newDef(key, e.kind, spec, sig, e.fw, e.reg, e.reg.StartLine(), e.reg.EndLine())
		for k, v := range e.attrs {
			d.Attrs[k] = v
		}
		ep.link(d, e.h, e.reg.StartLine())
		ep.fe.items = append(ep.fe.items, &epItem{def: d, kind: e.kind, spec: e.spec, label: e.h.label})
	}
	for _, o := range ep.cmds {
		words := cmdPath(o)
		if o.name == "" || len(words) == 0 {
			continue
		}
		full := strings.Join(words, " ")
		key := unique(f.rel + "::" + extract.CommandKind + ":" + full)
		sig := o.spec
		if sig == "" {
			sig = o.name
		}
		o.def = newDef(key, extract.CommandKind, full, sig, o.fw, o.reg, o.start, o.end)
		o.def.Summary = o.desc
		if o.h != nil {
			ep.link(o.def, *o.h, o.start)
		}
		ep.fe.items = append(ep.fe.items, &epItem{def: o.def, cmd: o})
	}
	// linkEntries keeps the commands but not the syntax trees.
	for _, o := range ep.cmds {
		o.reg, o.h = ts.Node{}, nil
	}
}

func clipName(s string) string {
	if len(s) > 200 {
		return s[:200]
	}
	return s
}

// link makes d reference what h runs.
func (ep *entries) link(d *resolve.Def, h handlerRef, line int) {
	if h.qual != "" {
		d.AddUse(resolve.Use{From: ep.f.rel, Path: strings.Split(h.qual, "."), Line: line, Strict: true})
	}
	if !h.node.IsNull() {
		ep.f.uses(h.node, d)
	}
	if !h.inline.IsNull() {
		ep.f.uses(h.inline.ChildByField("body"), d)
	}
	if h.self != "" {
		d.AddUse(resolve.Use{Path: []string{"", h.self}, Line: line})
	}
	if h.file != "" {
		ep.f.refs = append(ep.f.refs, extract.Ref{Src: d.Key, Kind: "references", Line: line, Path: h.file})
	}
}

// nameEntries gives entry and command nodes their names, once resolved.
func nameEntries(files []codegraph.File, names map[string]string) {
	if len(names) == 0 {
		return
	}
	for i := range files {
		for j := range files[i].Nodes {
			if name, ok := names[files[i].Nodes[j].Key]; ok && name != "" {
				files[i].Nodes[j].Name = name
			}
		}
	}
}

// yargsSpec is a yargs command spec: a string, or an array's first
// string (its aliases follow).
func yargsSpec(v ts.Node) string {
	v = unwrapExpr(v)
	switch v.Kind() {
	case "string":
		return unquote(v)
	case "array":
		if e := v.NamedChildren(); len(e) > 0 && e[0].Kind() == "string" {
			return unquote(e[0])
		}
	}
	return ""
}

// xref is the corpus file and name path an expression names, through
// the file's imports and require() calls, else in the file itself. With
// call, a call names its function (a function returning a command).
func (ep *entries) xref(n ts.Node, call bool) (string, []string, bool) {
	n = unwrapExpr(n)
	if s, ok := requireCall(n); ok {
		t := ep.f.r.resolve(ep.f.rel, s)
		return t, nil, t != ""
	}
	if call && n.Kind() == "call_expression" {
		n = unwrapExpr(n.ChildByField("function"))
	}
	p := chain(n)
	if p == nil || p[0] == resolve.Self || p[0] == resolve.Super {
		return "", nil, false
	}
	if li, ok := ep.f.localImports[p[0]]; ok {
		return li.target, append(append([]string{}, li.names...), p[1:]...), true
	}
	return ep.f.rel, p, true
}

// dirArg is a commandDir directory: a relative string, or
// path.join(__dirname, ...strings).
func dirArg(n ts.Node) (string, bool) {
	n = unwrapExpr(n)
	switch n.Kind() {
	case "string":
		s := unquote(n)
		return s, s != "" && !strings.HasPrefix(s, "/")
	case "call_expression":
		switch compact(n.ChildByField("function").Text()) {
		case "path.join", "path.resolve", "join", "resolve":
		default:
			return "", false
		}
		var parts []string
		for i, a := range n.ChildByField("arguments").NamedChildren() {
			if i == 0 && a.Text() == "__dirname" {
				continue
			}
			s := unquote(a)
			if a.Kind() != "string" || strings.HasPrefix(s, "/") {
				return "", false
			}
			parts = append(parts, s)
		}
		if len(parts) == 0 {
			return "", false
		}
		return path.Join(parts...), true
	}
	return "", false
}

var yargsModuleKeys = map[string]bool{"command": true, "describe": true, "description": true, "desc": true, "builder": true,
	"handler": true}

// yargsModules records the file's yargs command modules, by the name
// that imports them: "" for the module itself, "default", or an export's
// name.
func (ep *entries) yargsModules(root ts.Node) {
	sep := map[string]ts.Node{} // separate exports by name
	var sepReg ts.Node
	cjs := false
	objs := map[string]ts.Node{}
	var aliases [][2]string // module key, object variable
	describe := func(get func(string) ts.Node) string {
		for _, k := range []string{"describe", "description", "desc"} {
			if v := unwrapExpr(get(k)); v.Kind() == "string" {
				return unquote(v)
			}
		}
		return ""
	}
	fromObj := func(o ts.Node, keys ...string) {
		o = unwrapExpr(o)
		if o.Kind() != "object" || yargsSpec(propValue(o, "command")) == "" ||
			propValue(o, "handler").IsNull() && propValue(o, "builder").IsNull() {
			return
		}
		c := ep.modObjs[o.StartByte()]
		if c == nil {
			get := func(k string) ts.Node { return propValue(o, k) }
			c = ep.moduleCmd(get("command"), describe(get), get("builder"), get("handler"), "", get("command"))
			if c == nil {
				return
			}
			ep.modObjs[o.StartByte()] = c
		}
		for _, k := range keys {
			ep.fe.modules[k] = c
		}
	}
	exportName := func(left string) string {
		switch {
		case strings.HasPrefix(left, "exports.") && strings.Count(left, ".") == 1:
			return strings.TrimPrefix(left, "exports.")
		case strings.HasPrefix(left, "module.exports.") && strings.Count(left, ".") == 2:
			return strings.TrimPrefix(left, "module.exports.")
		}
		return ""
	}
	for _, st := range root.NamedChildren() {
		switch st.Kind() {
		case "export_statement":
			d := st.ChildByField("declaration")
			switch d.Kind() {
			case "lexical_declaration", "variable_declaration":
				for _, x := range d.NamedChildren() {
					if x.Kind() != "variable_declarator" || x.ChildByField("name").Kind() != "identifier" {
						continue
					}
					name, v := x.ChildByField("name").Text(), x.ChildByField("value")
					if yargsModuleKeys[name] {
						sep[name] = v
						if name == "command" {
							sepReg = x
						}
					}
					fromObj(v, name)
				}
			case "function_declaration", "generator_function_declaration":
				if name := d.ChildByField("name").Text(); name == "handler" || name == "builder" {
					sep[name] = d
				}
			case "":
				if v := unwrapExpr(st.ChildByField("value")); v.Kind() == "identifier" {
					aliases = append(aliases, [2]string{"default", v.Text()})
				} else if !v.IsNull() {
					fromObj(v, "default")
				}
			}
		case "lexical_declaration", "variable_declaration":
			for _, x := range st.NamedChildren() {
				if x.Kind() == "variable_declarator" && x.ChildByField("name").Kind() == "identifier" {
					objs[x.ChildByField("name").Text()] = x.ChildByField("value")
				}
			}
		case "expression_statement":
			k := st.NamedChildren()
			if len(k) == 0 || k[0].Kind() != "assignment_expression" {
				continue
			}
			left, right := compact(k[0].ChildByField("left").Text()), k[0].ChildByField("right")
			if left == "module.exports" {
				if r := unwrapExpr(right); r.Kind() == "identifier" {
					aliases = append(aliases, [2]string{"", r.Text()}, [2]string{"default", r.Text()})
				} else {
					fromObj(right, "", "default")
				}
				continue
			}
			name := exportName(left)
			if name == "" {
				continue
			}
			if yargsModuleKeys[name] {
				sep[name], cjs = right, true
				if name == "command" {
					sepReg = k[0]
				}
			}
			fromObj(right, name)
		}
	}
	for _, a := range aliases {
		if o, ok := objs[a[1]]; ok {
			fromObj(o, a[0])
		}
	}
	cmd := sep["command"]
	if cmd.IsNull() || sep["handler"].IsNull() && sep["builder"].IsNull() {
		return
	}
	hq := ""
	if h := unwrapExpr(sep["handler"]); (h.Kind() == "function_declaration" || isFunction(h)) && ep.keys[ep.f.rel+"::handler"] {
		hq = "handler"
	}
	get := func(k string) ts.Node { return sep[k] }
	if c := ep.moduleCmd(cmd, describe(get), sep["builder"], sep["handler"], hq, sepReg); c != nil {
		ep.fe.modules[""] = c
		if cjs {
			ep.fe.modules["default"] = c
		}
	}
}

// moduleCmd makes a yargs command module's command. Its builder's
// parameter is the command, so commands the builder adds nest under it.
func (ep *entries) moduleCmd(command ts.Node, desc string, builder, handler ts.Node, handlerQual string, reg ts.Node) *cmdObj {
	spec := yargsSpec(command)
	name := commandWord(spec)
	if name == "" {
		return nil
	}
	if reg.IsNull() {
		reg = command
	}
	c := ep.newCmd("yargs", name, reg)
	c.spec, c.desc, c.module = spec, desc, true
	ep.moduleCmds = true
	switch {
	case handlerQual != "":
		c.h = &handlerRef{label: handlerQual, qual: handlerQual}
	case !handler.IsNull():
		if h, ok := ep.handler(handler); ok {
			c.h = &h
		}
	}
	if b := unwrapExpr(builder); isFunction(b) || b.Kind() == "function_declaration" {
		if p := firstParam(b); p != "" {
			ep.vars = append(ep.vars, cmdVar{name: p, start: b.StartByte(), end: b.EndByte(), o: c})
		}
	}
	return c
}

// exportedCmds records the commander commands the file exports, or that
// its functions return, by name ("" for module.exports).
func (ep *entries) exportedCmds(root ts.Node) {
	if !ep.pkgs["commander"] && !ep.pkgs["@commander-js/extra-typings"] {
		return
	}
	set := func(name string, o *cmdObj) {
		if o != nil {
			ep.fe.cmdExports[name] = o
		}
	}
	value := func(v ts.Node) *cmdObj {
		v = unwrapExpr(v)
		if isFunction(v) {
			return ep.returned(v)
		}
		if v.Kind() == "identifier" {
			if o := ep.fe.cmdExports[v.Text()]; o != nil {
				return o
			}
		}
		return ep.cmd(v)
	}
	for _, st := range root.NamedChildren() {
		s := st
		if st.Kind() == "export_statement" {
			d := st.ChildByField("declaration")
			if d.IsNull() {
				if v := st.ChildByField("value"); !v.IsNull() {
					set("default", value(v))
				}
				continue
			}
			s = d
			if st.HasChild("default") && (d.Kind() == "function_declaration" || d.Kind() == "generator_function_declaration") {
				set("default", ep.returned(d))
			}
		}
		switch s.Kind() {
		case "lexical_declaration", "variable_declaration":
			for _, x := range s.NamedChildren() {
				if x.Kind() == "variable_declarator" && x.ChildByField("name").Kind() == "identifier" {
					set(x.ChildByField("name").Text(), value(x.ChildByField("value")))
				}
			}
		case "function_declaration", "generator_function_declaration":
			set(s.ChildByField("name").Text(), ep.returned(s))
		case "expression_statement":
			k := s.NamedChildren()
			if len(k) == 0 || k[0].Kind() != "assignment_expression" {
				continue
			}
			left, right := compact(k[0].ChildByField("left").Text()), k[0].ChildByField("right")
			switch {
			case left == "module.exports":
				o := value(right)
				set("", o)
				set("default", o)
			case strings.HasPrefix(left, "exports.") && strings.Count(left, ".") == 1:
				set(strings.TrimPrefix(left, "exports."), value(right))
			case strings.HasPrefix(left, "module.exports.") && strings.Count(left, ".") == 2:
				set(strings.TrimPrefix(left, "module.exports."), value(right))
			}
		}
	}
}

// returned is the command a function returns, if any.
func (ep *entries) returned(fn ts.Node) *cmdObj {
	body := fn.ChildByField("body")
	if body.IsNull() {
		return nil
	}
	if body.Kind() != "statement_block" {
		return ep.cmd(body)
	}
	var out *cmdObj
	body.Walk(func(x ts.Node) bool {
		if out != nil {
			return false
		}
		switch x.Kind() {
		case "arrow_function", "function_expression", "function", "function_declaration", "generator_function",
			"generator_function_declaration", "method_definition", "class", "class_declaration":
			return false
		case "return_statement":
			if k := x.NamedChildren(); len(k) > 0 {
				out = ep.cmd(k[0])
			}
			return false
		}
		return true
	})
	return out
}

// AWS Lambda.

// lambdas records the file's AWS Lambda handlers: its exported functions
// and values (export const, export function, exports.x =,
// module.exports.x =).
func (ep *entries) lambdas(root ts.Node) {
	if !ep.pkgs["aws-lambda"] && !ep.pkgs["@middy/core"] {
		return
	}
	for _, st := range root.NamedChildren() {
		switch st.Kind() {
		case "export_statement":
			switch d := st.ChildByField("declaration"); d.Kind() {
			case "lexical_declaration", "variable_declaration":
				for _, x := range d.NamedChildren() {
					if x.Kind() == "variable_declarator" && x.ChildByField("name").Kind() == "identifier" {
						ep.lambda(st, x.ChildByField("name").Text(), x.ChildByField("type"), x.ChildByField("value"))
					}
				}
			case "function_declaration", "generator_function_declaration":
				ep.lambda(st, d.ChildByField("name").Text(), ts.Node{}, d)
			}
		case "expression_statement":
			k := st.NamedChildren()
			if len(k) == 0 || k[0].Kind() != "assignment_expression" {
				continue
			}
			left := compact(k[0].ChildByField("left").Text())
			name := ""
			switch {
			case strings.HasPrefix(left, "exports.") && strings.Count(left, ".") == 1:
				name = strings.TrimPrefix(left, "exports.")
			case strings.HasPrefix(left, "module.exports.") && strings.Count(left, ".") == 2:
				name = strings.TrimPrefix(left, "module.exports.")
			}
			if name != "" {
				ep.lambda(st, name, ts.Node{}, k[0].ChildByField("right"))
			}
		}
	}
}

// lambda records the export name (its type annotation typ, its value v)
// if it is a Lambda handler: typed with an aws-lambda handler type, named
// handler with an aws-lambda event parameter, or wrapped by middy.
func (ep *entries) lambda(reg ts.Node, name string, typ, v ts.Node) {
	typed, event := false, ""
	if t, tn, ok := ep.lambdaType(typ); ok && strings.Contains(t, "Handler") {
		typed, event = true, ep.handlerEvent(t, tn)
	}
	fn := unwrapExpr(v)
	var h handlerRef
	if fn.Kind() == "function_declaration" || fn.Kind() == "generator_function_declaration" || isFunction(fn) {
		if e := ep.paramEvent(fn); e != "" {
			event = e
			typed = typed || name == "handler"
		}
		if !typed {
			return
		}
		h = handlerRef{label: name, inline: fn}
		if ep.keys[ep.f.rel+"::"+name] {
			h = handlerRef{label: name, qual: name}
		}
	} else {
		if inner, ok := ep.middy(fn); ok {
			typed, fn = true, inner
			if event == "" {
				event = ep.fnEvent(inner)
			}
		}
		if !typed || fn.IsNull() {
			return
		}
		var ok bool
		if h, ok = ep.handler(fn); !ok {
			return
		}
	}
	attrs := map[string]any{}
	if event != "" {
		attrs["event"] = event
	}
	ep.list = append(ep.list, entry{kind: extract.ConsumerKind, fw: "aws-lambda", spec: litSpec("aws-lambda"), reg: reg, h: h,
		attrs: attrs})
}

// lambdaType is the aws-lambda type a type or type annotation names
// (SQSHandler, lambda.SQSEvent), and the type.
func (ep *entries) lambdaType(t ts.Node) (string, ts.Node, bool) {
	if t.Kind() == "type_annotation" {
		k := t.NamedChildren()
		if len(k) == 0 {
			return "", ts.Node{}, false
		}
		t = k[0]
	}
	p := typePath(t)
	if p == nil {
		return "", ts.Node{}, false
	}
	b, ok := ep.b[p[0]]
	if !ok || b.pkg != "aws-lambda" {
		return "", ts.Node{}, false
	}
	words := p[1:]
	if b.name != "" {
		words = append([]string{b.name}, words...)
	}
	if len(words) == 0 {
		return "", ts.Node{}, false
	}
	return words[len(words)-1], t, true
}

// handlerEvent is the event type of an aws-lambda handler type: the
// first type argument of Handler<E>, else the name with Handler as Event
// (SQSHandler, SQSEvent; APIGatewayProxyHandlerV2, APIGatewayProxyEventV2).
func (ep *entries) handlerEvent(name string, t ts.Node) string {
	if name == "Handler" {
		if t.Kind() == "generic_type" {
			if a := t.ChildByField("type_arguments").NamedChildren(); len(a) > 0 {
				if n, _, ok := ep.lambdaType(a[0]); ok {
					return n
				}
				if p := typePath(a[0]); p != nil {
					return p[len(p)-1]
				}
			}
		}
		return ""
	}
	i := strings.LastIndex(name, "Handler")
	return name[:i] + "Event" + name[i+len("Handler"):]
}

// paramEvent is the aws-lambda type of a function's first parameter,
// other than Context and Callback.
func (ep *entries) paramEvent(fn ts.Node) string {
	k := fn.ChildByField("parameters").NamedChildren()
	if len(k) == 0 || k[0].Kind() != "required_parameter" && k[0].Kind() != "optional_parameter" {
		return ""
	}
	name, _, ok := ep.lambdaType(k[0].ChildByField("type"))
	if !ok || name == "Context" || name == "Callback" || strings.Contains(name, "Handler") {
		return ""
	}
	return name
}

// fnEvent is the event type of a function middy wraps: inline, or a
// top-level function or typed constant of the file.
func (ep *entries) fnEvent(fn ts.Node) string {
	fn = unwrapExpr(fn)
	if isFunction(fn) {
		return ep.paramEvent(fn)
	}
	if fn.Kind() != "identifier" {
		return ""
	}
	for _, st := range ep.f.tree.Root().NamedChildren() {
		if st.Kind() == "export_statement" && !st.ChildByField("declaration").IsNull() {
			st = st.ChildByField("declaration")
		}
		switch st.Kind() {
		case "function_declaration":
			if st.ChildByField("name").Text() == fn.Text() {
				return ep.paramEvent(st)
			}
		case "lexical_declaration", "variable_declaration":
			for _, x := range st.NamedChildren() {
				if x.Kind() != "variable_declarator" || x.ChildByField("name").Text() != fn.Text() {
					continue
				}
				if t, tn, ok := ep.lambdaType(x.ChildByField("type")); ok && strings.Contains(t, "Handler") {
					return ep.handlerEvent(t, tn)
				}
				if v := unwrapExpr(x.ChildByField("value")); isFunction(v) {
					return ep.paramEvent(v)
				}
			}
		}
	}
	return ""
}

// middy is the function a middy chain wraps: middy(fn)...,
// middy()....handler(fn).
func (ep *entries) middy(v ts.Node) (ts.Node, bool) {
	var inner ts.Node
	for n := unwrapExpr(v); n.Kind() == "call_expression"; {
		fn := unwrapExpr(n.ChildByField("function"))
		args := n.ChildByField("arguments").NamedChildren()
		if pkg, p, ok := ep.entity(fn); ok && pkg == "@middy/core" && p == "" {
			if inner.IsNull() && len(args) > 0 && unwrapExpr(args[0]).Kind() != "object" {
				inner = args[0]
			}
			return inner, true
		}
		if fn.Kind() != "member_expression" {
			break
		}
		if memberName(fn.ChildByField("property")) == "handler" && inner.IsNull() && len(args) > 0 {
			inner = args[0]
		}
		n = unwrapExpr(fn.ChildByField("object"))
	}
	return ts.Node{}, false
}
