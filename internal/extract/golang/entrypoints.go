package golang

import (
	"go/ast"
	"go/types"
	"maps"
	"strconv"
	"strings"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract"
)

// Entry points besides routes (extract.ScheduleKind, extract.ConsumerKind):
// code that runs on a schedule or when a message arrives. Frameworks are
// recognised by the file's imports, since their types are unknown to the
// extractor (empty packages), and by the shape of the call:
//
//   - robfig/cron: AddFunc(spec, f) and AddJob(spec, job), whose job's
//     Run method runs; go-co-op/gocron: s.Every(...)...Do(f) (v1) and
//     s.NewJob(gocron.CronJob(spec, ...), gocron.NewTask(f, ...)) (v2).
//     These are schedules, qualified by the spec as written.
//   - NATS: Subscribe(subject, h) and QueueSubscribe(subject, queue, h).
//   - Watermill: AddHandler(name, topic, sub, pubTopic, pub, h),
//     AddNoPublisherHandler and AddConsumerHandler(name, topic, sub, h).
//   - asynq: HandleFunc(type, h) and Handle(type, h) on a mux.
//   - Google Pub/Sub: Receive(ctx, h), with the subscription's name when
//     the receiver is Subscription("name").
//   - client-go informers: cache.ResourceEventHandlerFuncs{AddFunc: f,
//     UpdateFunc: g, DeleteFunc: h}.
//   - Loops that pull messages themselves: a function calling
//     ReadMessage or FetchMessage (segmentio/kafka-go, confluent-kafka-go),
//     ReceiveMessage (AWS SQS) or Consume (RabbitMQ's amqp) is the
//     consumer's handler, with the topic or queue when a literal names it
//     there (kafka.ReaderConfig{Topic: "t"}, SubscribeTopics([]string{"t"},
//     ...), Consume("queue", ...)).
//   - Methods the framework calls: sarama's ConsumeClaim(session, claim)
//     and controller-runtime's Reconcile(ctx, req).
//   - urfave/cli commands, &cli.Command{Name: "x", Action: f}: command
//     nodes (extract.CommandKind) keyed "<package>::command:<name>", as
//     cobra's are (cobra.go) but named alone, since the literal does not
//     say which program or parent command holds them.
//
// Each node is keyed "<package>::schedule:<spec> <handler>" or
// "<package>::consumer:<source> <handler>", contained by its file,
// referenced by the function that registers it, and references what it
// runs. Test files are left out.

// entryFrameworks maps import path prefixes to framework names.
var entryFrameworks = []struct{ prefix, name string }{
	{"github.com/robfig/cron", "cron"},
	{"gopkg.in/robfig/cron", "cron"},
	{"github.com/go-co-op/gocron", "gocron"},
	{"github.com/nats-io/nats.go", "nats"},
	{"github.com/IBM/sarama", "sarama"},
	{"github.com/Shopify/sarama", "sarama"},
	{"github.com/segmentio/kafka-go", "kafka-go"},
	{"github.com/confluentinc/confluent-kafka-go", "confluent-kafka"},
	{"github.com/rabbitmq/amqp091-go", "amqp"},
	{"github.com/streadway/amqp", "amqp"},
	{"cloud.google.com/go/pubsub", "pubsub"},
	{"github.com/aws/aws-sdk-go-v2/service/sqs", "sqs"},
	{"github.com/aws/aws-sdk-go/service/sqs", "sqs"},
	{"github.com/ThreeDotsLabs/watermill", "watermill"},
	{"github.com/hibiken/asynq", "asynq"},
	{"sigs.k8s.io/controller-runtime", "controller-runtime"},
	{"k8s.io/client-go/tools/cache", "informer"},
	{"github.com/urfave/cli", "urfave-cli"},
}

// fileFrameworks are the entry frameworks f imports.
func fileFrameworks(f *ast.File) map[string]bool {
	var out map[string]bool
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		for _, fw := range entryFrameworks {
			if p == fw.prefix || strings.HasPrefix(p, fw.prefix+"/") {
				if out == nil {
					out = map[string]bool{}
				}
				out[fw.name] = true
			}
		}
	}
	return out
}

type entryWalk struct {
	e     *emitter
	u     *unit
	rel   string
	owner string // the function declaring or registering the entry point
	attrs map[string]any
	fw    map[string]bool
	// lits number the function's literals in source order, as the Go
	// compiler names them (Start.func1), so a key does not change when
	// lines move.
	lits map[*ast.FuncLit]int
	name string
}

// emitEntries records the entry points function d registers, or is.
func (e *emitter) emitEntries(u *unit, rel string, f *ast.File, d *ast.FuncDecl, key string, attrs map[string]any) {
	if strings.HasSuffix(rel, "_test.go") {
		return
	}
	fw := fileFrameworks(f)
	if len(fw) == 0 {
		return
	}
	w := &entryWalk{e: e, u: u, rel: rel, owner: key, attrs: attrs, fw: fw, lits: map[*ast.FuncLit]int{},
		name: strings.TrimPrefix(receiverName(d)+"."+d.Name.Name, ".")}
	ast.Inspect(d.Body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok {
			w.lits[lit] = len(w.lits) + 1
		}
		return true
	})
	line := e.line(d.Pos())
	if d.Recv != nil {
		params, results := d.Type.Params.NumFields(), d.Type.Results.NumFields()
		switch {
		case d.Name.Name == "ConsumeClaim" && fw["sarama"] && params == 2:
			w.node(extract.ConsumerKind, "sarama", "kafka", receiverName(d)+".ConsumeClaim", line, line, "", nil, key)
			return
		case d.Name.Name == "Reconcile" && fw["controller-runtime"] && params == 2 && results == 2:
			w.node(extract.ConsumerKind, "controller-runtime", "controller "+receiverName(d), receiverName(d)+".Reconcile",
				line, line, "", nil, key)
			return
		}
	}
	pulled := ""
	var pullLine int
	ast.Inspect(d.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CompositeLit:
			w.compositeLit(x)
		case *ast.CallExpr:
			sel, ok := x.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			name, args := sel.Sel.Name, x.Args
			start, end := e.line(x.Pos()), e.line(x.End())
			sig := clip(render(e.s.fset, x.Fun), 120) + "(…)"
			switch {
			case fw["cron"] && (name == "AddFunc" || name == "AddJob") && len(args) == 2:
				spec, ok := stringLit(args[0])
				if !ok {
					spec = render(e.s.fset, args[0])
				}
				if name == "AddJob" {
					if run := w.methodOf(args[1], "Run"); run != "" {
						w.node(extract.ScheduleKind, "cron", spec, w.handlerName(args[1]), start, end, sig, nil, run)
					}
					return true
				}
				w.node(extract.ScheduleKind, "cron", spec, w.handlerName(args[1]), start, end, sig, args[1:], "")
			case fw["gocron"] && name == "Do" && len(args) >= 1 && w.chainHas(sel.X, "Every", "Cron", "CronWithSeconds"):
				w.node(extract.ScheduleKind, "gocron", w.chainSpec(sel.X), w.handlerName(args[0]), start, end, sig, args[:1], "")
			case fw["gocron"] && name == "NewJob" && len(args) >= 2:
				def, ok1 := args[0].(*ast.CallExpr)
				task, ok2 := args[1].(*ast.CallExpr)
				if ok1 && ok2 && calleeName(task.Fun) == "NewTask" && len(task.Args) > 0 {
					w.node(extract.ScheduleKind, "gocron", render(e.s.fset, def), w.handlerName(task.Args[0]), start, end, sig,
						task.Args[:1], "")
				}
			case fw["nats"] && name == "Subscribe" && len(args) >= 2:
				w.node(extract.ConsumerKind, "nats", w.lit(args[0]), w.handlerName(args[1]), start, end, sig, args[1:2], "")
			case fw["nats"] && name == "QueueSubscribe" && len(args) >= 3:
				w.node(extract.ConsumerKind, "nats", w.lit(args[0]), w.handlerName(args[2]), start, end, sig, args[2:3], "")
			case fw["watermill"] && name == "AddHandler" && len(args) == 6:
				w.node(extract.ConsumerKind, "watermill", w.lit(args[1]), w.handlerName(args[5]), start, end, sig, args[5:], "")
			case fw["watermill"] && (name == "AddNoPublisherHandler" || name == "AddConsumerHandler") && len(args) == 4:
				w.node(extract.ConsumerKind, "watermill", w.lit(args[1]), w.handlerName(args[3]), start, end, sig, args[3:], "")
			case fw["asynq"] && (name == "HandleFunc" || name == "Handle") && len(args) == 2:
				if t, ok := stringLit(args[0]); ok && !strings.HasPrefix(t, "/") {
					w.node(extract.ConsumerKind, "asynq", t, w.handlerName(args[1]), start, end, sig, args[1:], "")
				}
			case fw["pubsub"] && name == "Receive" && len(args) == 2:
				source := "pubsub"
				if c, ok := sel.X.(*ast.CallExpr); ok && calleeName(c.Fun) == "Subscription" && len(c.Args) == 1 {
					source = w.lit(c.Args[0])
				}
				w.node(extract.ConsumerKind, "pubsub", source, w.handlerName(args[1]), start, end, sig, args[1:], "")
			case pulled == "" && (fw["kafka-go"] || fw["confluent-kafka"]) && (name == "ReadMessage" || name == "FetchMessage"):
				pulled, pullLine = "kafka", start
			case pulled == "" && fw["sqs"] && name == "ReceiveMessage":
				pulled, pullLine = "sqs", start
			case pulled == "" && fw["amqp"] && name == "Consume" && len(args) >= 1:
				pulled, pullLine = "amqp", start
			}
		}
		return true
	})
	if pulled != "" {
		source := w.pulledSource(d.Body, pulled)
		w.node(extract.ConsumerKind, pulled, source, d.Name.Name, pullLine, pullLine, "", nil, key)
	}
}

// compositeLit records the entry points a composite literal declares:
// urfave/cli commands (also as elements of a []*cli.Command whose
// element type is elided) and informer event handlers.
func (w *entryWalk) compositeLit(x *ast.CompositeLit) {
	e, fw := w.e, w.fw
	typ := ""
	if x.Type != nil {
		typ = render(e.s.fset, x.Type)
	}
	if fw["urfave-cli"] && (strings.HasSuffix(typ, "[]*cli.Command") || strings.HasSuffix(typ, "[]cli.Command")) {
		for _, el := range x.Elts {
			if u, ok := el.(*ast.UnaryExpr); ok {
				el = u.X
			}
			if cl, ok := el.(*ast.CompositeLit); ok && cl.Type == nil {
				w.cliCommand(cl)
			}
		}
	}
	if fw["urfave-cli"] && strings.HasSuffix(typ, "cli.Command") && !strings.HasPrefix(strings.TrimLeft(typ, "&*"), "[]") {
		w.cliCommand(x)
	}
	if fw["informer"] && strings.HasSuffix(typ, "ResourceEventHandlerFuncs") {
		var hs []ast.Expr
		for _, el := range x.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				hs = append(hs, kv.Value)
			}
		}
		w.node(extract.ConsumerKind, "informer", "informer", w.handlerName(hs...), e.line(x.Pos()), e.line(x.End()),
			typ+"{…}", hs, "")
	}
}

// cliCommand records a cli.Command literal with a literal Name and an
// Action.
func (w *entryWalk) cliCommand(x *ast.CompositeLit) {
	var name string
	var action ast.Expr
	for _, el := range x.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			switch id, _ := kv.Key.(*ast.Ident); {
			case id != nil && id.Name == "Name":
				name, _ = stringLit(kv.Value)
			case id != nil && id.Name == "Action":
				action = kv.Value
			}
		}
	}
	if name != "" && action != nil && extract.CommandName(name) {
		w.command(name, action, w.e.line(x.Pos()), w.e.line(x.End()))
	}
}

// emitEntryValues records the entry points a package-level variable's
// value declares (var Migrate = &cli.Command{...}).
func (e *emitter) emitEntryValues(u *unit, rel string, f *ast.File, sp *ast.ValueSpec, key string, attrs map[string]any) {
	if strings.HasSuffix(rel, "_test.go") || len(sp.Values) == 0 {
		return
	}
	fw := fileFrameworks(f)
	if !fw["urfave-cli"] && !fw["informer"] {
		return
	}
	w := &entryWalk{e: e, u: u, rel: rel, owner: key, attrs: attrs, fw: fw, lits: map[*ast.FuncLit]int{}, name: sp.Names[0].Name}
	for _, v := range sp.Values {
		ast.Inspect(v, func(n ast.Node) bool {
			if lit, ok := n.(*ast.FuncLit); ok {
				w.lits[lit] = len(w.lits) + 1
			}
			return true
		})
		ast.Inspect(v, func(n ast.Node) bool {
			if cl, ok := n.(*ast.CompositeLit); ok {
				w.compositeLit(cl)
			}
			return true
		})
	}
}

// command records a urfave/cli command: its name (the program's path is
// not known from the literal), and the action it runs.
func (w *entryWalk) command(name string, action ast.Expr, start, end int) {
	e := w.e
	key := w.u.id + "::command:" + name
	if _, seen := e.keyFile[key]; !seen {
		attrs := maps.Clone(w.attrs)
		if attrs == nil {
			attrs = map[string]any{}
		}
		attrs["framework"] = "urfave-cli"
		if e.node(w.rel, codegraph.Node{Key: key, Kind: extract.CommandKind, Name: name, QualifiedName: name,
			Signature: "cli.Command{Name: " + strconv.Quote(name) + ", …}", StartLine: start, EndLine: end, Attrs: attrs}) {
			e.extracted(w.rel, key, "contains", start)
		}
	}
	e.extracted(w.owner, key, "references", start)
	e.refs(w.u.info, action, key)
}

// pulledSource is the topic or queue a pulling function names in a
// literal, or the framework.
func (w *entryWalk) pulledSource(body *ast.BlockStmt, framework string) string {
	source := ""
	ast.Inspect(body, func(n ast.Node) bool {
		if source != "" {
			return false
		}
		switch x := n.(type) {
		case *ast.KeyValueExpr:
			if id, ok := x.Key.(*ast.Ident); ok && (id.Name == "Topic" || id.Name == "QueueUrl") {
				if s, ok := stringLit(x.Value); ok {
					source = s
				}
			}
		case *ast.CallExpr:
			switch calleeName(x.Fun) {
			case "SubscribeTopics", "Subscribe":
				if len(x.Args) > 0 {
					if cl, ok := x.Args[0].(*ast.CompositeLit); ok && len(cl.Elts) > 0 {
						if s, ok := stringLit(cl.Elts[0]); ok {
							source = s
						}
					} else if s, ok := stringLit(x.Args[0]); ok {
						source = s
					}
				}
			case "Consume":
				if framework == "amqp" && len(x.Args) > 0 {
					if s, ok := stringLit(x.Args[0]); ok {
						source = s
					}
				}
			}
		}
		return true
	})
	if source == "" {
		return framework
	}
	return source
}

// node records an entry point. handlers are expressions it runs (their
// references become its edges); method, when set, is a node key it runs.
func (w *entryWalk) node(kind, framework, qualified, handler string, start, end int, sig string, handlers []ast.Expr, method string) {
	e := w.e
	qualified = clip(strings.TrimSpace(qualified), 200)
	if qualified == "" {
		qualified = framework
	}
	key := w.u.id + "::" + kind + ":" + qualified + " " + handler
	attrs := maps.Clone(w.attrs)
	if attrs == nil {
		attrs = map[string]any{}
	}
	attrs["framework"] = framework
	if _, seen := e.keyFile[key]; !seen && e.node(w.rel, codegraph.Node{Key: key, Kind: kind, Name: handler,
		QualifiedName: qualified, Signature: sig, StartLine: start, EndLine: end, Attrs: attrs}) {
		e.extracted(w.rel, key, "contains", start)
	}
	if method != w.owner {
		e.extracted(w.owner, key, "references", start)
	}
	if method != "" {
		e.extracted(key, method, "references", start)
	}
	for _, h := range handlers {
		e.refs(w.u.info, h, key)
	}
}

// handlerName names the handler expressions: a function or method
// value's name, or the enclosing function's for a literal.
func (w *entryWalk) handlerName(hs ...ast.Expr) string {
	var names []string
	for _, h := range hs {
		switch x := ast.Unparen(h).(type) {
		case *ast.Ident:
			names = append(names, x.Name)
		case *ast.SelectorExpr:
			names = append(names, x.Sel.Name)
		case *ast.FuncLit:
			names = append(names, w.name+".func"+strconv.Itoa(w.lits[x]))
		default:
			names = append(names, clip(render(w.e.s.fset, x), 60))
		}
	}
	return strings.Join(names, ",")
}

// methodOf is the key of the named method of x's type, declared in the
// corpus, or "".
func (w *entryWalk) methodOf(x ast.Expr, name string) string {
	tv, ok := w.u.info.Types[x]
	if !ok || tv.Type == nil {
		return ""
	}
	obj, _, _ := types.LookupFieldOrMethod(tv.Type, true, w.u.pkg, name)
	if fn, ok := obj.(*types.Func); ok {
		if key, ok := w.e.keyOf(fn); ok {
			return key
		}
	}
	return ""
}

// lit is a string literal's value, or the expression as written.
func (w *entryWalk) lit(x ast.Expr) string {
	if s, ok := stringLit(x); ok {
		return s
	}
	return render(w.e.s.fset, x)
}

// chainHas reports whether a method chain (s.Every(1).Day().At("10:30"))
// calls one of names.
func (w *entryWalk) chainHas(x ast.Expr, names ...string) bool {
	for {
		c, ok := x.(*ast.CallExpr)
		if !ok {
			return false
		}
		sel, ok := c.Fun.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		for _, n := range names {
			if sel.Sel.Name == n {
				return true
			}
		}
		x = sel.X
	}
}

// chainSpec is a schedule chain without its scheduler:
// s.Every(1).Day().At("10:30") is Every(1).Day().At("10:30").
func (w *entryWalk) chainSpec(x ast.Expr) string {
	s := render(w.e.s.fset, x)
	if i := strings.Index(s, "."); i > 0 && !strings.Contains(s[:i], "(") {
		s = s[i+1:]
	}
	return s
}

// calleeName is a call's function or method name.
func calleeName(x ast.Expr) string {
	switch f := ast.Unparen(x).(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	case *ast.IndexExpr:
		return calleeName(f.X)
	}
	return ""
}
