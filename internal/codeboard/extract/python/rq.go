package python

import (
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
	ts "github.com/hyperspike/hagane/internal/codeboard/extract/treesitter"
)

// rq (and django-rq, rq-scheduler) entry points. A function is a
// consumer, framework "rq", when it is enqueued on a queue
// (Queue(...).enqueue(f), enqueue_call(func=f), enqueue_in and enqueue_at,
// django_rq.enqueue(f)) or decorated with @job("queue") from rq.decorators
// (or django_rq); its source is the queue's name, or "rq" when the queue
// has none. An rq-scheduler Scheduler's cron("0 3 * * *", func=f) and
// schedule(..., func=f, interval=60) are schedules, framework
// "rq-scheduler"; schedule without an interval, enqueue_at and enqueue_in
// run the function once, from the queue, and make it a consumer.
//
// The queue is a Queue(...) call, a variable or self attribute assigned
// one (in the function, the class or the module), or a module-level queue
// of another module, imported. Anything else with an enqueue method is
// not taken. A handler given as a string ("app.tasks.send") is looked up
// as a module and function of the corpus.

var (
	rqQueues     = map[string]bool{"rq.Queue": true, "rq.queue.Queue": true, "django_rq.get_queue": true}
	rqSchedulers = map[string]bool{"rq_scheduler.Scheduler": true, "rq_scheduler.scheduler.Scheduler": true}
	rqJobs       = map[string]bool{"rq.decorators.job": true, "rq.job": true, "django_rq.job": true}
)

// rqQueueName is the name of the queue a Queue(...) or Scheduler(...)
// call makes: the first positional argument or name= (a Scheduler's
// queue_name=, or its queue=), else "rq".
func (f *file) rqQueueName(call ts.Node, depth int) string {
	if rqSchedulers[f.extPath(call.ChildByField("function"))] {
		if s := f.strKw(call, "queue_name"); s != "" {
			return s
		}
		if q := kwArg(call, "queue"); !q.IsNull() && depth < 2 {
			return f.rqQueueArg(q)
		}
		return "rq"
	}
	if s := f.strKw(call, "name"); s != "" {
		return s
	}
	if args := call.ChildByField("arguments").NamedChildren(); len(args) > 0 && args[0].Kind() != "keyword_argument" {
		if s, ok := f.str(args[0]); ok {
			return s
		}
	}
	return "rq"
}

// rqQueueArg is the queue name of an argument that names a queue: a Queue
// it is bound to, else a string or constant.
func (f *file) rqQueueArg(q ts.Node) string {
	if c := f.boundCall(q); !c.IsNull() {
		if rqQueues[f.extPath(c.ChildByField("function"))] {
			return f.rqQueueName(c, 1)
		}
		return "rq"
	}
	if s, ok := f.str(q); ok {
		return s
	}
	return "rq"
}

// boundCall is the call x is: x itself, or the call a variable is assigned
// in the enclosing function or at module level, or a self attribute in a
// method of the enclosing class. Null when there is none.
func (f *file) boundCall(x ts.Node) ts.Node {
	switch x.Kind() {
	case "call":
		return x
	case "identifier":
		name := x.Text()
		is := func(l ts.Node) bool { return l.Kind() == "identifier" && l.Text() == name }
		for p := x.Parent(); !p.IsNull(); p = p.Parent() {
			if p.Kind() == "function_definition" {
				if c := assignedCall(p, is); !c.IsNull() {
					return c
				}
			}
		}
		if f.local(x, name) {
			return ts.Node{}
		}
		for _, st := range f.tree.Root().NamedChildren() {
			if a := st.NamedChildren(); st.Kind() == "expression_statement" && len(a) == 1 && a[0].Kind() == "assignment" &&
				is(a[0].ChildByField("left")) && a[0].ChildByField("right").Kind() == "call" {
				return a[0].ChildByField("right")
			}
		}
	case "attribute":
		p := chain(x)
		if len(p) != 2 || p[0] != resolve.Self {
			return ts.Node{}
		}
		is := func(l ts.Node) bool {
			q := chain(l)
			return len(q) == 2 && q[0] == resolve.Self && q[1] == p[1]
		}
		for c := x.Parent(); !c.IsNull(); c = c.Parent() {
			if c.Kind() != "class_definition" {
				continue
			}
			for _, st := range c.ChildByField("body").NamedChildren() {
				if st.Kind() == "decorated_definition" {
					st = st.ChildByField("definition")
				}
				if st.Kind() == "function_definition" {
					if call := assignedCall(st, is); !call.IsNull() {
						return call
					}
				}
			}
			break
		}
	}
	return ts.Node{}
}

// assignedCall is the first call that function fn's body assigns to a
// target is accepts.
func assignedCall(fn ts.Node, is func(ts.Node) bool) ts.Node {
	var found ts.Node
	bodyWalk(fn, func(x ts.Node) {
		if found.IsNull() && x.Kind() == "assignment" && is(x.ChildByField("left")) && x.ChildByField("right").Kind() == "call" {
			found = x.ChildByField("right")
		}
	})
	return found
}

// rqHandler is the path of a function given to rq, and the module it
// starts in: a name, an attribute chain, or a dotted string.
func (f *file) rqHandler(h ts.Node, line int) ([]string, string) {
	if h.IsNull() {
		return nil, ""
	}
	if s, ok := plainString(h); ok {
		i := strings.LastIndexByte(s, '.')
		if i <= 0 {
			return nil, ""
		}
		file := f.ix.resolve(f.rel, s[:i])
		if file == "" {
			return nil, ""
		}
		return []string{s[i+1:]}, file
	}
	return f.handlerPath(h, line)
}

// rqCall records an rq enqueue or rq-scheduler registration.
func (f *file) rqCall(n ts.Node, method string, obj ts.Node, args []ts.Node) {
	var pos []ts.Node
	for _, a := range args {
		switch a.Kind() {
		case "keyword_argument", "list_splat", "dictionary_splat":
		default:
			pos = append(pos, a)
		}
	}
	arg := func(kw string, i int) ts.Node {
		if v := kwArg(n, kw); !v.IsNull() {
			return v
		}
		if i < len(pos) {
			return pos[i]
		}
		return ts.Node{}
	}
	line := n.StartLine()
	x := pyEntry{kind: extract.ConsumerKind, framework: "rq", start: line, end: n.EndLine(), sig: resolve.Flatten(clipLine(n.Text()))}
	var h ts.Node
	need := "rq"
	switch method {
	case "enqueue":
		h = arg("", 0)
	case "enqueue_call":
		h = arg("func", 0)
	case "enqueue_in", "enqueue_at":
		h, need = arg("func", 1), "rq|rq-scheduler"
	case "cron":
		h, need = arg("func", 1), "rq-scheduler"
		x.kind, x.framework, x.source = extract.ScheduleKind, "rq-scheduler", f.text(arg("cron_string", 0))
	case "schedule":
		h, need = arg("func", 1), "rq-scheduler"
		if spec := f.kwSpec(n, "interval", "repeat"); !kwArg(n, "interval").IsNull() {
			x.kind, x.framework, x.source = extract.ScheduleKind, "rq-scheduler", spec
		}
	}
	switch c := f.boundCall(obj); {
	case f.extPath(obj) == "django_rq":
		if method != "enqueue" {
			return
		}
		if x.source == "" {
			x.source = "rq"
		}
	case !c.IsNull():
		kind := ""
		switch full := f.extPath(c.ChildByField("function")); {
		case rqQueues[full]:
			kind = "rq"
		case rqSchedulers[full]:
			kind = "rq-scheduler"
		}
		if kind == "" || !slices.Contains(strings.Split(need, "|"), kind) {
			return
		}
		if x.source == "" {
			x.source = f.rqQueueName(c, 0)
		}
	default:
		if x.receiver = f.routerID(obj); x.receiver == ([2]string{}) {
			return
		}
		x.need = need
		x.objSource = x.kind == extract.ConsumerKind
	}
	if x.kind == extract.ScheduleKind && x.source == "" {
		return
	}
	if x.handler, x.from = f.rqHandler(h, line); x.handler == nil {
		return
	}
	f.entry.items = append(f.entry.items, x)
}
