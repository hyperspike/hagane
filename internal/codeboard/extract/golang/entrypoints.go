package golang

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// Entry points besides routes (extract.ScheduleKind, extract.ConsumerKind):
// code that runs on a schedule or when a message arrives. Frameworks are
// recognised by the file's imports, since their types are unknown to the
// extractor (empty packages), and by the shape of the call:
//
//   - robfig/cron: AddFunc(spec, f) and AddJob(spec, job), whose job's
//     Run method runs; go-co-op/gocron: s.Every(...)...Do(f) (v1) and
//     s.NewJob(gocron.CronJob(spec, ...), gocron.NewTask(f, ...)) (v2).
//     These are schedules, qualified by the spec (resolved, below).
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
//     A consumer kept on a struct field (type W struct{ r *kafka.Reader })
//     and read in another method makes that method the handler, with the
//     topic or queue from where the field is constructed (w.r =
//     kafka.NewReader(...), &W{r: ...}) or subscribed (w.c.SubscribeTopics).
//     Fields are matched by their object, and count only when their type
//     comes from the framework's package.
//   - AWS Lambda: lambda.Start(h) and its variants, and lambda.NewHandler(h),
//     qualified "aws-lambda", with the handler's aws-lambda-go/events
//     parameter type in Attrs["event"].
//   - Methods the framework calls: sarama's ConsumeClaim(session, claim)
//     and controller-runtime's Reconcile(ctx, req).
//   - urfave/cli commands, &cli.Command{Name: "x", Action: f}: command
//     nodes (extract.CommandKind) keyed "<package>::command:<name>", as
//     cobra's are (cobra.go) but named alone, since the literal does not
//     say which program or parent command holds them.
//
// Topics, subjects, queues and specs are resolved when they are constant
// expressions (const spec = "@every 1h", subjects.Orders from another
// package, "orders." + kind), or string fields set to one constant; other
// expressions are kept as written.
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
	{lambdaPkg, "aws-lambda"},
}

const (
	lambdaPkg = "github.com/aws/aws-lambda-go/lambda"
	eventsPkg = "github.com/aws/aws-lambda-go/events"
)

// pullFramework is the kind of pull loop ("kafka", "sqs", "amqp") an
// entry framework's consumers make, or "".
func pullFramework(name string) string {
	switch name {
	case "kafka-go", "confluent-kafka":
		return "kafka"
	case "sqs", "amqp":
		return name
	}
	return ""
}

// pullMethod reports whether a method reads messages in a pull loop of
// the kind.
func pullMethod(kind, name string) bool {
	switch kind {
	case "kafka":
		return name == "ReadMessage" || name == "FetchMessage"
	case "sqs":
		return name == "ReceiveMessage"
	case "amqp":
		return name == "Consume"
	}
	return false
}

// frameworkOf is the entry framework providing an import path, or "".
func frameworkOf(p string) string {
	for _, fw := range entryFrameworks {
		if p == fw.prefix || strings.HasPrefix(p, fw.prefix+"/") {
			return fw.name
		}
	}
	return ""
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
	fc   *fieldConsumers
}

// emitEntries records the entry points function d registers, or is.
func (e *emitter) emitEntries(u *unit, rel string, f *ast.File, d *ast.FuncDecl, key string, attrs map[string]any) {
	if strings.HasSuffix(rel, "_test.go") {
		return
	}
	fw := fileFrameworks(f)
	fc := e.fieldConsumers(u)
	if len(fw) == 0 && len(fc.kind) == 0 {
		return
	}
	w := &entryWalk{e: e, u: u, rel: rel, owner: key, attrs: attrs, fw: fw, lits: map[*ast.FuncLit]int{},
		name: strings.TrimPrefix(receiverName(d)+"."+d.Name.Name, "."), fc: fc}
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
	var pullField *types.Var
	ast.Inspect(d.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CompositeLit:
			w.compositeLit(x)
		case *ast.CallExpr:
			fun := x.Fun
			switch ix := fun.(type) {
			case *ast.IndexExpr:
				fun = ix.X
			case *ast.IndexListExpr:
				fun = ix.X
			}
			sel, ok := fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			name, args := sel.Sel.Name, x.Args
			start, end := e.line(x.Pos()), e.line(x.End())
			sig := clip(render(e.s.fset, x.Fun), 120) + "(…)"
			if pulled == "" {
				if kind, fld := w.pull(sel, len(args)); kind != "" {
					pulled, pullLine, pullField = kind, start, fld
				}
			}
			if fun != x.Fun && (!fw["aws-lambda"] || name != "StartHandlerFunc") {
				return true
			}
			switch {
			case fw["aws-lambda"] && w.pkgPath(sel.X) == lambdaPkg:
				w.lambda(x, name, sig)
			case fw["cron"] && (name == "AddFunc" || name == "AddJob") && len(args) == 2:
				spec := w.lit(args[0])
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
					w.node(extract.ScheduleKind, "gocron", w.expr(def), w.handlerName(task.Args[0]), start, end, sig,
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
				if t, ok := w.str(args[0], 0); ok && !strings.HasPrefix(t, "/") {
					w.node(extract.ConsumerKind, "asynq", t, w.handlerName(args[1]), start, end, sig, args[1:], "")
				}
			case fw["pubsub"] && name == "Receive" && len(args) == 2:
				source := "pubsub"
				if c, ok := sel.X.(*ast.CallExpr); ok && calleeName(c.Fun) == "Subscription" && len(c.Args) == 1 {
					source = w.lit(c.Args[0])
				}
				w.node(extract.ConsumerKind, "pubsub", source, w.handlerName(args[1]), start, end, sig, args[1:], "")
			}
		}
		return true
	})
	if pulled != "" {
		source := ""
		if pullField != nil {
			source = w.fieldSource(pullField, pulled)
		}
		if source == "" {
			source = w.pulledSource(d.Body, pulled)
		}
		w.node(extract.ConsumerKind, pulled, source, w.name, pullLine, pullLine, "", nil, key)
	}
}

// pull is the kind of pull loop a call reads messages in ("kafka", "sqs",
// "amqp"), or "". A call on a struct field counts when the field holds a
// consumer of the framework (fld); on a field of any other type it does
// not; on anything else, when the file imports the framework.
func (w *entryWalk) pull(sel *ast.SelectorExpr, nargs int) (kind string, fld *types.Var) {
	name := sel.Sel.Name
	if name == "Consume" && nargs == 0 {
		return "", nil
	}
	if rs, ok := ast.Unparen(sel.X).(*ast.SelectorExpr); ok {
		if v := fieldVar(w.u.info, rs.Sel); v != nil {
			if k := w.fc.kind[v]; k != "" && pullMethod(k, name) {
				return k, v
			}
			return "", nil
		}
	}
	for _, k := range []string{"kafka", "sqs", "amqp"} {
		if !pullMethod(k, name) {
			continue
		}
		for f := range w.fw {
			if pullFramework(f) == k {
				return k, nil
			}
		}
	}
	return "", nil
}

// lambda records an AWS Lambda handler that call (lambda.<name>(...))
// starts or wraps. A handler wrapped in lambda.NewHandler is recorded
// there, not again where it starts.
func (w *entryWalk) lambda(call *ast.CallExpr, name, sig string) {
	i := 0
	switch name {
	case "Start", "StartWithOptions", "StartHandlerFunc", "StartHandler", "NewHandler", "NewHandlerWithOptions":
	case "StartWithContext", "StartHandlerWithContext":
		i = 1
	default:
		return
	}
	if len(call.Args) <= i {
		return
	}
	h := call.Args[i]
	if c, ok := ast.Unparen(h).(*ast.CallExpr); ok {
		if s, ok := c.Fun.(*ast.SelectorExpr); ok && w.pkgPath(s.X) == lambdaPkg && strings.HasPrefix(s.Sel.Name, "NewHandler") {
			return
		}
	}
	start, end := w.e.line(call.Pos()), w.e.line(call.End())
	var extra map[string]any
	if ev := w.lambdaEvent(h); ev != "" {
		extra = map[string]any{"event": ev}
	}
	if name == "StartHandler" || name == "StartHandlerWithContext" {
		if run := w.methodOf(h, "Invoke"); run != "" {
			w.nodeWith(extract.ConsumerKind, "aws-lambda", "aws-lambda", w.handlerName(h), start, end, sig, nil, run, extra)
			return
		}
	}
	w.nodeWith(extract.ConsumerKind, "aws-lambda", "aws-lambda", w.handlerName(h), start, end, sig, []ast.Expr{h}, "", extra)
}

// lambdaEvent is the name of the aws-lambda-go/events type a Lambda
// handler takes (SQSEvent, APIGatewayProxyRequest), or "".
func (w *entryWalk) lambdaEvent(h ast.Expr) string {
	info := w.u.info
	var ft *ast.FuncType
	switch x := ast.Unparen(h).(type) {
	case *ast.FuncLit:
		ft = x.Type
	case *ast.Ident, *ast.SelectorExpr:
		id, _ := x.(*ast.Ident)
		if s, ok := x.(*ast.SelectorExpr); ok {
			id = s.Sel
		}
		fn, ok := info.Uses[id].(*types.Func)
		if !ok {
			return ""
		}
		params := fn.Signature().Params()
		for i := range params.Len() {
			t := types.Unalias(params.At(i).Type())
			if p, ok := t.(*types.Pointer); ok {
				t = types.Unalias(p.Elem())
			}
			if n, ok := t.(*types.Named); ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == eventsPkg {
				return n.Obj().Name()
			}
		}
		ft = w.funcType(fn)
	}
	if ft == nil || ft.Params == nil {
		return ""
	}
	for _, p := range ft.Params.List {
		t := ast.Unparen(p.Type)
		if s, ok := t.(*ast.StarExpr); ok {
			t = ast.Unparen(s.X)
		}
		if s, ok := t.(*ast.SelectorExpr); ok && w.pkgPath(s.X) == eventsPkg {
			return s.Sel.Name
		}
	}
	return ""
}

// funcType is the declared type of a function or method of the unit.
func (w *entryWalk) funcType(fn *types.Func) *ast.FuncType {
	if fn.Pkg() != w.u.pkg {
		return nil
	}
	if f := fileOf(w.u, fn.Pos()); f != nil {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Pos() == fn.Pos() {
				return fd.Type
			}
		}
	}
	return nil
}

// fileOf is the unit's file holding pos, or nil.
func fileOf(u *unit, pos token.Pos) *ast.File {
	for _, f := range u.files {
		if f.FileStart <= pos && pos < f.FileEnd {
			return f
		}
	}
	return nil
}

// pkgPath is the import path of the package x names, or "".
func (w *entryWalk) pkgPath(x ast.Expr) string { return importPathOfName(w.u, x) }

// importPathOfName is the import path of the package x names in u, or "". A
// package outside the corpus is named by its guessed name, which can
// differ from its own (kafka-go's is kafka), so a name that resolves to
// nothing is matched against the file's imports, without a "go"
// affix.
func importPathOfName(u *unit, x ast.Expr) string {
	id, ok := ast.Unparen(x).(*ast.Ident)
	if !ok {
		return ""
	}
	switch o := u.info.Uses[id].(type) {
	case *types.PkgName:
		return o.Imported().Path()
	case nil:
	default:
		return ""
	}
	f := fileOf(u, id.Pos())
	if f == nil {
		return ""
	}
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if imp.Name != nil {
			if imp.Name.Name == id.Name {
				return p
			}
			continue
		}
		if g := guessName(p); g == id.Name || strings.TrimSuffix(g, "_go") == id.Name {
			return p
		}
	}
	return ""
}

// fieldConsumers are a unit's struct fields that hold message consumers
// (kafka readers and consumers, SQS clients, amqp channels), and what is
// assigned to each field of the unit, for the topic, queue or string
// value it is constructed with.
type fieldConsumers struct {
	kind map[*types.Var]string // field -> pull kind
	// sets are the expressions assigned to each field (w.f = x, &T{f: x})
	// and, for consumer fields, the Subscribe/SubscribeTopics calls on
	// them, with the bodies they appear in.
	sets map[*types.Var][]fieldSet
}

type fieldSet struct {
	x    ast.Expr
	body *ast.BlockStmt
}

// fieldConsumers finds u's consumer fields and field assignments, once
// per unit. Test files are left out.
func (e *emitter) fieldConsumers(u *unit) *fieldConsumers {
	if fc, ok := e.consumerFields[u]; ok {
		return fc
	}
	if e.consumerFields == nil {
		e.consumerFields = map[*unit]*fieldConsumers{}
	}
	fc := &fieldConsumers{kind: map[*types.Var]string{}, sets: map[*types.Var][]fieldSet{}}
	e.consumerFields[u] = fc
	info := u.info
	for i, f := range u.files {
		if strings.HasSuffix(u.paths[i], "_test.go") {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			st, ok := n.(*ast.StructType)
			if !ok {
				return true
			}
			for _, fld := range st.Fields.List {
				k := consumerType(u, fld.Type)
				if k == "" {
					continue
				}
				for _, name := range fld.Names {
					if v, ok := info.Defs[name].(*types.Var); ok {
						fc.kind[v] = k
					}
				}
			}
			return true
		})
	}
	for i, f := range u.files {
		if strings.HasSuffix(u.paths[i], "_test.go") {
			continue
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			body := fd.Body
			ast.Inspect(body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.AssignStmt:
					for j, lhs := range x.Lhs {
						s, ok := ast.Unparen(lhs).(*ast.SelectorExpr)
						if !ok {
							continue
						}
						v := fieldVar(info, s.Sel)
						if v == nil {
							continue
						}
						switch {
						case len(x.Rhs) == len(x.Lhs):
							fc.sets[v] = append(fc.sets[v], fieldSet{x.Rhs[j], body})
						case len(x.Rhs) == 1:
							fc.sets[v] = append(fc.sets[v], fieldSet{x.Rhs[0], body})
						}
					}
				case *ast.CompositeLit:
					for _, el := range x.Elts {
						if kv, ok := el.(*ast.KeyValueExpr); ok {
							if id, ok := kv.Key.(*ast.Ident); ok {
								if v := fieldVar(info, id); v != nil {
									fc.sets[v] = append(fc.sets[v], fieldSet{kv.Value, body})
								}
							}
						}
					}
				case *ast.CallExpr:
					s, ok := x.Fun.(*ast.SelectorExpr)
					if !ok || (s.Sel.Name != "Subscribe" && s.Sel.Name != "SubscribeTopics") {
						return true
					}
					if rs, ok := ast.Unparen(s.X).(*ast.SelectorExpr); ok {
						if v := fieldVar(info, rs.Sel); v != nil && fc.kind[v] != "" {
							fc.sets[v] = append(fc.sets[v], fieldSet{x, body})
						}
					}
				}
				return true
			})
		}
	}
	return fc
}

// consumerType is the pull kind of a field type naming a type of a
// consumer framework's package (kafka.Reader, *sqs.Client), or "".
func consumerType(u *unit, t ast.Expr) string {
	info := u.info
	t = ast.Unparen(t)
	if s, ok := t.(*ast.StarExpr); ok {
		t = ast.Unparen(s.X)
	}
	if tv, ok := info.Types[t]; ok && tv.Type != nil {
		tt := types.Unalias(tv.Type)
		if n, ok := tt.(*types.Named); ok && n.Obj().Pkg() != nil {
			if k := pullFramework(frameworkOf(n.Obj().Pkg().Path())); k != "" {
				return k
			}
		}
	}
	if s, ok := t.(*ast.SelectorExpr); ok {
		return pullFramework(frameworkOf(importPathOfName(u, s.X)))
	}
	return ""
}

// fieldVar is the struct field id selects, or nil.
func fieldVar(info *types.Info, id *ast.Ident) *types.Var {
	if v, ok := info.Uses[id].(*types.Var); ok && v.IsField() {
		return v.Origin()
	}
	return nil
}

// fieldSource is the topic or queue a consumer field is constructed or
// subscribed with, or "".
func (w *entryWalk) fieldSource(v *types.Var, kind string) string {
	for _, s := range w.fc.sets[v] {
		if src := w.sourceIn(s.x, s.body, kind, 0); src != "" {
			return src
		}
	}
	return ""
}

// maxResolve bounds how far str and sourceIn follow fields and local
// variables.
const maxResolve = 3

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
	w := &entryWalk{e: e, u: u, rel: rel, owner: key, attrs: attrs, fw: fw, lits: map[*ast.FuncLit]int{}, name: sp.Names[0].Name,
		fc: e.fieldConsumers(u)}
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
	if source := w.sourceIn(body, body, framework, 0); source != "" {
		return source
	}
	return framework
}

// sourceIn is the topic or queue n names, or "": a Topic or QueueUrl
// field, a Subscribe or SubscribeTopics call, or amqp's Consume. A local
// variable n is (w.c = c) is followed to its definitions and the
// subscriptions on it in body.
func (w *entryWalk) sourceIn(n ast.Node, body *ast.BlockStmt, framework string, depth int) string {
	if depth > maxResolve {
		return ""
	}
	info := w.u.info
	if id, ok := n.(ast.Expr); ok {
		if id, ok := ast.Unparen(id).(*ast.Ident); ok {
			v, ok := info.Uses[id].(*types.Var)
			if !ok || v.IsField() || body == nil {
				return ""
			}
			source := ""
			ast.Inspect(body, func(m ast.Node) bool {
				if source != "" {
					return false
				}
				switch x := m.(type) {
				case *ast.AssignStmt:
					for j, lhs := range x.Lhs {
						l, ok := lhs.(*ast.Ident)
						if !ok || (info.Defs[l] != v && info.Uses[l] != v) {
							continue
						}
						rhs := x.Rhs[0]
						if len(x.Rhs) == len(x.Lhs) {
							rhs = x.Rhs[j]
						}
						source = w.sourceIn(rhs, body, framework, depth+1)
					}
				case *ast.CallExpr:
					if s, ok := x.Fun.(*ast.SelectorExpr); ok && (s.Sel.Name == "Subscribe" || s.Sel.Name == "SubscribeTopics") {
						if r, ok := ast.Unparen(s.X).(*ast.Ident); ok && info.Uses[r] == v {
							source = w.sourceIn(x, body, framework, depth+1)
						}
					}
				}
				return true
			})
			return source
		}
	}
	source := ""
	ast.Inspect(n, func(n ast.Node) bool {
		if source != "" {
			return false
		}
		switch x := n.(type) {
		case *ast.KeyValueExpr:
			if id, ok := x.Key.(*ast.Ident); ok && (id.Name == "Topic" || id.Name == "QueueUrl") {
				if s, ok := w.str(x.Value, depth); ok {
					source = s
				}
			}
		case *ast.CallExpr:
			switch calleeName(x.Fun) {
			case "SubscribeTopics", "Subscribe":
				if len(x.Args) > 0 {
					if cl, ok := x.Args[0].(*ast.CompositeLit); ok && len(cl.Elts) > 0 {
						if s, ok := w.str(cl.Elts[0], depth); ok {
							source = s
						}
					} else if s, ok := w.str(x.Args[0], depth); ok {
						source = s
					}
				}
			case "Consume":
				if framework == "amqp" && len(x.Args) > 0 {
					if s, ok := w.str(x.Args[0], depth); ok {
						source = s
					}
				}
			}
		}
		return true
	})
	return source
}

// str is the string value of x: a constant expression's, through
// aws.String(x) and &x, or a struct field's when every assignment to it
// in the package is the same such value.
func (w *entryWalk) str(x ast.Expr, depth int) (string, bool) {
	x = ast.Unparen(x)
	if s, ok := stringValue(w.u.info, x); ok {
		return s, true
	}
	if depth > maxResolve {
		return "", false
	}
	switch v := x.(type) {
	case *ast.UnaryExpr:
		if v.Op == token.AND {
			return w.str(v.X, depth+1)
		}
	case *ast.CallExpr:
		if s, ok := v.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "String" && len(v.Args) == 1 &&
			strings.HasPrefix(w.pkgPath(s.X), "github.com/aws/aws-sdk-go") {
			return w.str(v.Args[0], depth+1)
		}
	case *ast.SelectorExpr:
		fld := fieldVar(w.u.info, v.Sel)
		if fld == nil {
			return "", false
		}
		value, found := "", false
		for _, s := range w.fc.sets[fld] {
			got, ok := w.str(s.x, depth+1)
			if !ok || (found && got != value) {
				return "", false
			}
			value, found = got, true
		}
		return value, found
	}
	return "", false
}

// stringValue is the value of a string constant expression or literal.
func stringValue(info *types.Info, x ast.Expr) (string, bool) {
	if s, ok := constString(info, ast.Unparen(x)); ok {
		return s, true
	}
	return stringLit(ast.Unparen(x))
}

// expr renders x with its string constant expressions replaced by their
// values: gocron.CronJob(spec, false) is gocron.CronJob("0 * * * *",
// false).
func (w *entryWalk) expr(x ast.Expr) string {
	if s, ok := stringValue(w.u.info, x); ok {
		return strconv.Quote(s)
	}
	switch v := x.(type) {
	case *ast.CallExpr:
		args := make([]string, len(v.Args))
		for i, a := range v.Args {
			args[i] = w.expr(a)
		}
		s := w.expr(v.Fun) + "(" + strings.Join(args, ", ")
		if v.Ellipsis.IsValid() {
			s += "..."
		}
		return s + ")"
	case *ast.SelectorExpr:
		return w.expr(v.X) + "." + v.Sel.Name
	}
	return render(w.e.s.fset, x)
}

// node records an entry point. handlers are expressions it runs (their
// references become its edges); method, when set, is a node key it runs.
func (w *entryWalk) node(kind, framework, qualified, handler string, start, end int, sig string, handlers []ast.Expr, method string) {
	w.nodeWith(kind, framework, qualified, handler, start, end, sig, handlers, method, nil)
}

// nodeWith is node with extra attributes.
func (w *entryWalk) nodeWith(kind, framework, qualified, handler string, start, end int, sig string, handlers []ast.Expr,
	method string, extra map[string]any) {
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
	maps.Copy(attrs, extra)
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

// lit is a string constant expression's value (see str), or the
// expression as written.
func (w *entryWalk) lit(x ast.Expr) string {
	if s, ok := w.str(x, 0); ok {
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
	s := w.expr(x)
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
