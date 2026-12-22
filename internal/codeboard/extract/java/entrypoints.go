package java

import (
	"bytes"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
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
// Specs and sources that name constants are resolved across the
// repository (deferredEntries): a static final String or integer field
// (of the class, its supertypes or enclosing classes, a class of the
// package, an imported class, a static import), a Kotlin const val (an
// object's, a companion's, a top-level one), string templates and
// concatenations of these, and Spring Cloud Stream's Sink.INPUT,
// Source.OUTPUT and Processor.INPUT/OUTPUT. ${placeholders} and names
// that do not resolve are kept as written.
//
// Schedules, keyed `<file>::schedule:<spec> <Class.method>`: the cron
// expression, or "fixedRate=5000", "fixedDelay=...",
// "fixedRateString=PT5M", "fixedDelayString=...":
//
//   - Spring's @Scheduled (org.springframework.scheduling.annotation),
//     framework "spring", and Micronaut's (io.micronaut.scheduling.
//     annotation), framework "micronaut";
//   - Quartz: a class implementing org.quartz.Job (or InterruptableJob),
//     its execute(JobExecutionContext), spec "quartz";
//   - Spring Cloud Stream Supplier beans, spec "poller" (streamBeans).
//
// Consumers, keyed `<file>::consumer:<source> <Class.method>`, one per
// topic, queue or destination, or the framework when none is given:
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
//   - AWS Lambda: a class implementing com.amazonaws.services.lambda.
//     runtime.RequestHandler<E, R> or RequestStreamHandler, its
//     handleRequest method, source "aws-lambda", Attrs "event" E's simple
//     name when E is from the ...lambda.runtime.events library.
//   - Spring Cloud Stream Consumer and Function beans, source the
//     binding's destination or name (streamBeans).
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
	"org.quartz.Job":                                             {extract.ScheduleKind, "quartz", "execute"},
	"org.quartz.InterruptableJob":                                {extract.ScheduleKind, "quartz", "execute"},
	"io.javaoperatorsdk.operator.api.reconciler.Reconciler":      {extract.ConsumerKind, "java-operator-sdk", "reconcile"},
	"org.springframework.boot.CommandLineRunner":                 {extract.CommandKind, "spring-boot", "run"},
	"org.springframework.boot.ApplicationRunner":                 {extract.CommandKind, "spring-boot", "run"},
	lambdaRequestHandler:                                         {extract.ConsumerKind, "aws-lambda", "handleRequest"},
	"com.amazonaws.services.lambda.runtime.RequestStreamHandler": {extract.ConsumerKind, "aws-lambda", "handleRequest"},
}

const (
	lambdaRequestHandler = "com.amazonaws.services.lambda.runtime.RequestHandler"
	lambdaEvents         = "com.amazonaws.services.lambda.runtime.events."
)

var (
	reconcilerResource = regexp.MustCompile(`\bReconciler\s*<\s*([A-Za-z_][\w.]*)`)
	lambdaEvent        = regexp.MustCompile(`\bRequestHandler\s*<\s*([A-Za-z_][\w.]*)`)
)

// beanHosts are the stereotypes whose @Bean methods Spring registers.
var beanHosts = map[string]bool{
	"org.springframework.context.annotation.Configuration":         true,
	"org.springframework.boot.autoconfigure.SpringBootApplication": true,
	"org.springframework.boot.SpringBootConfiguration":             true,
	"org.springframework.stereotype.Component":                     true,
	"org.springframework.stereotype.Service":                       true,
}

// functionalTypes are the java.util.function interfaces Spring Cloud
// Stream binds a bean of: a consumer of its input binding, or a supplier
// it polls.
var functionalTypes = map[string]string{
	"java.util.function.Consumer": extract.ConsumerKind,
	"java.util.function.Function": extract.ConsumerKind,
	"java.util.function.Supplier": extract.ScheduleKind,
}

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
	// pending are schedules and consumers whose spec or sources may name
	// constants of other files; deferredEntries declares them.
	pending []pendingEntry
	// consts are the file's constants: static final fields, Kotlin const
	// vals.
	consts []constDef
	// hosts are the classes whose @Bean methods Spring registers; beans
	// are their functional beans, and lambdas the Kotlin functions
	// returning a function type, by the kind of bean they would be.
	hosts   map[*resolve.Def]bool
	beans   []streamBean
	lambdas map[*resolve.Def]string
}

// pendingEntry is a schedule or consumer to declare once constants are
// known: one node per source that evaluates to a non-empty value, or
// the framework when none does (consumers only). prefix precedes a
// schedule's value ("fixedRate=").
type pendingEntry struct {
	spec    entrySpec
	prefix  string
	srcs    []constExpr
	handler *resolve.Def
	line    int
}

// constExpr is an annotation argument or a constant's initialiser:
// literals and names of constants, concatenated. When ok is false (any
// other expression) or a name does not resolve, its value is text, as
// written.
type constExpr struct {
	text  string
	parts []constPart
	ok    bool
}

// constPart is a literal, or a constant's name as written (ref).
type constPart struct {
	lit string
	ref []string
}

// constDef is a constant and its initialiser.
type constDef struct {
	d    *resolve.Def
	expr constExpr
}

// streamBean is an @Bean method returning a Consumer, Function or
// Supplier, which Spring Cloud Stream binds when it is on the classpath.
type streamBean struct {
	d    *resolve.Def
	kind string
	line int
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

// argExprs are an annotation's values for the first of keys it has, as
// constant expressions; empty literals are dropped.
func (r *raw) argExprs(a annotation, keys ...string) ([]constExpr, bool) {
	for _, k := range keys {
		vs, ok := a.pairs[k]
		if k == "value" && !ok && a.value != nil {
			vs, ok = a.value, true
		}
		if !ok {
			continue
		}
		var out []constExpr
		for _, v := range vs {
			e := r.constExprOf(v)
			if e.ok && len(e.parts) == 1 && e.parts[0].ref == nil && strings.TrimSpace(e.parts[0].lit) == "" {
				continue
			}
			if !e.ok {
				if s, ok := a.str(v); ok {
					e = constExpr{text: s, parts: []constPart{{lit: s}}, ok: true}
				}
			}
			if strings.TrimSpace(e.text) != "" {
				out = append(out, e)
			}
		}
		return out, true
	}
	return nil, false
}

// constExprOf parses v in r's language.
func (r *raw) constExprOf(v ts.Node) constExpr {
	e := constExpr{text: strings.Trim(strings.Join(strings.Fields(v.Text()), " "), `"`)}
	if r.mod.Language == "kotlin" {
		e.parts, e.ok = ktConstParts(v)
	} else {
		e.parts, e.ok = javaConstParts(v)
	}
	if e.ok && len(e.parts) == 1 && e.parts[0].ref == nil {
		e.text = e.parts[0].lit
	}
	return e
}

// javaConstParts are a Java constant expression's parts: string and
// integer literals, names, qualified names, + and parentheses.
func javaConstParts(n ts.Node) ([]constPart, bool) {
	switch n.Kind() {
	case "string_literal":
		s, ok := javaString(n)
		return []constPart{{lit: s}}, ok
	case "decimal_integer_literal":
		return []constPart{{lit: strings.TrimRight(strings.ReplaceAll(n.Text(), "_", ""), "lL")}}, true
	case "binary_expression":
		if n.ChildByField("operator").Text() != "+" {
			return nil, false
		}
		l, ok1 := javaConstParts(n.ChildByField("left"))
		r, ok2 := javaConstParts(n.ChildByField("right"))
		return append(l, r...), ok1 && ok2
	case "parenthesized_expression":
		if kids := n.NamedChildren(); len(kids) == 1 {
			return javaConstParts(kids[0])
		}
	case "identifier", "field_access", "scoped_identifier":
		if p := javaDotted(n); p != nil {
			return []constPart{{ref: p}}, true
		}
	}
	return nil, false
}

// javaDotted is a (qualified) name's segments, nil for other expressions.
func javaDotted(n ts.Node) []string {
	switch n.Kind() {
	case "identifier":
		return []string{n.Text()}
	case "scoped_identifier":
		return scoped(n)
	case "field_access":
		if base := javaDotted(n.ChildByField("object")); base != nil {
			return append(base, n.ChildByField("field").Text())
		}
	}
	return nil
}

// ktConstParts are a Kotlin constant expression's parts: string
// templates of constants ("$PREFIX.x", "${A.B}"), integer literals,
// names, qualified names, + and parentheses.
func ktConstParts(n ts.Node) ([]constPart, bool) {
	switch n.Kind() {
	case "string_literal":
		if strings.HasPrefix(n.Text(), `"""`) {
			return nil, false
		}
		var out []constPart
		for _, c := range n.NamedChildren() {
			switch c.Kind() {
			case "string_content":
				out = append(out, constPart{lit: ktUnescape(c.Text())})
			case "interpolated_identifier":
				out = append(out, constPart{ref: []string{ktName(c)}})
			case "interpolated_expression":
				kids := c.NamedChildren()
				if len(kids) != 1 {
					return nil, false
				}
				p, ok := ktConstParts(kids[0])
				if !ok {
					return nil, false
				}
				out = append(out, p...)
			case "interpolation_identifier_start", "interpolation_expression_start", "interpolation_expression_end":
			default:
				return nil, false
			}
		}
		if len(out) == 0 {
			out = []constPart{{}}
		}
		return out, true
	case "integer_literal", "long_literal":
		return []constPart{{lit: strings.TrimRight(strings.ReplaceAll(n.Text(), "_", ""), "lL")}}, true
	case "additive_expression":
		kids := n.NamedChildren()
		if len(kids) != 2 || !strings.Contains(n.Text()[kids[0].EndByte()-n.StartByte():kids[1].StartByte()-n.StartByte()], "+") {
			return nil, false
		}
		l, ok1 := ktConstParts(kids[0])
		r, ok2 := ktConstParts(kids[1])
		return append(l, r...), ok1 && ok2
	case "parenthesized_expression":
		if kids := n.NamedChildren(); len(kids) == 1 {
			return ktConstParts(kids[0])
		}
	case "simple_identifier", "navigation_expression":
		if p := ktDotted(n); p != nil {
			return []constPart{{ref: p}}, true
		}
	}
	return nil, false
}

// ktUnescape resolves a Kotlin string's escapes of $, quotes and
// backslashes ("\${app.topic}" is the placeholder ${app.topic}).
func ktUnescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	return strings.NewReplacer(`\$`, "$", `\"`, `"`, `\'`, "'", `\\`, `\`).Replace(s)
}

// constant records d, a static final field (typ its declared type) or a
// Kotlin const val (typ ""), when its initialiser is a constant
// expression of a string or integer type.
func (r *raw) constant(d *resolve.Def, typ string, init ts.Node) {
	if init.IsNull() || d == nil {
		return
	}
	switch strings.Join(strings.Fields(typ), "") {
	case "", "String", "java.lang.String", "int", "long", "short", "Integer", "Long":
	default:
		return
	}
	if e := r.constExprOf(init); e.ok {
		r.ep.consts = append(r.ep.consts, constDef{d: d, expr: e})
	}
}

// lambdaResult records what kind of Spring Cloud Stream bean a Kotlin
// function returning a function type would be: (T) -> R and (T) -> Unit
// consume, () -> T is polled.
func (r *raw) lambdaResult(d *resolve.Def, result ts.Node) {
	if result.Kind() != "function_type" || d == nil {
		return
	}
	params := result.ChildOfKind("function_type_parameters")
	if params.IsNull() || !result.ChildByField("receiver").IsNull() {
		return
	}
	kind := extract.ConsumerKind
	if len(params.NamedChildren()) == 0 {
		ret := result.NamedChildren()[len(result.NamedChildren())-1]
		if strings.TrimSpace(ret.Text()) == "Unit" {
			return
		}
		kind = extract.ScheduleKind
	}
	if r.ep.lambdas == nil {
		r.ep.lambdas = map[*resolve.Def]string{}
	}
	r.ep.lambdas[d] = kind
}

// entryClass records a class's annotations before its members are read:
// class-level listeners and picocli commands.
func (r *raw) entryClass(d *resolve.Def, anns []annotation) {
	if r.mod.Test {
		return
	}
	for _, a := range anns {
		if r.qualify(a.qual, func(s string) bool { return beanHosts[s] }) != "" {
			if r.ep.hosts == nil {
				r.ep.hosts = map[*resolve.Def]bool{}
			}
			r.ep.hosts[d] = true
		}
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
			kind := r.ep.lambdas[d]
			if d.Type != nil {
				written := strings.Join(d.Type.Path, ".")
				if t, ok := entryTypes[r.qualify(written, knownType)]; ok && t.kind == extract.CommandKind {
					r.entry(extract.CommandKind, t.framework, cls.Name+"."+d.Name, cls.Qualified+"."+d.Name, d, a.line, nil)
				}
				kind = functionalTypes[r.qualify(written, func(s string) bool { return functionalTypes[s] != "" })]
			}
			if kind != "" && r.ep.hosts[cls] {
				r.ep.beans = append(r.ep.beans, streamBean{d: d, kind: kind, line: a.line})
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
				xs, ok := r.argExprs(a, k)
				if !ok || len(xs) != 1 {
					continue
				}
				prefix := ""
				if k != "cron" {
					prefix = k + "="
				}
				r.ep.pending = append(r.ep.pending, pendingEntry{spec: spec, prefix: prefix, srcs: xs, handler: d, line: a.line})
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

// consumer records a consumer node per source a's arguments name, once
// constants are known.
func (r *raw) consumer(spec entrySpec, a annotation, d *resolve.Def) {
	var sources []constExpr
	for _, k := range spec.keys {
		if xs, ok := r.argExprs(a, k); ok && len(xs) > 0 {
			sources = xs
			break
		}
	}
	r.ep.pending = append(r.ep.pending, pendingEntry{spec: spec, srcs: sources, handler: d, line: a.line})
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
			switch t.framework {
			case "java-operator-sdk":
				if x := reconcilerResource.FindStringSubmatch(header); x != nil {
					attrs = map[string]any{"resource": x[1]}
				}
			case "aws-lambda":
				if x := lambdaEvent.FindStringSubmatch(header); x != nil {
					if ev := r.qualify(x[1], func(s string) bool {
						return strings.HasPrefix(s, lambdaEvents) && !strings.Contains(s[len(lambdaEvents):], ".")
					}); ev != "" {
						attrs = map[string]any{"event": ev[len(lambdaEvents):]}
					}
				}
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

// streamConstants are Spring Cloud Stream's own binding names, the
// library constants @StreamListener and @Input name.
var streamConstants = map[string]string{
	"org.springframework.cloud.stream.messaging.Sink.INPUT":       "input",
	"org.springframework.cloud.stream.messaging.Source.OUTPUT":    "output",
	"org.springframework.cloud.stream.messaging.Processor.INPUT":  "input",
	"org.springframework.cloud.stream.messaging.Processor.OUTPUT": "output",
}

// deferredEntries declares the schedules and consumers of all files,
// whose specs and sources may name constants anywhere in the
// repository, and Spring Cloud Stream's functional beans.
func deferredEntries(raws []*raw, fsys fs.FS, opts extract.Options) {
	x := newConstIndex(raws)
	for _, r := range raws {
		for _, p := range r.ep.pending {
			var srcs []string
			for _, e := range p.srcs {
				if s := strings.TrimSpace(x.eval(r, p.handler.Parent, e)); s != "" {
					srcs = append(srcs, s)
				}
			}
			if p.spec.kind == extract.ScheduleKind {
				for _, s := range srcs {
					r.entry(extract.ScheduleKind, p.spec.framework, p.handler.Name, p.prefix+s, p.handler, p.line, nil)
				}
				continue
			}
			if len(srcs) == 0 {
				srcs = []string{p.spec.framework}
			}
			for _, s := range srcs {
				r.entry(extract.ConsumerKind, p.spec.framework, p.handler.Name, s, p.handler, p.line, nil)
			}
		}
	}
	streamBeans(raws, fsys, opts)
}

// constIndex finds the constants and classes of all files by qualified
// name.
type constIndex struct {
	consts   map[string]constAt
	classes  map[string]classAt
	visiting map[string]bool
}

type constAt struct {
	r *raw
	c constDef
}

type classAt struct {
	r *raw
	d *resolve.Def
}

func newConstIndex(raws []*raw) *constIndex {
	x := &constIndex{consts: map[string]constAt{}, classes: map[string]classAt{}, visiting: map[string]bool{}}
	for _, r := range raws {
		for _, c := range r.ep.consts {
			if _, dup := x.consts[c.d.Qualified]; !dup {
				x.consts[c.d.Qualified] = constAt{r, c}
			}
		}
		for _, d := range r.mod.Defs {
			switch d.Kind {
			case "class", "interface", "enum", "record":
				if _, dup := x.classes[d.Qualified]; !dup {
					x.classes[d.Qualified] = classAt{r, d}
				}
			}
		}
	}
	return x
}

// eval is e's value in r, within class cls: its text when a part is
// not a literal or a constant the index resolves.
func (x *constIndex) eval(r *raw, cls *resolve.Def, e constExpr) string {
	if v, ok := x.value(r, cls, e); ok {
		return v
	}
	return e.text
}

func (x *constIndex) value(r *raw, cls *resolve.Def, e constExpr) (string, bool) {
	if !e.ok {
		return "", false
	}
	var b strings.Builder
	for _, p := range e.parts {
		if p.ref == nil {
			b.WriteString(p.lit)
			continue
		}
		v, ok := x.lookup(r, cls, p.ref)
		if !ok {
			return "", false
		}
		b.WriteString(v)
	}
	return b.String(), true
}

// constant is the value of the constant qualified name q.
func (x *constIndex) constant(q string) (string, bool) {
	if v, ok := streamConstants[q]; ok {
		return v, true
	}
	c, ok := x.consts[q]
	if !ok || x.visiting[q] {
		return "", false
	}
	x.visiting[q] = true
	defer delete(x.visiting, q)
	return x.value(c.r, c.c.d.Parent, c.c.expr)
}

// lookup resolves a constant's name as written in r within cls. A bare
// name is a field of cls, its supertypes or its enclosing classes, a
// static (or Kotlin) import, or a Kotlin top-level constant of the
// package or an imported one. A qualified name is a field of the class
// its prefix names.
func (x *constIndex) lookup(r *raw, cls *resolve.Def, path []string) (string, bool) {
	name := path[len(path)-1]
	if len(path) > 1 {
		typ := path[:len(path)-1]
		if len(typ) > 1 && typ[len(typ)-1] == "Companion" {
			typ = typ[:len(typ)-1]
		}
		if t, ok := x.typeOf(r, cls, typ); ok {
			return x.field(t, name, map[string]bool{})
		}
		return "", false
	}
	for c := cls; c != nil; c = c.Parent {
		if v, ok := x.field(c.Qualified, name, map[string]bool{}); ok {
			return v, true
		}
	}
	for _, im := range r.imports {
		if im.wildcard || len(im.names) == 0 {
			continue
		}
		local := im.alias
		if local == "" {
			local = im.names[len(im.names)-1]
		}
		if local == name {
			if v, ok := x.constant(strings.Join(slices.Concat([]string{im.pkg}, im.names), ".")); ok {
				return v, true
			}
		}
	}
	for _, im := range r.imports {
		if im.members {
			if v, ok := x.field(strings.Join(slices.Concat([]string{im.pkg}, im.names), "."), name, map[string]bool{}); ok {
				return v, true
			}
		}
	}
	top := name
	if r.pkg != "" {
		top = r.pkg + "." + name
	}
	if v, ok := x.constant(top); ok {
		return v, true
	}
	for _, im := range r.imports {
		if im.wildcard {
			if v, ok := x.constant(im.pkg + "." + name); ok {
				return v, true
			}
		}
	}
	return "", false
}

// field is the value of class cls's constant name, declared there or in
// a supertype.
func (x *constIndex) field(cls, name string, seen map[string]bool) (string, bool) {
	if v, ok := x.constant(cls + "." + name); ok {
		return v, true
	}
	c, ok := x.classes[cls]
	if !ok || seen[cls] {
		return "", false
	}
	seen[cls] = true
	for _, b := range c.d.Bases {
		if t, ok := x.typeOf(c.r, c.d.Parent, b.Path); ok {
			if v, ok := x.field(t, name, seen); ok {
				return v, true
			}
		}
	}
	return "", false
}

// typeOf is the qualified name of the class a type name written in r
// within cls names: a nested class of cls or its enclosing classes, an
// imported class (or one nested in it), a class of the package, a fully
// qualified name, or a class of a package imported on demand. An
// import naming a class outside the repository is taken too, so that a
// same-named class elsewhere does not shadow it.
func (x *constIndex) typeOf(r *raw, cls *resolve.Def, typ []string) (string, bool) {
	written := strings.Join(typ, ".")
	known := func(q string) bool {
		if _, ok := x.classes[q]; ok {
			return true
		}
		for k := range streamConstants {
			if strings.HasPrefix(k, q+".") && !strings.Contains(k[len(q)+1:], ".") {
				return true
			}
		}
		return false
	}
	for c := cls; c != nil; c = c.Parent {
		if q := c.Qualified + "." + written; known(q) {
			return q, true
		}
	}
	for _, im := range r.imports {
		if im.wildcard || len(im.names) == 0 {
			continue
		}
		local := im.alias
		if local == "" {
			local = im.names[len(im.names)-1]
		}
		if local == typ[0] {
			return strings.Join(slices.Concat([]string{im.pkg}, im.names, typ[1:]), "."), true
		}
	}
	for _, im := range r.imports {
		if im.members {
			if q := strings.Join(slices.Concat([]string{im.pkg}, im.names, typ), "."); known(q) {
				return q, true
			}
		}
	}
	if r.pkg != "" {
		if q := r.pkg + "." + written; known(q) {
			return q, true
		}
	}
	if known(written) {
		return written, true
	}
	for _, im := range r.imports {
		if im.wildcard {
			if q := im.pkg + "." + written; known(q) {
				return q, true
			}
		}
	}
	return "", false
}

// Spring Cloud Stream's functional beans: an @Bean method of a
// @Configuration, @SpringBootApplication or @Component (@Service) class
// returning java.util.function.Consumer or Function (Kotlin (T) -> R)
// consumes its input binding <bean>-in-0; one returning Supplier (Kotlin
// () -> T) is polled, a schedule with spec "poller", binding
// <bean>-out-0. They count only in a build module (the directory of the
// nearest pom.xml, build.gradle or build.gradle.kts) whose build file,
// or an enclosing one, depends on spring-cloud-stream (or a
// spring-cloud-starter-stream-*), or one of whose files imports
// org.springframework.cloud.stream. The module's application*.yml,
// .yaml and .properties (outside test sources) give a binding's
// destination (spring.cloud.stream.bindings.<binding>.destination, one
// consumer per comma-separated destination), a binding's new name
// (spring.cloud.stream.function.bindings.<binding>), and which beans are
// bound when spring.cloud.function.definition lists them. A profile's
// value counts when the default configuration has none and every
// profile agrees. Without a destination the source is the binding name.
func streamBeans(raws []*raw, fsys fs.FS, opts extract.Options) {
	var beans []*raw
	for _, r := range raws {
		if len(r.ep.beans) > 0 && !r.mod.Test {
			beans = append(beans, r)
		}
	}
	if len(beans) == 0 {
		return
	}
	var builds, configs []string
	_ = extract.WalkFiles(fsys, opts, func(name string) bool {
		switch name {
		case "pom.xml", "build.gradle", "build.gradle.kts":
			return true
		}
		return springConfigFile(name)
	}, func(rel string) error {
		if springConfigFile(path.Base(rel)) {
			if !isTest(rel) {
				configs = append(configs, rel)
			}
		} else {
			builds = append(builds, rel)
		}
		return nil
	})
	modules := map[string]bool{}
	depends := map[string]bool{}
	for _, b := range builds {
		dir := path.Dir(b)
		modules[dir] = true
		if src, err := fs.ReadFile(fsys, b); err == nil && dependsOnStream(string(src)) {
			depends[dir] = true
		}
	}
	moduleOf := func(rel string) string {
		for d := path.Dir(rel); ; d = path.Dir(d) {
			if modules[d] || d == "." || d == "/" {
				return d
			}
		}
	}
	enabled := map[string]bool{}
	for _, r := range raws {
		for _, im := range r.imports {
			if im.pkg == "org.springframework.cloud.stream" || strings.HasPrefix(im.pkg, "org.springframework.cloud.stream.") {
				enabled[moduleOf(r.mod.Path)] = true
			}
		}
	}
	on := func(mod string) bool {
		if enabled[mod] {
			return true
		}
		for d := mod; ; d = path.Dir(d) {
			if depends[d] {
				return true
			}
			if d == "." || d == "/" {
				return false
			}
		}
	}
	conf := map[string]*springConfig{}
	for _, c := range configs {
		mod := moduleOf(c)
		if conf[mod] == nil {
			conf[mod] = &springConfig{defaults: map[string][]string{}, profiles: map[string][]string{}}
		}
		if src, err := fs.ReadFile(fsys, c); err == nil {
			conf[mod].read(path.Base(c), src)
		}
	}
	for _, r := range beans {
		mod := moduleOf(r.mod.Path)
		if !on(mod) {
			continue
		}
		cfg := conf[mod]
		if cfg == nil {
			cfg = &springConfig{}
		}
		var defined []string
		if def := cfg.get("spring.cloud.function.definition"); def != "" {
			defined = strings.FieldsFunc(def, func(c rune) bool { return c == ';' || c == '|' || c == ',' || c == ' ' })
		}
		for _, b := range r.ep.beans {
			if defined != nil && !slices.Contains(defined, b.d.Name) {
				continue
			}
			suffix := "-in-0"
			if b.kind == extract.ScheduleKind {
				suffix = "-out-0"
			}
			binding := b.d.Name + suffix
			if alias := cfg.get("spring.cloud.stream.function.bindings." + binding); alias != "" {
				binding = alias
			}
			var dests []string
			for _, s := range strings.Split(cfg.get("spring.cloud.stream.bindings."+binding+".destination"), ",") {
				if s = strings.TrimSpace(s); s != "" {
					dests = append(dests, s)
				}
			}
			if b.kind == extract.ScheduleKind {
				attrs := map[string]any{"binding": binding}
				if len(dests) > 0 {
					attrs["destination"] = strings.Join(dests, ",")
				}
				r.entry(extract.ScheduleKind, "spring-cloud-stream", b.d.Name, "poller", b.d, b.line, attrs)
				continue
			}
			if len(dests) == 0 {
				dests = []string{binding}
			}
			for _, s := range dests {
				r.entry(extract.ConsumerKind, "spring-cloud-stream", b.d.Name, s, b.d, b.line, map[string]any{"binding": binding})
			}
		}
	}
}

// springConfigFile reports whether name is a Spring Boot configuration
// file: application.yml, application-<profile>.properties, and so on.
func springConfigFile(name string) bool {
	ext := path.Ext(name)
	switch ext {
	case ".yml", ".yaml", ".properties":
	default:
		return false
	}
	base := strings.TrimSuffix(name, ext)
	return base == "application" || strings.HasPrefix(base, "application-")
}

var streamArtifact = regexp.MustCompile(`spring-cloud-(?:starter-)?stream[\w.-]*`)

// dependsOnStream reports whether a build file names a Spring Cloud
// Stream artifact other than its BOM.
func dependsOnStream(src string) bool {
	for _, m := range streamArtifact.FindAllString(src, -1) {
		if !strings.HasSuffix(m, "-dependencies") {
			return true
		}
	}
	return false
}

// springConfig is a module's configuration values by dotted key: the
// default documents' and the profiles'.
type springConfig struct {
	defaults, profiles map[string][]string
}

// get is key's value: the default configuration's when it has exactly
// one, else the profiles' when they agree on one; "" otherwise.
func (c *springConfig) get(key string) string {
	for _, m := range []map[string][]string{c.defaults, c.profiles} {
		vs := slices.Compact(slices.Sorted(slices.Values(m[key])))
		switch len(vs) {
		case 0:
			continue
		case 1:
			return vs[0]
		}
		return ""
	}
	return ""
}

func (c *springConfig) read(name string, src []byte) {
	profile := strings.HasPrefix(name, "application-")
	add := func(vals map[string]string, prof bool) {
		m := c.defaults
		if prof {
			m = c.profiles
		}
		for k, v := range vals {
			m[k] = append(m[k], v)
		}
	}
	if path.Ext(name) == ".properties" {
		vals := map[string]string{}
		for _, line := range strings.Split(string(src), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || line[0] == '#' || line[0] == '!' {
				continue
			}
			i := strings.IndexAny(line, "=:")
			if i < 0 {
				continue
			}
			vals[strings.TrimSpace(line[:i])] = strings.TrimSpace(line[i+1:])
		}
		add(vals, profile)
		return
	}
	dec := yaml.NewDecoder(bytes.NewReader(src))
	for {
		var doc yaml.Node
		if err := dec.Decode(&doc); err != nil {
			return
		}
		vals := map[string]string{}
		flattenYAML(&doc, "", vals)
		_, p1 := vals["spring.config.activate.on-profile"]
		_, p2 := vals["spring.profiles"]
		add(vals, profile || p1 || p2)
	}
}

// flattenYAML records a document's scalar values by dotted key.
func flattenYAML(n *yaml.Node, prefix string, out map[string]string) {
	switch n.Kind {
	case yaml.DocumentNode:
		for _, c := range n.Content {
			flattenYAML(c, prefix, out)
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i].Value
			if prefix != "" {
				k = prefix + "." + k
			}
			flattenYAML(n.Content[i+1], k, out)
		}
	case yaml.ScalarNode:
		if prefix != "" {
			out[prefix] = n.Value
		}
	}
}
