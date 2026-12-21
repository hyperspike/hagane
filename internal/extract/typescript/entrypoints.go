package typescript

import (
	"slices"
	"strconv"
	"strings"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract"
	"vouchersecurity.com/codeboard/internal/extract/resolve"
	ts "vouchersecurity.com/codeboard/internal/extract/treesitter"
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
	"@nestjs/bull": true, "@nestjs/bullmq": true, "commander": true, "@commander-js/extra-typings": true, "yargs": true}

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
	kind, spec, fw string
	reg            ts.Node // the registration, for lines and span
	sig            string
	h              handlerRef
}

// cmdObj is a command a commander or yargs program declares.
type cmdObj struct {
	fw         string
	name, spec string
	desc       string
	parent     *cmdObj
	reg        ts.Node // the .command call, or the expression making a root
	start, end int
	h          *handlerRef
	pos        int
	def        *resolve.Def
}

type cmdVar struct {
	name       string
	start, end int
	o          *cmdObj
}

type entries struct {
	f     *file
	b     map[string]fwBinding
	pkgs  map[string]bool
	list  []entry
	keys  map[string]bool // node keys of the file
	queue map[string]string
	// topics and groups by kafkajs consumer receiver text.
	topics map[string][]string
	groups map[string]string
	// Commands.
	memo   map[[2]int]*cmdObj
	vars   []cmdVar
	cmds   []*cmdObj
	single map[string]*cmdObj
}

// entryPoints records the file's schedules, consumers and commands.
func (f *file) entryPoints(root ts.Node) {
	if f.mod.Test {
		return
	}
	ep := &entries{f: f, b: map[string]fwBinding{}, pkgs: map[string]bool{}}
	ep.bindings(root)
	if len(ep.pkgs) == 0 {
		return
	}
	ep.keys = map[string]bool{}
	for _, d := range f.mod.Defs {
		ep.keys[d.Key] = true
	}
	ep.queue, ep.topics, ep.groups = map[string]string{}, map[string][]string{}, map[string]string{}
	ep.memo, ep.single = map[[2]int]*cmdObj{}, map[string]*cmdObj{}
	root.Walk(ep.prepass)
	root.Walk(ep.visit)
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

func (ep *entries) add(kind, fw, spec string, reg ts.Node, hn ts.Node) {
	h, ok := ep.handler(hn)
	if !ok {
		return
	}
	if spec == "" {
		spec = fw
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
				ep.queue[holder] = specText(args[0])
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
				ep.topics[recv] = append(ep.topics[recv], specText(t))
			}
			if t := propValue(args[0], "topics"); t.Kind() == "array" {
				for _, e := range t.NamedChildren() {
					ep.topics[recv] = append(ep.topics[recv], specText(e))
				}
			}
		case "consumer":
			if g := propValue(args[0], "groupId"); !g.IsNull() {
				if holder := holderOf(n); holder != "" {
					ep.groups[holder] = specText(g)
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
			ep.add(extract.ConsumerKind, "bullmq", specText(args[0]), n, args[1])
		}
	case "sqs-consumer:Consumer":
		ep.sqs(n, args)
	}
}

func (ep *entries) cronJob(n ts.Node, args []ts.Node) {
	switch {
	case len(args) == 1 && args[0].Kind() == "object":
		ep.add(extract.ScheduleKind, "cron", specText(propValue(args[0], "cronTime")), n, propValue(args[0], "onTick"))
	case len(args) >= 2:
		ep.add(extract.ScheduleKind, "cron", specText(args[0]), n, args[1])
	}
}

func (ep *entries) sqs(n ts.Node, args []ts.Node) {
	if len(args) == 0 || args[0].Kind() != "object" {
		return
	}
	src := ""
	if q := propValue(args[0], "queueUrl"); !q.IsNull() {
		src = specText(q)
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
				ep.add(extract.ScheduleKind, "node-cron", specText(args[0]), n, args[1])
			}
		case "cron:CronJob.from":
			if len(args) == 1 && args[0].Kind() == "object" {
				ep.cronJob(n, args)
			}
		case "cron:job":
			ep.cronJob(n, args)
		case "node-schedule:scheduleJob":
			if len(args) >= 2 {
				ep.add(extract.ScheduleKind, "node-schedule", specText(args[len(args)-2]), n, args[len(args)-1])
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
		src := strings.Join(ep.topics[r], ",")
		if src == "" {
			src = ep.groups[r]
		}
		for _, k := range []string{"eachMessage", "eachBatch"} {
			if v := propValue(args[0], k); !v.IsNull() {
				ep.add(extract.ConsumerKind, "kafkajs", src, n, v)
			}
		}
	case "consume":
		if ep.pkgs["amqplib"] && len(args) >= 2 && args[1].Kind() != "string" {
			ep.add(extract.ConsumerKind, "amqplib", specText(args[0]), n, args[1])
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
			ep.add(extract.ConsumerKind, fw, specText(args[0]), n, cb)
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
	queue, known := "", false
	if recv.Kind() == "new_expression" {
		if pkg, path, ok := ep.entity(recv.ChildByField("constructor")); ok && path == "" && (pkg == "bull" || pkg == "bee-queue") {
			if a := recv.ChildByField("arguments").NamedChildren(); len(a) > 0 {
				queue, known, fw = specText(a[0]), true, pkg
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
		if queue == "" {
			queue = fw
		}
		queue += ":" + unquote(args[0])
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
	queue, processor := "", ""
	for _, d := range decos {
		if pkg, name, args, ok := ep.decorator(d); ok && name == "Processor" && (pkg == "@nestjs/bull" || pkg == "@nestjs/bullmq") {
			processor = pkg
			if len(args) > 0 {
				queue = specText(args[0])
				if args[0].Kind() == "object" {
					queue = specText(propValue(args[0], "name"))
				}
			}
			if queue == "" {
				queue = pkg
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
			kind, spec := "", ""
			switch pkg + ":" + dn {
			case "@nestjs/schedule:Cron":
				if len(args) > 0 {
					kind, spec = extract.ScheduleKind, specText(args[0])
				}
			case "@nestjs/schedule:Interval", "@nestjs/schedule:Timeout":
				if len(args) > 0 {
					kind, spec = extract.ScheduleKind, strings.ToLower(dn)+"="+specText(args[len(args)-1])
				}
			case "@nestjs/microservices:MessagePattern", "@nestjs/microservices:EventPattern":
				kind = extract.ConsumerKind
				if len(args) > 0 {
					spec = specText(args[0])
				}
			case "@nestjs/bull:Process":
				if processor != "@nestjs/bull" {
					continue
				}
				kind, spec = extract.ConsumerKind, queue
				if len(args) > 0 {
					job := specText(args[0])
					if args[0].Kind() == "object" {
						job = specText(propValue(args[0], "name"))
					}
					if job != "" {
						spec += ":" + job
					}
				}
			}
			if kind == "" {
				continue
			}
			if spec == "" {
				spec = pkg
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
	if !ep.pkgs["commander"] && !ep.pkgs["@commander-js/extra-typings"] && !ep.pkgs["yargs"] {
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
	o := &cmdObj{fw: fw, name: name, reg: reg, start: reg.StartLine(), end: reg.EndLine(), pos: len(ep.cmds)}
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
			if c := ep.cmd(args[0]); c != nil && c != recv && c.parent == nil && c.name != "" {
				c.parent = recv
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
		cmdSpec := func(v ts.Node) string {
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
		switch a := ep.object(args[0]); a.Kind() {
		case "object":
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
	newDef := func(key, kind, name, qual, sig, fw string, reg ts.Node, start, end int) *resolve.Def {
		// The node's Name is the key until the corpus is resolved, so the
		// entry is no top-level name of the module (nameEntries).
		d := &resolve.Def{Key: key, Kind: kind, Name: key, Qualified: qual, Signature: sig, StartLine: start, EndLine: max(end, start),
			SpanStart: reg.StartByte(), SpanEnd: reg.EndByte(), Attrs: map[string]any{"framework": fw}}
		if f.entryNames == nil {
			f.entryNames = map[string]string{}
		}
		f.entryNames[key] = clipName(name)
		f.mod.Defs = append(f.mod.Defs, d)
		return d
	}
	for _, e := range ep.list {
		key := unique(f.rel + "::" + e.kind + ":" + e.spec + " " + e.h.label)
		sig := e.sig
		if sig == "" {
			sig = resolve.Flatten(clipLine(e.reg.Text()))
		}
		d := newDef(key, e.kind, e.h.label, e.spec, sig, e.fw, e.reg, e.reg.StartLine(), e.reg.EndLine())
		ep.link(d, e.h, e.reg.StartLine())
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
		o.def = newDef(key, extract.CommandKind, o.name, full, sig, o.fw, o.reg, o.start, o.end)
		o.def.Summary = o.desc
		if o.h != nil {
			ep.link(o.def, *o.h, o.start)
		}
	}
	for _, o := range ep.cmds {
		if o.def == nil {
			continue
		}
		for p := o.parent; p != nil && p != o; p = p.parent {
			if p.def != nil {
				o.def.Parent = p.def
				break
			}
		}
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
