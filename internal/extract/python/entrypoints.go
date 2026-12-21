package python

import (
	"slices"
	"strings"

	"vouchersecurity.com/codeboard/internal/extract"
	"vouchersecurity.com/codeboard/internal/extract/resolve"
	ts "vouchersecurity.com/codeboard/internal/extract/treesitter"
)

// Entry points that run code without an HTTP request: scheduled tasks
// (extract.ScheduleKind), message and event consumers
// (extract.ConsumerKind) and command-line commands (extract.CommandKind).
// Each is a node of the file that registers it, referencing its handler,
// as a route is. Frameworks are matched through the file's imports of
// them (from celery import shared_task, import click), and objects
// (a Celery app, a click group) through their constructor, across
// modules, so a .task or .command on anything else is not taken. Test
// files are skipped.
//
// Schedules, keyed `<file>::schedule:<spec> <handler>`:
//
//   - APScheduler: scheduler.add_job(func, "cron"|"interval", hour=3) and
//     @scheduler.scheduled_job("cron", ...) on a ...Scheduler() of
//     apscheduler (flask_apscheduler's APScheduler and its @scheduler.task
//     too), or a trigger object (CronTrigger(...)). The spec is the
//     trigger and its arguments: "cron hour=3 minute=0".
//   - Celery beat: beat_schedule (app.conf.beat_schedule = {...},
//     CELERY_BEAT_SCHEDULE, conf.update(beat_schedule=...)) entries whose
//     "task" names a task of the corpus; the spec is the "schedule"
//     expression. @periodic_task(run_every=...).
//   - schedule: schedule.every(10).minutes.do(job), spec "every(10).minutes".
//   - faust: @app.timer(10.0) and @app.crontab("0 * * * *").
//   - kopf: @kopf.timer(...) and @kopf.on.timer(...), spec "interval=60".
//
// Consumers, keyed `<file>::consumer:<source> <handler>`:
//
//   - Celery: @app.task and @app.task(...) on a Celery() app,
//     @shared_task and @celery.task; the source is the task name, name=
//     or the dotted module and function.
//   - dramatiq: @dramatiq.actor; the source is the actor name.
//   - faust: @app.agent(topic) on a faust.App(); the source is the topic's
//     name (app.topic("greetings")).
//   - Kafka: a function that iterates over a kafka-python KafkaConsumer it
//     constructs (aiokafka's AIOKafkaConsumer with async for), or calls
//     .poll() or .consume() on a confluent-kafka Consumer; one node per
//     topic (constructor arguments or subscribe([...])).
//   - kopf: @kopf.on.create, update, delete, resume and event; one node
//     per handler and resource ("zalando.org/v1/kopfexamples"), with the
//     events in attrs.events.
//
// Commands, keyed `<file>::command:<path>`: click's @click.command(),
// @click.group() and @<group>.command() / .group(), click.Group(), and
// typer's @app.command() on a typer.Typer(). The path is the groups'
// names and the command's, joined by spaces, each name= or the
// function's name with _ as -; add_command(cmd, name=) and
// add_typer(app, name=) nest them. A typer app without a name adds no
// word.

// pyObj is an object entry points hang off: a Celery or faust app, an
// APScheduler scheduler, a typer app or a click group.
type pyObj struct {
	kind string // celery, faust, apscheduler, typer, click
	// name is a click group's or typer app's command word, and parent the
	// group it was declared under (@cli.group()).
	name   string
	parent [2]string
}

// pyEntry is an entry point waiting for its receiver and handler.
type pyEntry struct {
	kind, framework string
	// need is the kind of object receiver must be; "" when the import
	// decided.
	need     string
	receiver [2]string
	// self is a command's identity, for add_command: its file and
	// function.
	self [2]string
	// source is a consumer's source, a schedule's spec or a command's word.
	source  string
	handler []string // the handler's path, from module from ("" is the file's scope)
	from    string
	task    string // Celery beat: the task name to resolve
	start   int
	end     int
	sig     string
	summary string
	attrs   map[string]any
}

// pyMount nests a command or typer app under a group.
type pyMount struct {
	parent, child [2]string
	name          string
}

// entries is what a file declares for entry points.
type entries struct {
	objs    map[string]pyObj
	aliases map[string][2]string // imported names, for re-exported objects
	mounts  []pyMount
	items   []pyEntry
}

var (
	celeryTasks    = map[string]bool{"celery.shared_task": true, "celery.task": true, "celery.app.shared_task": true}
	celeryPeriodic = map[string]bool{"celery.task.periodic_task": true, "celery.decorators.periodic_task": true}
	kopfEvents     = map[string]bool{"create": true, "update": true, "delete": true, "resume": true, "event": true}
	// apsOptions are add_job's options, not its trigger's arguments.
	apsOptions = map[string]bool{"func": true, "trigger": true, "args": true, "kwargs": true, "id": true, "name": true,
		"misfire_grace_time": true, "coalesce": true, "max_instances": true, "next_run_time": true, "jobstore": true,
		"executor": true, "replace_existing": true}
	beatNames = map[string]bool{"beat_schedule": true, "CELERY_BEAT_SCHEDULE": true, "CELERYBEAT_SCHEDULE": true}
)

// extPath is the dotted path of a name or attribute chain bound to a
// module outside the corpus ("click.command"), or "".
func (f *file) extPath(n ts.Node) string {
	p := chain(n)
	if p == nil {
		return ""
	}
	base, ok := f.ext[p[0]]
	if !ok {
		return ""
	}
	return strings.Join(append([]string{base}, p[1:]...), ".")
}

// importsModule reports an import of the outside module mod or a module
// under it.
func (f *file) importsModule(mod string) bool {
	for _, v := range f.ext {
		if v == mod || strings.HasPrefix(v, mod+".") {
			return true
		}
	}
	return false
}

// defOf is the declaration of a function definition node, or nil for a
// nested function, which is not one.
func (f *file) defOf(fn ts.Node) *resolve.Def {
	name := fn.ChildByField("name").Text()
	for _, d := range f.mod.Defs {
		if (d.Kind == "function" || d.Kind == "method") && d.Name == name && d.EndLine == fn.EndLine() &&
			d.StartLine <= fn.StartLine() {
			return d
		}
	}
	return nil
}

func (f *file) member(d *resolve.Def) []string {
	return strings.Split(strings.TrimPrefix(d.Key, f.rel+"::"), ".")
}

// handlerPath is the path of a handler argument (job, tasks.job,
// self.tick) and the module it starts in.
func (f *file) handlerPath(n ts.Node, line int) ([]string, string) {
	p := chain(n)
	if p == nil {
		return nil, ""
	}
	if p[0] != resolve.Self {
		return p, ""
	}
	var in *resolve.Def
	for _, d := range f.mod.Defs {
		if d.StartLine <= line && line <= d.EndLine && (in == nil || d.EndLine-d.StartLine < in.EndLine-in.StartLine) {
			in = d
		}
	}
	if in == nil || in.Parent == nil || in.Parent.Kind != "class" || len(p) < 2 {
		return nil, ""
	}
	return append(f.member(in.Parent), p[1:]...), f.rel
}

// commandWord is a click or typer command's name: the first argument or
// name=, else the function's name with _ as -.
func commandWord(call ts.Node, fn string) string {
	if !call.IsNull() {
		if s := kwString(call, "name"); s != "" {
			return s
		}
		if args := call.ChildByField("arguments").NamedChildren(); len(args) > 0 {
			if s, ok := plainString(args[0]); ok {
				return s
			}
		}
	}
	return strings.ReplaceAll(fn, "_", "-")
}

// valueText is an argument's value as written, a plain string unquoted.
func valueText(n ts.Node) string {
	if s, ok := plainString(n); ok {
		return s
	}
	return resolve.Flatten(n.Text())
}

// triggerSpec is an APScheduler trigger and its arguments, from the
// arguments after the first skip positional ones; "" without a cron or
// interval trigger.
func triggerSpec(call ts.Node, skip int) string {
	var trigger ts.Node
	var parts []string
	pos := 0
	for _, a := range call.ChildByField("arguments").NamedChildren() {
		if a.Kind() == "keyword_argument" {
			name := a.ChildByField("name").Text()
			switch {
			case name == "trigger":
				trigger = a.ChildByField("value")
			case !apsOptions[name]:
				parts = append(parts, name+"="+valueText(a.ChildByField("value")))
			}
			continue
		}
		if a.Kind() == "list_splat" || a.Kind() == "dictionary_splat" {
			continue
		}
		if pos == skip && trigger.IsNull() {
			trigger = a
		}
		pos++
	}
	switch {
	case trigger.Kind() == "string":
		s, _ := plainString(trigger)
		if s != "cron" && s != "interval" {
			return ""
		}
		return strings.Join(append([]string{s}, parts...), " ")
	case trigger.Kind() == "call" && strings.Contains(trigger.ChildByField("function").Text(), "Trigger"):
		return strings.Join(append([]string{resolve.Flatten(trigger.Text())}, parts...), " ")
	}
	return ""
}

// kwSpec writes the named keyword arguments of call: "interval=60".
func kwSpec(call ts.Node, names ...string) string {
	var parts []string
	for _, n := range names {
		if v := kwArg(call, n); !v.IsNull() {
			parts = append(parts, n+"="+valueText(v))
		}
	}
	return strings.Join(parts, " ")
}

// entrypoints records the file's schedules, consumers and commands.
func (f *file) entrypoints(root ts.Node) {
	if f.mod.Test {
		return
	}
	e := &f.entry
	e.objs = map[string]pyObj{}
	e.aliases = map[string][2]string{}
	for _, imp := range f.mod.Imports {
		if imp.File != "" && len(imp.Names) == 1 && imp.Local != "" {
			e.aliases[imp.Local] = [2]string{imp.File, imp.Names[0]}
		}
	}
	topics := map[string]string{} // faust: variable -> topic name
	for _, st := range root.NamedChildren() {
		if st.Kind() != "expression_statement" {
			continue
		}
		a := st.NamedChildren()
		if len(a) == 0 || a[0].Kind() != "assignment" {
			continue
		}
		left, right := a[0].ChildByField("left"), a[0].ChildByField("right")
		if left.Kind() != "identifier" || right.Kind() != "call" {
			continue
		}
		v, fn := left.Text(), right.ChildByField("function")
		full := f.extPath(fn)
		switch {
		case full == "celery.Celery":
			e.objs[v] = pyObj{kind: "celery"}
		case full == "faust.App":
			e.objs[v] = pyObj{kind: "faust"}
		case full == "typer.Typer":
			e.objs[v] = pyObj{kind: "typer", name: kwString(right, "name")}
		case full == "click.Group":
			e.objs[v] = pyObj{kind: "click", name: commandWord(right, v)}
		case full == "flask_apscheduler.APScheduler" || strings.HasPrefix(full, "apscheduler.") && strings.HasSuffix(full, "Scheduler"):
			e.objs[v] = pyObj{kind: "apscheduler"}
		case fn.Kind() == "attribute" && fn.ChildByField("attribute").Text() == "topic":
			if s, ok := firstString(right.ChildByField("arguments")); ok {
				topics[v] = s
			}
		}
	}
	root.Walk(func(n ts.Node) bool {
		switch n.Kind() {
		case "decorated_definition":
			f.entryDecorators(n, topics)
		case "function_definition":
			f.kafkaConsumers(n)
		case "assignment":
			l := n.ChildByField("left")
			name := l.Text()
			if l.Kind() == "attribute" {
				name = l.ChildByField("attribute").Text()
			}
			if beatNames[name] {
				f.beat(n.ChildByField("right"))
			}
		case "call":
			if n.Parent().Kind() != "decorator" {
				f.registration(n)
			}
		}
		return true
	})
}

// entryDecorators records the entry points a decorated function is.
func (f *file) entryDecorators(n ts.Node, topics map[string]string) {
	def := n.ChildByField("definition")
	if def.Kind() != "function_definition" {
		return
	}
	d := f.defOf(def)
	if d == nil {
		return
	}
	name := d.Name
	handler := f.member(d)
	type kopfRes struct {
		resource   string
		events     []string
		start, end int
		sig        string
	}
	var kopf []*kopfRes
	for _, dec := range n.NamedChildren() {
		if dec.Kind() != "decorator" || len(dec.NamedChildren()) == 0 {
			continue
		}
		expr := dec.NamedChildren()[0]
		fn, call := expr, ts.Node{}
		if expr.Kind() == "call" {
			call, fn = expr, expr.ChildByField("function")
		}
		full := f.extPath(fn)
		base := pyEntry{handler: handler, from: f.rel, self: [2]string{f.rel, name}, start: dec.StartLine(), end: dec.EndLine(),
			sig: resolve.Flatten(clipLine(dec.Text())), summary: d.Summary}
		add := func(kind, framework, need, source string) *pyEntry {
			if source == "" {
				return nil
			}
			x := base
			x.kind, x.framework, x.need, x.source = kind, framework, need, source
			if need != "" && fn.Kind() == "attribute" {
				x.receiver = f.routerID(fn.ChildByField("object"))
				if x.receiver == ([2]string{}) {
					return nil
				}
			}
			f.entry.items = append(f.entry.items, x)
			return &f.entry.items[len(f.entry.items)-1]
		}
		celery := func(need string) {
			task := kwString(call, "name")
			if task == "" {
				task = qualify(f.dotted, name)
			}
			if x := add(extract.ConsumerKind, "celery", need, task); x != nil {
				if q := kwString(call, "queue"); q != "" {
					x.attrs = map[string]any{"queue": q}
				}
			}
		}
		attr := ""
		if fn.Kind() == "attribute" {
			attr = fn.ChildByField("attribute").Text()
		}
		switch {
		case celeryTasks[full]:
			celery("")
		case celeryPeriodic[full]:
			if v := kwArg(call, "run_every"); !v.IsNull() {
				add(extract.ScheduleKind, "celery", "", resolve.Flatten(v.Text()))
			}
		case full == "dramatiq.actor":
			actor := kwString(call, "actor_name")
			if actor == "" {
				actor = name
			}
			if x := add(extract.ConsumerKind, "dramatiq", "", actor); x != nil {
				if q := kwString(call, "queue_name"); q != "" {
					x.attrs = map[string]any{"queue": q}
				}
			}
		case full == "click.command" || full == "click.group":
			word := commandWord(call, name)
			if full == "click.group" {
				f.entry.objs[name] = pyObj{kind: "click", name: word}
			}
			add(extract.CommandKind, "click", "", word)
		case full == "kopf.timer" || full == "kopf.on.timer":
			if spec := kwSpec(call, "interval", "idle", "initial_delay"); spec != "" {
				if x := add(extract.ScheduleKind, "kopf", "", spec); x != nil {
					if r := kopfResource(call); r != "" {
						x.attrs = map[string]any{"resource": r}
					}
				}
			}
		case strings.HasPrefix(full, "kopf.on.") && kopfEvents[strings.TrimPrefix(full, "kopf.on.")]:
			res := kopfResource(call)
			if res == "" {
				res = "kopf"
			}
			i := slices.IndexFunc(kopf, func(k *kopfRes) bool { return k.resource == res })
			if i < 0 {
				kopf = append(kopf, &kopfRes{resource: res, start: base.start, sig: base.sig})
				i = len(kopf) - 1
			}
			k := kopf[i]
			k.events = append(k.events, strings.TrimPrefix(full, "kopf.on."))
			k.end = base.end
		case full != "" || attr == "":
		case attr == "task":
			celery("celery")
			if spec := triggerSpec(call, 0); spec != "" {
				add(extract.ScheduleKind, "apscheduler", "apscheduler", spec)
			}
		case attr == "scheduled_job":
			add(extract.ScheduleKind, "apscheduler", "apscheduler", triggerSpec(call, 0))
		case attr == "agent":
			src := "faust"
			if args := call.ChildByField("arguments").NamedChildren(); len(args) > 0 && args[0].Kind() != "keyword_argument" {
				switch a := args[0]; {
				case a.Kind() == "identifier" && topics[a.Text()] != "":
					src = topics[a.Text()]
				case a.Kind() == "call":
					if s, ok := firstString(a.ChildByField("arguments")); ok {
						src = s
					} else {
						src = resolve.Flatten(a.Text())
					}
				default:
					src = valueText(a)
				}
			}
			add(extract.ConsumerKind, "faust", "faust", src)
		case attr == "timer" && !call.IsNull():
			spec := kwSpec(call, "interval")
			if args := call.ChildByField("arguments").NamedChildren(); spec == "" && len(args) > 0 {
				spec = valueText(args[0])
			}
			add(extract.ScheduleKind, "faust", "faust", spec)
		case attr == "crontab" && !call.IsNull():
			s, _ := firstString(call.ChildByField("arguments"))
			add(extract.ScheduleKind, "faust", "faust", s)
		case attr == "command" || attr == "group":
			word := commandWord(call, name)
			if attr == "group" {
				f.entry.objs[name] = pyObj{kind: "click", name: word, parent: f.routerID(fn.ChildByField("object"))}
			}
			add(extract.CommandKind, "click", "click", word)
			if attr == "command" {
				add(extract.CommandKind, "typer", "typer", word)
			}
		}
	}
	for _, k := range kopf {
		f.entry.items = append(f.entry.items, pyEntry{kind: extract.ConsumerKind, framework: "kopf", source: k.resource,
			handler: handler, from: f.rel, start: k.start, end: k.end, sig: k.sig, summary: d.Summary,
			attrs: map[string]any{"events": strings.Join(k.events, ",")}})
	}
}

// kopfResource is a kopf handler's resource as written: its positional
// strings, or group, version and plural (or kind), joined by /.
func kopfResource(call ts.Node) string {
	var parts []string
	for _, a := range call.ChildByField("arguments").NamedChildren() {
		if a.Kind() == "keyword_argument" {
			continue
		}
		if s, ok := plainString(a); ok {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		for _, k := range []string{"group", "version", "plural", "kind"} {
			if s := kwString(call, k); s != "" {
				parts = append(parts, s)
			}
		}
	}
	return strings.Join(parts, "/")
}

// registration records entry points registered by a call: APScheduler's
// add_job, the schedule library's every().do(), click's add_command,
// typer's add_typer and Celery's conf.update(beat_schedule=...).
func (f *file) registration(n ts.Node) {
	fn := n.ChildByField("function")
	if fn.Kind() != "attribute" {
		return
	}
	obj := fn.ChildByField("object")
	args := n.ChildByField("arguments").NamedChildren()
	line, end := n.StartLine(), n.EndLine()
	sig := resolve.Flatten(clipLine(n.Text()))
	switch fn.ChildByField("attribute").Text() {
	case "add_job":
		spec := triggerSpec(n, 1)
		h := kwArg(n, "func")
		if h.IsNull() && len(args) > 0 && args[0].Kind() != "keyword_argument" {
			h = args[0]
		}
		path, from := f.handlerPath(h, line)
		if spec == "" || path == nil {
			return
		}
		x := pyEntry{kind: extract.ScheduleKind, framework: "apscheduler", need: "apscheduler", source: spec, handler: path,
			from: from, start: line, end: end, sig: sig, receiver: f.routerID(obj)}
		if x.receiver == ([2]string{}) {
			// self.scheduler: the file's import of apscheduler decides.
			if !f.importsModule("apscheduler") && !f.importsModule("flask_apscheduler") {
				return
			}
			x.need = ""
		}
		f.entry.items = append(f.entry.items, x)
	case "do":
		every := false
		for x := obj; !x.IsNull() && !every; {
			switch x.Kind() {
			case "call":
				every = f.extPath(x.ChildByField("function")) == "schedule.every"
				x = x.ChildByField("function")
			case "attribute":
				x = x.ChildByField("object")
			default:
				x = ts.Node{}
			}
		}
		if !every || len(args) == 0 {
			return
		}
		path, from := f.handlerPath(args[0], line)
		if path == nil {
			return
		}
		spec := resolve.Flatten(obj.Text())
		if i := strings.Index(spec, "every"); i >= 0 {
			spec = spec[i:]
		}
		f.entry.items = append(f.entry.items, pyEntry{kind: extract.ScheduleKind, framework: "schedule", source: spec,
			handler: path, from: from, start: line, end: end, sig: sig})
	case "add_command", "add_typer":
		if len(args) > 0 && args[0].Kind() != "keyword_argument" {
			f.entry.mounts = append(f.entry.mounts, pyMount{parent: f.routerID(obj), child: f.routerID(args[0]),
				name: kwString(n, "name")})
		}
	case "update":
		if v := kwArg(n, "beat_schedule"); !v.IsNull() {
			f.beat(v)
		}
	}
}

// beat records a Celery beat schedule's entries, whose tasks resolve
// once every file's tasks are known.
func (f *file) beat(dict ts.Node) {
	if dict.Kind() != "dictionary" {
		return
	}
	for _, p := range dict.NamedChildren() {
		v := p.ChildByField("value")
		if p.Kind() != "pair" || v.Kind() != "dictionary" {
			continue
		}
		var task, spec string
		for _, q := range v.NamedChildren() {
			if q.Kind() != "pair" {
				continue
			}
			k, _ := plainString(q.ChildByField("key"))
			switch k {
			case "task":
				task, _ = plainString(q.ChildByField("value"))
			case "schedule":
				spec = resolve.Flatten(q.ChildByField("value").Text())
			}
		}
		if task == "" || spec == "" {
			continue
		}
		x := pyEntry{kind: extract.ScheduleKind, framework: "celery", source: spec, task: task, start: p.StartLine(),
			end: p.EndLine(), sig: resolve.Flatten(clipLine(p.Text()))}
		if name, ok := plainString(p.ChildByField("key")); ok {
			x.attrs = map[string]any{"entry": name}
		}
		f.entry.items = append(f.entry.items, x)
	}
}

// kafkaFrameworks are the Kafka consumer constructors.
var kafkaFrameworks = map[string]string{"kafka.KafkaConsumer": "kafka-python", "confluent_kafka.Consumer": "confluent-kafka",
	"confluent_kafka.DeserializingConsumer": "confluent-kafka", "aiokafka.AIOKafkaConsumer": "aiokafka"}

// kafkaConsumers records the Kafka consumers a function constructs and
// reads from: iterating over it, or calling poll, consume, getone or
// getmany on it.
func (f *file) kafkaConsumers(fn ts.Node) {
	if f.ext == nil {
		return
	}
	type consumer struct {
		framework  string
		topics     []string
		start, end int
		sig        string
		used       bool
	}
	var all []*consumer
	vars := map[string]*consumer{}
	construct := func(call ts.Node) *consumer {
		fw := kafkaFrameworks[f.extPath(call.ChildByField("function"))]
		if fw == "" {
			return nil
		}
		c := &consumer{framework: fw, start: call.StartLine(), end: call.EndLine(), sig: resolve.Flatten(clipLine(call.Text()))}
		for _, a := range call.ChildByField("arguments").NamedChildren() {
			if s, ok := plainString(a); ok {
				c.topics = append(c.topics, s)
			}
		}
		all = append(all, c)
		return c
	}
	fn.ChildByField("body").Walk(func(x ts.Node) bool {
		switch x.Kind() {
		case "function_definition", "class_definition", "lambda", "decorated_definition":
			return false
		case "assignment":
			l, r := x.ChildByField("left"), x.ChildByField("right")
			if l.Kind() == "identifier" && r.Kind() == "call" {
				if c := construct(r); c != nil {
					vars[l.Text()] = c
					return false
				}
			}
		case "for_statement":
			switch r := x.ChildByField("right"); r.Kind() {
			case "identifier":
				if c := vars[r.Text()]; c != nil {
					c.used = true
				}
			case "call":
				if c := construct(r); c != nil {
					c.used = true
				}
			}
		case "call":
			cf := x.ChildByField("function")
			if cf.Kind() != "attribute" {
				break
			}
			c := vars[cf.ChildByField("object").Text()]
			if c == nil {
				break
			}
			switch cf.ChildByField("attribute").Text() {
			case "poll", "consume", "getone", "getmany":
				c.used = true
			case "subscribe":
				a := kwArg(x, "topics")
				if args := x.ChildByField("arguments").NamedChildren(); a.IsNull() && len(args) > 0 {
					a = args[0]
				}
				for _, t := range a.NamedChildren() {
					if s, ok := plainString(t); ok {
						c.topics = append(c.topics, s)
					}
				}
			}
		}
		return true
	})
	var d *resolve.Def
	for _, c := range all {
		if !c.used {
			continue
		}
		if d == nil {
			if d = f.defOf(fn); d == nil {
				return
			}
		}
		topics := c.topics
		if len(topics) == 0 {
			topics = []string{c.framework}
		}
		for _, t := range topics {
			f.entry.items = append(f.entry.items, pyEntry{kind: extract.ConsumerKind, framework: c.framework, source: t,
				handler: f.member(d), from: f.rel, start: c.start, end: c.end, sig: c.sig, summary: d.Summary})
		}
	}
}

// resolveEntrypoints adds every file's entry points to its module, once
// all files are parsed and receivers, groups and tasks can be found.
func resolveEntrypoints(ents map[string]entries, mods map[string]*resolve.Module) {
	files := make([]string, 0, len(ents))
	for rel := range ents {
		files = append(files, rel)
	}
	slices.Sort(files)
	objs := map[[2]string]pyObj{}
	aliases := map[[2]string][2]string{}
	mounts := map[[2]string]pyMount{}
	for _, rel := range files {
		e := ents[rel]
		for v, o := range e.objs {
			objs[[2]string{rel, v}] = o
		}
		for v, a := range e.aliases {
			aliases[[2]string{rel, v}] = a
		}
		for _, m := range e.mounts {
			if _, seen := mounts[m.child]; !seen {
				mounts[m.child] = m
			}
		}
	}
	// find follows re-exports (from .celery import app as celery_app) to
	// the object.
	find := func(id [2]string) ([2]string, pyObj, bool) {
		for range 4 {
			if o, ok := objs[id]; ok {
				return id, o, true
			}
			a, ok := aliases[id]
			if !ok {
				break
			}
			id = a
		}
		return id, pyObj{}, false
	}
	// valid: a click group declared under another (@cli.group()) counts
	// only when that one is a click group too.
	var valid func(id [2]string, kind string, depth int) bool
	valid = func(id [2]string, kind string, depth int) bool {
		id, o, ok := find(id)
		if !ok || o.kind != kind || depth > 8 {
			return false
		}
		if m, ok := mounts[id]; ok {
			return valid(m.parent, kind, depth+1)
		}
		return o.parent == ([2]string{}) || valid(o.parent, kind, depth+1)
	}
	pathOf := func(id [2]string) []string {
		var words []string
		for range 8 {
			id2, o, ok := find(id)
			if !ok {
				break
			}
			name, parent := o.name, o.parent
			if m, ok := mounts[id2]; ok {
				parent = m.parent
				if m.name != "" {
					name = m.name
				}
			}
			if name != "" {
				words = append(words, name)
			}
			if parent == ([2]string{}) {
				break
			}
			id = parent
		}
		slices.Reverse(words)
		return words
	}
	accepted := func(e pyEntry) bool {
		if e.need == "" {
			return true
		}
		if e.kind == extract.CommandKind {
			return valid(e.receiver, e.need, 0)
		}
		_, o, ok := find(e.receiver)
		return ok && o.kind == e.need
	}
	// Celery task names, for beat entries.
	type taskRef struct {
		from    string
		handler []string
	}
	tasks := map[string]taskRef{}
	ambiguous := map[string]bool{}
	for _, rel := range files {
		for _, e := range ents[rel].items {
			if e.kind == extract.ConsumerKind && e.framework == "celery" && accepted(e) {
				if old, seen := tasks[e.source]; seen && (old.from != e.from || !slices.Equal(old.handler, e.handler)) {
					ambiguous[e.source] = true
				}
				tasks[e.source] = taskRef{e.from, e.handler}
			}
		}
	}
	for _, rel := range files {
		m := mods[rel]
		if m == nil {
			continue
		}
		keys := map[string]bool{}
		for _, d := range m.Defs {
			keys[d.Key] = true
		}
		for _, e := range ents[rel].items {
			if !accepted(e) {
				continue
			}
			if e.task != "" {
				t, ok := tasks[e.task]
				if !ok || ambiguous[e.task] {
					continue
				}
				e.from, e.handler = t.from, t.handler
			}
			var key, name, qual string
			switch e.kind {
			case extract.CommandKind:
				parent, word := e.receiver, e.source
				if mt, ok := mounts[e.self]; ok {
					parent = mt.parent
					if mt.name != "" {
						word = mt.name
					}
				}
				var words []string
				if parent != ([2]string{}) {
					words = pathOf(parent)
				}
				words = append(words, word)
				if !slices.ContainsFunc(words, func(w string) bool { return !extract.CommandName(w) }) {
					qual = strings.Join(words, " ")
					key, name = rel+"::command:"+qual, word
				}
			default:
				qual, name = e.source, e.handler[len(e.handler)-1]
				key = rel + "::" + e.kind + ":" + e.source + " " + strings.Join(e.handler, ".")
			}
			if key == "" || keys[key] {
				continue
			}
			keys[key] = true
			attrs := map[string]any{"framework": e.framework}
			for k, v := range e.attrs {
				attrs[k] = v
			}
			d := &resolve.Def{Key: key, Kind: e.kind, Name: name, Qualified: qual, StartLine: e.start, EndLine: e.end,
				Signature: e.sig, Summary: e.summary, Attrs: attrs}
			d.AddUse(resolve.Use{From: e.from, Path: e.handler, Line: e.start})
			m.Defs = append(m.Defs, d)
		}
	}
}
