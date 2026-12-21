package java

import (
	"regexp"
	"slices"
	"strings"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract"
	"vouchersecurity.com/codeboard/internal/extract/resolve"
)

// Entry points besides HTTP routes, in Java and Kotlin: code that runs on
// a schedule (extract.ScheduleKind), when a message arrives
// (extract.ConsumerKind) or as a program command (extract.CommandKind).
//
// Annotations and supertypes are recognised by their fully qualified
// name: written out, or bound by the file's imports (an explicit import,
// a Kotlin import alias, or an on-demand import of the package or of
// picocli.CommandLine.*). A same-named annotation from another package,
// or one no import names, is not taken.
//
// Schedules, keyed `<file>::schedule:<spec> <Class.method>`, with the
// spec as written: the cron expression, or "fixedRate=5000",
// "fixedDelay=...", "fixedRateString=PT5M", "fixedDelayString=...":
//
//   - Spring's @Scheduled (org.springframework.scheduling.annotation),
//     framework "spring", and Micronaut's (io.micronaut.scheduling.
//     annotation), framework "micronaut";
//   - Quartz: a class implementing org.quartz.Job (or InterruptableJob),
//     its execute(JobExecutionContext), spec "quartz".
//
// Consumers, keyed `<file>::consumer:<source> <Class.method>`, one per
// topic, queue or destination as written (a ${placeholder} or constant is
// kept as written), or the framework when none is given:
//
//   - Spring Kafka @KafkaListener(topics, topicPattern), "spring-kafka";
//     Spring AMQP @RabbitListener(queues), "spring-rabbit"; Spring JMS
//     @JmsListener(destination), "spring-jms"; Spring Cloud AWS
//     @SqsListener(value, queueNames), "spring-cloud-aws"; Spring Cloud
//     Stream @StreamListener(value, target), "spring-cloud-stream". A
//     class-level @KafkaListener or @RabbitListener applies to its
//     @KafkaHandler or @RabbitHandler methods.
//   - Micronaut: @Topic(value, patterns) methods of an @KafkaListener
//     class (io.micronaut.configuration.kafka.annotation), "micronaut-kafka";
//     @Topic on a @KafkaClient is a producer, not taken.
//   - MicroProfile Reactive Messaging (Quarkus, SmallRye) @Incoming("channel"),
//     "microprofile-messaging".
//   - The Java Operator SDK: a class implementing io.javaoperatorsdk.
//     operator.api.reconciler.Reconciler<T>, its reconcile method, source
//     "java-operator-sdk", Attrs "resource" T.
//
// Commands:
//
//   - picocli: a class annotated @Command(name = "x") (picocli.CommandLine)
//     is keyed `<file>::command:<path>`, where the path is the names of the
//     command and of the commands listing it in subcommands = {...},
//     root first: "tool admin rotate". It references its call() or run()
//     method. A method annotated @Command in a command class is a
//     subcommand that references the method; its name defaults to the
//     method's. A parent contains its subcommands. A command without a
//     name, and commands only reached through one, are left out.
//   - Spring Boot: a class implementing CommandLineRunner or
//     ApplicationRunner (org.springframework.boot) is keyed
//     `<file>::command:<class>`, Name the class's simple name and
//     QualifiedName its fully qualified name, references its run method;
//     an @Bean method returning one references the method, qualified
//     <class>.<method>. Framework "spring-boot". Their qualified names
//     are no program's, so shell command lines do not reach them.
//
// Each node is a member of its handler's class, contained by its file,
// references its handler, and lies on the annotation's line (the
// handler's for supertypes). Test sources are left out.

const (
	springKafkaListener    = "org.springframework.kafka.annotation.KafkaListener"
	springKafkaHandler     = "org.springframework.kafka.annotation.KafkaHandler"
	springRabbitListener   = "org.springframework.amqp.rabbit.annotation.RabbitListener"
	springRabbitHandler    = "org.springframework.amqp.rabbit.annotation.RabbitHandler"
	micronautKafkaListener = "io.micronaut.configuration.kafka.annotation.KafkaListener"
	micronautTopic         = "io.micronaut.configuration.kafka.annotation.Topic"
	picocliCommand         = "picocli.CommandLine.Command"
	springBean             = "org.springframework.context.annotation.Bean"
)

// entrySpec is what an entry-point annotation declares: its kind,
// framework, and the arguments naming its sources, in order of
// preference (schedules read scheduleKeys).
type entrySpec struct {
	kind, framework string
	keys            []string
}

var entryAnnotations = map[string]entrySpec{
	"org.springframework.scheduling.annotation.Scheduled": {extract.ScheduleKind, "spring", nil},
	"io.micronaut.scheduling.annotation.Scheduled":        {extract.ScheduleKind, "micronaut", nil},
	springKafkaListener:                              {extract.ConsumerKind, "spring-kafka", []string{"topics", "topicPattern"}},
	springRabbitListener:                             {extract.ConsumerKind, "spring-rabbit", []string{"queues"}},
	"org.springframework.jms.annotation.JmsListener": {extract.ConsumerKind, "spring-jms", []string{"destination"}},
	"io.awspring.cloud.sqs.annotation.SqsListener":   {extract.ConsumerKind, "spring-cloud-aws", []string{"value", "queueNames"}},
	"io.awspring.cloud.messaging.listener.annotation.SqsListener": {extract.ConsumerKind, "spring-cloud-aws",
		[]string{"value", "queueNames"}},
	"org.springframework.cloud.aws.messaging.listener.annotation.SqsListener": {extract.ConsumerKind, "spring-cloud-aws",
		[]string{"value", "queueNames"}},
	"org.springframework.cloud.stream.annotation.StreamListener": {extract.ConsumerKind, "spring-cloud-stream",
		[]string{"value", "target"}},
	micronautTopic: {extract.ConsumerKind, "micronaut-kafka", []string{"value", "patterns"}},
	"org.eclipse.microprofile.reactive.messaging.Incoming": {extract.ConsumerKind, "microprofile-messaging", []string{"value"}},
}

// scheduleKeys are @Scheduled's trigger arguments; cron's value is the
// spec itself, the others are written name=value.
var scheduleKeys = []string{"cron", "fixedRate", "fixedDelay", "fixedRateString", "fixedDelayString"}

// entryTypes are supertypes whose method a framework runs.
var entryTypes = map[string]struct{ kind, framework, method string }{
	"org.quartz.Job":                                        {extract.ScheduleKind, "quartz", "execute"},
	"org.quartz.InterruptableJob":                           {extract.ScheduleKind, "quartz", "execute"},
	"io.javaoperatorsdk.operator.api.reconciler.Reconciler": {extract.ConsumerKind, "java-operator-sdk", "reconcile"},
	"org.springframework.boot.CommandLineRunner":            {extract.CommandKind, "spring-boot", "run"},
	"org.springframework.boot.ApplicationRunner":            {extract.CommandKind, "spring-boot", "run"},
}

var reconcilerResource = regexp.MustCompile(`\bReconciler\s*<\s*([A-Za-z_][\w.]*)`)

func knownAnnotation(fqn string) bool {
	_, ok := entryAnnotations[fqn]
	switch fqn {
	case springKafkaHandler, springRabbitHandler, micronautKafkaListener, picocliCommand, springBean:
		ok = true
	}
	return ok
}

func knownType(fqn string) bool { _, ok := entryTypes[fqn]; return ok }

// entryState is a file's entry-point bookkeeping.
type entryState struct {
	classAnns map[*resolve.Def][]annotation
	picocli   map[*resolve.Def]*picoCmd
	cmds      []*picoCmd // in declaration order
}

// picoCmd is a picocli command class, or a command method of one.
type picoCmd struct {
	r       *raw
	cls     *resolve.Def
	name    string
	line    int
	subs    []string // subcommand classes as written
	handler *resolve.Def
	methods []*picoCmd
}

// qualify is the fully qualified name a written name ("Scheduled",
// "CommandLine.Command", "org.quartz.Job") has in r, when known says it
// is one the imports make unambiguous; "" otherwise.
func (r *raw) qualify(written string, known func(string) bool) string {
	if written == "" {
		return ""
	}
	segs := strings.Split(written, ".")
	head, rest := segs[0], segs[1:]
	for _, im := range r.imports {
		if im.wildcard || len(im.names) == 0 {
			continue
		}
		local := im.alias
		if local == "" {
			local = im.names[len(im.names)-1]
		}
		if local == head {
			fqn := strings.Join(slices.Concat([]string{im.pkg}, im.names, rest), ".")
			if known(fqn) {
				return fqn
			}
			return ""
		}
	}
	if len(rest) > 0 {
		if known(written) {
			return written
		}
		return ""
	}
	// On-demand imports: a package's (import a.b.*) or a class's members
	// (import picocli.CommandLine.*, recorded as the class).
	found := ""
	for _, im := range r.imports {
		var cand string
		switch {
		case im.wildcard:
			cand = im.pkg + "." + written
		case im.alias == "" && len(im.names) > 0:
			cand = strings.Join(slices.Concat([]string{im.pkg}, im.names, []string{written}), ".")
		default:
			continue
		}
		if known(cand) {
			if found != "" && found != cand {
				return ""
			}
			found = cand
		}
	}
	return found
}

// argValues are an annotation's values for the first of keys it has, as
// written: a string's value, or other expressions' text.
func (a annotation) argValues(keys ...string) ([]string, bool) {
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
			s, ok := a.str(v)
			if !ok {
				s = strings.Trim(strings.Join(strings.Fields(v.Text()), " "), `"`)
			}
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out, true
	}
	return nil, false
}

// entryClass records a class's annotations before its members are read:
// class-level listeners and picocli commands.
func (r *raw) entryClass(d *resolve.Def, anns []annotation) {
	if r.mod.Test {
		return
	}
	for _, a := range anns {
		switch fqn := r.qualify(a.qual, knownAnnotation); fqn {
		case springKafkaListener, springRabbitListener, micronautKafkaListener:
			if r.ep.classAnns == nil {
				r.ep.classAnns = map[*resolve.Def][]annotation{}
			}
			r.ep.classAnns[d] = append(r.ep.classAnns[d], a)
		case picocliCommand:
			names, _ := a.argValues("name")
			c := &picoCmd{r: r, cls: d, line: a.line}
			if len(names) == 1 && extract.CommandName(names[0]) {
				c.name = names[0]
			}
			subs, _ := a.argValues("subcommands")
			for _, s := range subs {
				s = strings.TrimSuffix(strings.TrimSuffix(s, ".class"), "::class")
				c.subs = append(c.subs, strings.ReplaceAll(s, " ", ""))
			}
			if r.ep.picocli == nil {
				r.ep.picocli = map[*resolve.Def]*picoCmd{}
			}
			r.ep.picocli[d] = c
			r.ep.cmds = append(r.ep.cmds, c)
		}
	}
}

// methodEntries records the entry points a method's annotations declare.
func (r *raw) methodEntries(anns []annotation, d *resolve.Def) {
	cls := d.Parent
	if r.mod.Test || cls == nil {
		return
	}
	for _, a := range anns {
		fqn := r.qualify(a.qual, knownAnnotation)
		switch fqn {
		case springKafkaHandler, springRabbitHandler:
			listener := springKafkaListener
			if fqn == springRabbitHandler {
				listener = springRabbitListener
			}
			for _, ca := range r.ep.classAnns[cls] {
				if r.qualify(ca.qual, knownAnnotation) == listener {
					r.consumer(entryAnnotations[listener], ca, d)
				}
			}
			continue
		case picocliCommand:
			if p := r.ep.picocli[cls]; p != nil {
				name := d.Name
				if names, _ := a.argValues("name"); len(names) == 1 {
					name = names[0]
				}
				if extract.CommandName(name) {
					p.methods = append(p.methods, &picoCmd{r: r, cls: cls, name: name, line: a.line, handler: d})
				}
			}
			continue
		case springBean:
			if d.Type != nil {
				if t, ok := entryTypes[r.qualify(strings.Join(d.Type.Path, "."), knownType)]; ok && t.kind == extract.CommandKind {
					r.entry(extract.CommandKind, t.framework, cls.Name+"."+d.Name, cls.Qualified+"."+d.Name, d, a.line, nil)
				}
			}
			continue
		}
		spec, ok := entryAnnotations[fqn]
		if !ok {
			continue
		}
		if fqn == micronautTopic && !r.classHas(cls, micronautKafkaListener) {
			continue // a @KafkaClient's producer
		}
		if spec.kind == extract.ScheduleKind {
			for _, k := range scheduleKeys {
				vs, ok := a.argValues(k)
				if !ok || len(vs) != 1 {
					continue
				}
				s := vs[0]
				if k != "cron" {
					s = k + "=" + s
				}
				r.entry(extract.ScheduleKind, spec.framework, d.Name, s, d, a.line, nil)
				break
			}
			continue
		}
		r.consumer(spec, a, d)
	}
}

func (r *raw) classHas(cls *resolve.Def, fqn string) bool {
	for _, a := range r.ep.classAnns[cls] {
		if r.qualify(a.qual, knownAnnotation) == fqn {
			return true
		}
	}
	return false
}

// consumer records a consumer node per source a's arguments name.
func (r *raw) consumer(spec entrySpec, a annotation, d *resolve.Def) {
	var sources []string
	for _, k := range spec.keys {
		if vs, ok := a.argValues(k); ok && len(vs) > 0 {
			sources = vs
			break
		}
	}
	if len(sources) == 0 {
		sources = []string{spec.framework}
	}
	for _, s := range sources {
		r.entry(extract.ConsumerKind, spec.framework, d.Name, s, d, a.line, nil)
	}
}

// classEntries records the entry points a class's supertypes and picocli
// annotation declare, once its members are known. header is its
// declaration's text before the body.
func (r *raw) classEntries(cls *resolve.Def, header string) {
	if r.mod.Test {
		return
	}
	if p := r.ep.picocli[cls]; p != nil {
		p.handler = r.member(cls, "call", nil)
		if p.handler == nil {
			p.handler = r.member(cls, "run", nil)
		}
	}
	for _, b := range cls.Bases {
		t, ok := entryTypes[r.qualify(strings.Join(b.Path, "."), knownType)]
		if !ok {
			continue
		}
		var pred func(*resolve.Def) bool
		if t.framework == "quartz" {
			pred = func(m *resolve.Def) bool { return strings.Contains(m.Signature, "JobExecutionContext") }
		}
		m := r.member(cls, t.method, pred)
		if m == nil {
			continue
		}
		switch t.kind {
		case extract.ScheduleKind:
			r.entry(t.kind, t.framework, m.Name, t.framework, m, m.StartLine, nil)
		case extract.ConsumerKind:
			var attrs map[string]any
			if x := reconcilerResource.FindStringSubmatch(header); x != nil {
				attrs = map[string]any{"resource": x[1]}
			}
			r.entry(t.kind, t.framework, m.Name, t.framework, m, m.StartLine, attrs)
		case extract.CommandKind:
			r.entry(t.kind, t.framework, cls.Name, cls.Qualified, m, m.StartLine, nil)
		}
	}
}

// member is cls's first method named name that pred accepts.
func (r *raw) member(cls *resolve.Def, name string, pred func(*resolve.Def) bool) *resolve.Def {
	for _, d := range r.mod.Defs {
		if d.Parent == cls && d.Kind == "method" && d.Name == name && (pred == nil || pred(d)) {
			return d
		}
	}
	return nil
}

// entry declares an entry-point node in handler's class that references
// handler. A schedule or consumer is keyed by its spec or source and the
// handler; a command by its qualified name (its path).
func (r *raw) entry(kind, framework, name, qual string, handler *resolve.Def, line int, attrs map[string]any) {
	qual = strings.TrimSpace(qual)
	key := r.mod.Path + "::" + kind + ":" + qual
	if kind != extract.CommandKind {
		h := handler.Qualified
		if r.pkg != "" {
			h = strings.TrimPrefix(h, r.pkg+".")
		}
		key += " " + h
	}
	for _, d := range r.mod.Defs {
		if d.Key == key {
			return
		}
	}
	a := map[string]any{"framework": framework}
	for k, v := range attrs {
		a[k] = v
	}
	d := &resolve.Def{Key: key, Kind: kind, Name: name, Qualified: qual, Signature: qual, StartLine: line, EndLine: line,
		Parent: handler.Parent, Attrs: a}
	d.AddUse(resolve.Use{Path: []string{handler.Name}, Line: line})
	r.mod.Defs = append(r.mod.Defs, d)
}

// cmdEdge is a parent command containing a subcommand.
type cmdEdge struct {
	file, src, dst string
	line           int
}

// picocliCommands declares the picocli command nodes of all files, whose
// paths follow subcommands across files, and returns the edges from
// parent commands to their subcommands.
func picocliCommands(raws []*raw) []cmdEdge {
	byName := map[string]*picoCmd{}
	var all []*picoCmd
	for _, r := range raws {
		for _, c := range r.ep.cmds {
			if _, dup := byName[c.cls.Qualified]; !dup {
				byName[c.cls.Qualified] = c
			}
			all = append(all, c)
		}
	}
	if len(all) == 0 {
		return nil
	}
	parents := map[*picoCmd][]*picoCmd{}
	for _, p := range all {
		for _, s := range p.subs {
			if c := p.resolveSub(s, byName); c != nil && c != p && !slices.Contains(parents[c], p) {
				parents[c] = append(parents[c], p)
			}
		}
	}
	memo := map[*picoCmd][]string{}
	visiting := map[*picoCmd]bool{}
	var paths func(c *picoCmd) []string
	paths = func(c *picoCmd) []string {
		if ps, ok := memo[c]; ok {
			return ps
		}
		if c.name == "" || visiting[c] {
			return nil
		}
		visiting[c] = true
		var out []string
		if len(parents[c]) == 0 {
			out = []string{c.name}
		}
		for _, p := range parents[c] {
			for _, pp := range paths(p) {
				out = append(out, pp+" "+c.name)
			}
		}
		visiting[c] = false
		slices.Sort(out)
		out = slices.Compact(out)
		memo[c] = out
		return out
	}
	key := func(c *picoCmd, path string) string { return c.r.mod.Path + "::" + extract.CommandKind + ":" + path }
	var edges []cmdEdge
	declare := func(c *picoCmd, path string) {
		if c.handler != nil {
			c.r.entry(extract.CommandKind, "picocli", lastWord(path), path, c.handler, c.line, nil)
			return
		}
		k := key(c, path)
		for _, d := range c.r.mod.Defs {
			if d.Key == k {
				return
			}
		}
		c.r.mod.Defs = append(c.r.mod.Defs, &resolve.Def{Key: k, Kind: extract.CommandKind, Name: lastWord(path),
			Qualified: path, Signature: path, StartLine: c.line, EndLine: c.line, Parent: c.cls,
			Attrs: map[string]any{"framework": "picocli"}})
	}
	for _, c := range all {
		for _, path := range paths(c) {
			declare(c, path)
			for _, m := range c.methods {
				declare(m, path+" "+m.name)
				edges = append(edges, cmdEdge{c.r.mod.Path, key(c, path), key(m, path+" "+m.name), m.line})
			}
			for _, p := range parents[c] {
				for _, pp := range paths(p) {
					if pp+" "+c.name == path {
						edges = append(edges, cmdEdge{p.r.mod.Path, key(p, pp), key(c, path), p.line})
					}
				}
			}
		}
	}
	return edges
}

func lastWord(path string) string { return path[strings.LastIndexByte(path, ' ')+1:] }

// resolveSub finds the command class a subcommands entry names: through
// an import, nested in the parent, in the parent's package, fully
// qualified, or through an on-demand import.
func (p *picoCmd) resolveSub(written string, byName map[string]*picoCmd) *picoCmd {
	r := p.r
	segs := strings.Split(written, ".")
	var cands []string
	for _, im := range r.imports {
		if im.wildcard || len(im.names) == 0 {
			continue
		}
		local := im.alias
		if local == "" {
			local = im.names[len(im.names)-1]
		}
		if local == segs[0] {
			cands = append(cands, strings.Join(slices.Concat([]string{im.pkg}, im.names, segs[1:]), "."))
		}
	}
	cands = append(cands, p.cls.Qualified+"."+written)
	if r.pkg != "" {
		cands = append(cands, r.pkg+"."+written)
	}
	cands = append(cands, written)
	for _, im := range r.imports {
		if im.wildcard {
			cands = append(cands, im.pkg+"."+written)
		}
	}
	for _, c := range cands {
		if x := byName[c]; x != nil {
			return x
		}
	}
	return nil
}

// commandEdges adds the edges from parent commands to their subcommands,
// between nodes the resolver kept.
func commandEdges(files []codegraph.File, edges []cmdEdge) []codegraph.File {
	if len(edges) == 0 {
		return files
	}
	idx := map[string]int{}
	keys := map[string]bool{}
	for i, f := range files {
		idx[f.Path] = i
		for _, n := range f.Nodes {
			keys[n.Key] = true
		}
	}
	touched := map[int]bool{}
	for _, e := range edges {
		i, ok := idx[e.file]
		if !ok || !keys[e.src] || !keys[e.dst] || e.src == e.dst {
			continue
		}
		if slices.ContainsFunc(files[i].Edges, func(x codegraph.Edge) bool {
			return x.Src == e.src && x.Dst == e.dst && x.Kind == "contains"
		}) {
			continue
		}
		files[i].Edges = append(files[i].Edges, codegraph.Edge{Src: e.src, Dst: e.dst, Kind: "contains",
			Provenance: codegraph.ProvenanceExtracted, Confidence: 100, Line: e.line})
		touched[i] = true
	}
	for i := range touched {
		slices.SortFunc(files[i].Edges, func(a, b codegraph.Edge) int {
			if x := strings.Compare(a.Src, b.Src); x != 0 {
				return x
			}
			if x := strings.Compare(a.Dst, b.Dst); x != 0 {
				return x
			}
			return strings.Compare(a.Kind, b.Kind)
		})
	}
	return files
}
