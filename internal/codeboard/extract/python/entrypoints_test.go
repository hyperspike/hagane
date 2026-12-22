package python

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

// TestEntrypoints: schedules, consumers and commands of the frameworks
// entrypoints.go recognises, each contained by its file and referencing
// its handler, and none for lookalike objects or in test files.
func TestEntrypoints(t *testing.T) {
	g := extracttest.Run(t, Extractor{}, "testdata/entrypoints")
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const ex = codegraph.ProvenanceExtracted
	// node key -> [kind, handler, framework, qualified name]
	want := map[string][4]string{
		// Celery: an app imported from its module and through a package
		// re-export, name= and the default dotted name; shared_task;
		// beat entries whose tasks resolve; periodic_task.
		"proj/tasks.py::consumer:proj.tasks.cleanup cleanup":           {"consumer", "proj/tasks.py::cleanup", "celery", "proj.tasks.cleanup"},
		"proj/tasks.py::consumer:billing.charge charge":                {"consumer", "proj/tasks.py::charge", "celery", "billing.charge"},
		"proj/tasks.py::consumer:proj.tasks.notify notify":             {"consumer", "proj/tasks.py::notify", "celery", "proj.tasks.notify"},
		"proj/tasks.py::consumer:proj.tasks.via_reexport via_reexport": {"consumer", "proj/tasks.py::via_reexport", "celery", "proj.tasks.via_reexport"},
		"proj/celery.py::schedule:crontab(hour=3, minute=0) cleanup":   {"schedule", "proj/tasks.py::cleanup", "celery", "crontab(hour=3, minute=0)"},
		"proj/celery.py::schedule:30.0 charge":                         {"schedule", "proj/tasks.py::charge", "celery", "30.0"},
		`legacy/periodic.py::schedule:crontab(minute="*/15") poll`:     {"schedule", "legacy/periodic.py::poll", "celery", `crontab(minute="*/15")`},
		// APScheduler: add_job on a scheduler variable and on self, and
		// scheduled_job.
		"jobs/aps.py::schedule:interval minutes=5 tick":                 {"schedule", "jobs/aps.py::tick", "apscheduler", "interval minutes=5"},
		"jobs/aps.py::schedule:cron day_of_week=mon-fri hour=17 report": {"schedule", "jobs/aps.py::report", "apscheduler", "cron day_of_week=mon-fri hour=17"},
		"jobs/aps.py::schedule:cron hour=1 Svc.refresh":                 {"schedule", "jobs/aps.py::Svc.refresh", "apscheduler", "cron hour=1"},
		// schedule.
		"jobs/sched.py::schedule:every(10).minutes job":       {"schedule", "jobs/sched.py::job", "schedule", "every(10).minutes"},
		`jobs/sched.py::schedule:every().day.at("10:30") job`: {"schedule", "jobs/sched.py::job", "schedule", `every().day.at("10:30")`},
		// dramatiq, faust, Kafka and kopf.
		"workers/drama.py::consumer:send send":                            {"consumer", "workers/drama.py::send", "dramatiq", "send"},
		"workers/drama.py::consumer:mail mail_it":                         {"consumer", "workers/drama.py::mail_it", "dramatiq", "mail"},
		"workers/stream.py::consumer:greetings greet":                     {"consumer", "workers/stream.py::greet", "faust", "greetings"},
		"workers/stream.py::schedule:interval=10.0 beat":                  {"schedule", "workers/stream.py::beat", "faust", "interval=10.0"},
		"workers/stream.py::schedule:0 * * * * hourly":                    {"schedule", "workers/stream.py::hourly", "faust", "0 * * * *"},
		"workers/kafka_worker.py::consumer:orders consume_orders":         {"consumer", "workers/kafka_worker.py::consume_orders", "kafka-python", "orders"},
		"workers/kafka_worker.py::consumer:payments consume_payments":     {"consumer", "workers/kafka_worker.py::consume_payments", "confluent-kafka", "payments"},
		"workers/kafka_worker.py::consumer:refunds consume_payments":      {"consumer", "workers/kafka_worker.py::consume_payments", "confluent-kafka", "refunds"},
		"k8s/handlers.py::consumer:zalando.org/v1/kopfexamples reconcile": {"consumer", "k8s/handlers.py::reconcile", "kopf", "zalando.org/v1/kopfexamples"},
		"k8s/handlers.py::consumer:pods gone":                             {"consumer", "k8s/handlers.py::gone", "kopf", "pods"},
		"k8s/handlers.py::schedule:interval=60 ping":                      {"schedule", "k8s/handlers.py::ping", "kopf", "interval=60"},
		// click: a root group, a nested group renamed, commands with _ as
		// -, a command on a group of another module, add_command with
		// name=, and a lone command. typer: add_typer's name.
		"cli/main.py::command:cli":              {"command", "cli/main.py::cli", "click", "cli"},
		"cli/main.py::command:cli sync-all":     {"command", "cli/main.py::sync_all", "click", "cli sync-all"},
		"cli/main.py::command:cli db":           {"command", "cli/main.py::database", "click", "cli db"},
		"cli/main.py::command:cli db migrate":   {"command", "cli/main.py::run_migrations", "click", "cli db migrate"},
		"cli/main.py::command:cli tool":         {"command", "cli/main.py::standalone", "click", "cli tool"},
		"cli/main.py::command:version":          {"command", "cli/main.py::version", "click", "version"},
		"cli/extra.py::command:cli db seed":     {"command", "cli/extra.py::seed", "click", "cli db seed"},
		"cli/typer_app.py::command:hello-world": {"command", "cli/typer_app.py::hello_world", "typer", "hello-world"},
		"cli/typer_app.py::command:users add":   {"command", "cli/typer_app.py::add_user", "typer", "users add"},
		// Constants: a module's, concatenated and in an f-string, imported
		// by name, as a module attribute, through a re-export and a star
		// import, a class attribute, an enum member's value, and kept as
		// written when they do not resolve (a name bound twice, another
		// package's setting). A parameter is not a constant.
		"app/consumers.py::consumer:shop.orders consume_orders":           {"consumer", "app/consumers.py::consume_orders", "kafka-python", "shop.orders"},
		"app/consumers.py::consumer:shop.payments consume_module":         {"consumer", "app/consumers.py::consume_module", "kafka-python", "shop.payments"},
		"app/consumers.py::consumer:audit consume_module":                 {"consumer", "app/consumers.py::consume_module", "kafka-python", "audit"},
		"app/consumers.py::consumer:refunds consume_subscribed":           {"consumer", "app/consumers.py::consume_subscribed", "confluent-kafka", "refunds"},
		"app/consumers.py::consumer:shop.orders consume_subscribed":       {"consumer", "app/consumers.py::consume_subscribed", "confluent-kafka", "shop.orders"},
		"app/consumers.py::consumer:config.TWICE consume_unknown":         {"consumer", "app/consumers.py::consume_unknown", "kafka-python", "config.TWICE"},
		"app/consumers.py::consumer:settings.KAFKA_TOPIC consume_unknown": {"consumer", "app/consumers.py::consume_unknown", "kafka-python", "settings.KAFKA_TOPIC"},
		"app/consumers.py::consumer:app.charge charge":                    {"consumer", "app/consumers.py::charge", "celery", "app.charge"},
		"app/consumers.py::consumer:audit audit":                          {"consumer", "app/consumers.py::audit", "dramatiq", "audit"},
		"app/consumers.py::consumer:shop.orders on_order":                 {"consumer", "app/consumers.py::on_order", "faust", "shop.orders"},
		"app/consumers.py::schedule:0 3 * * * nightly":                    {"schedule", "app/consumers.py::nightly", "faust", "0 3 * * *"},
		"app/consumers.py::schedule:cron hour=3 tick":                     {"schedule", "app/consumers.py::tick", "apscheduler", "cron hour=3"},
		"app/consumers.py::schedule:3 charge":                             {"schedule", "app/consumers.py::charge", "celery", "3"},
		"app/star.py::consumer:shop.orders consume_star":                  {"consumer", "app/star.py::consume_star", "kafka-python", "shop.orders"},
		// Kafka consumers kept on an attribute and read in another method
		// (or the same one), subscribed in any method.
		"app/kafka_service.py::consumer:shop.orders OrderService.run": {"consumer", "app/kafka_service.py::OrderService.run", "kafka-python", "shop.orders"},
		"app/kafka_service.py::consumer:invoices AsyncService.loop":   {"consumer", "app/kafka_service.py::AsyncService.loop", "aiokafka", "invoices"},
		"app/kafka_service.py::consumer:ledger Polling.step":          {"consumer", "app/kafka_service.py::Polling.step", "confluent-kafka", "ledger"},
		// click commands of other modules: add_command of an imported
		// command (with a positional name) and of a group of another module,
		// and subcommands of a group imported directly and re-exported.
		"tool/main.py::command:tool":                    {"command", "tool/main.py::tool", "click", "tool"},
		"tool/main.py::command:tool users":              {"command", "tool/main.py::users", "click", "tool users"},
		"tool/commands.py::command:tool sync":           {"command", "tool/commands.py::sync", "click", "tool sync"},
		"tool/commands.py::command:tool collect":        {"command", "tool/commands.py::gc", "click", "tool collect"},
		"tool/groups.py::command:tool db":               {"command", "tool/groups.py::db", "click", "tool db"},
		"tool/migrations.py::command:tool db migrate":   {"command", "tool/migrations.py::migrate", "click", "tool db migrate"},
		"tool/users_cmds.py::command:tool users add":    {"command", "tool/users_cmds.py::add", "click", "tool users add"},
		"tool/users_cmds.py::command:tool users remove": {"command", "tool/users_cmds.py::remove", "click", "tool users remove"},
		// typer apps of other modules, named by add_typer or by their
		// callback; callbacks are their app's command, but the unnamed
		// root's has no path.
		"tcli/users.py::command:users create": {"command", "tcli/users.py::create", "typer", "users create"},
		"tcli/users.py::command:users":        {"command", "tcli/users.py::users_options", "typer", "users"},
		"tcli/items.py::command:items list":   {"command", "tcli/items.py::list_items", "typer", "items list"},
		"tcli/items.py::command:items":        {"command", "tcli/items.py::items", "typer", "items"},
		// rq: @job, enqueue variants on queues of the module, the function,
		// self and another module, a string handler; rq-scheduler.
		"rqapp/jobs.py::consumer:mail notify":         {"consumer", "rqapp/jobs.py::notify", "rq", "mail"},
		"rqapp/jobs.py::consumer:high urgent":         {"consumer", "rqapp/jobs.py::urgent", "rq", "high"},
		"rqapp/jobs.py::consumer:low send_email":      {"consumer", "rqapp/jobs.py::send_email", "rq", "low"},
		"rqapp/jobs.py::consumer:rq resize":           {"consumer", "rqapp/jobs.py::resize", "rq", "rq"},
		"rqapp/jobs.py::consumer:mail report":         {"consumer", "rqapp/jobs.py::report", "rq", "mail"},
		"rqapp/jobs.py::consumer:high cleanup":        {"consumer", "rqapp/jobs.py::cleanup", "rq", "high"},
		"rqapp/jobs.py::consumer:local later":         {"consumer", "rqapp/jobs.py::later", "rq", "local"},
		"rqapp/jobs.py::consumer:cron later":          {"consumer", "rqapp/jobs.py::later", "rq", "cron"},
		"rqapp/jobs.py::consumer:svc Svc.work":        {"consumer", "rqapp/jobs.py::Svc.work", "rq", "svc"},
		"rqapp/jobs.py::schedule:0 3 * * * report":    {"schedule", "rqapp/jobs.py::report", "rq-scheduler", "0 3 * * *"},
		"rqapp/jobs.py::schedule:interval=60 cleanup": {"schedule", "rqapp/jobs.py::cleanup", "rq-scheduler", "interval=60"},
		// AWS Lambda handlers from SAM, CloudFormation and Serverless
		// templates; schedule events are schedules.
		"aws/src/orders.py::consumer:OrdersFunction handler":     {"consumer", "aws/src/orders.py::handler", "aws-lambda", "OrdersFunction"},
		"aws/src/orders.py::consumer:RawFunction raw":            {"consumer", "aws/src/orders.py::raw", "aws-lambda", "RawFunction"},
		"aws/jobs/nightly.py::schedule:cron(0 3 * * ? *) run":    {"schedule", "aws/jobs/nightly.py::run", "aws-lambda", "cron(0 3 * * ? *)"},
		"sls/handler.py::consumer:hello hello":                   {"consumer", "sls/handler.py::hello", "aws-lambda", "hello"},
		"sls/src/cron/tick.py::schedule:rate(10 minutes) main":   {"schedule", "sls/src/cron/tick.py::main", "aws-lambda", "rate(10 minutes)"},
		"sls/src/cron/tick.py::schedule:cron(0 12 * * ? *) main": {"schedule", "sls/src/cron/tick.py::main", "aws-lambda", "cron(0 12 * * ? *)"},
	}
	kinds := map[string]string{}
	edges := map[string]string{}
	for key, w := range want {
		kinds[key] = w[0]
		edges[key+" -references-> "+w[1]] = ex
		edges[g.NodeFile[key]+" -contains-> "+key] = ex
		n := g.Nodes[key]
		if n.Attrs["framework"] != w[2] || n.QualifiedName != w[3] {
			t.Errorf("%s: framework %v, qualified %q; want %s, %q", key, n.Attrs["framework"], n.QualifiedName, w[2], w[3])
		}
	}
	g.WantNodes(t, kinds)
	g.WantEdges(t, edges)
	if n := g.Nodes["k8s/handlers.py::consumer:zalando.org/v1/kopfexamples reconcile"]; n.Attrs["events"] != "create,update" ||
		n.StartLine != 4 || n.EndLine != 5 {
		t.Errorf("kopf handler: events %v, lines %d-%d", n.Attrs["events"], n.StartLine, n.EndLine)
	}
	if q := g.Nodes["proj/tasks.py::consumer:billing.charge charge"].Attrs["queue"]; q != "billing" {
		t.Errorf("celery queue %v", q)
	}
	if n := g.Nodes["cli/main.py::command:cli"]; n.Summary != "The tool." {
		t.Errorf("click group summary %q", n.Summary)
	}
	if q := g.Nodes["app/consumers.py::consumer:app.charge charge"].Attrs["queue"]; q != "mail" {
		t.Errorf("celery queue from an enum constant: %v", q)
	}
	if n := g.Nodes["aws/src/orders.py::consumer:OrdersFunction handler"]; n.Attrs["events"] != "Api,SQS" ||
		n.Attrs["config"] != "aws/template.yaml" || n.Summary != "Take an order." {
		t.Errorf("lambda: events %v, config %v, summary %q", n.Attrs["events"], n.Attrs["config"], n.Summary)
	}
	// Lookalikes: .command, .group, .task and add_job on a plain object;
	// a beat entry naming no task; add_job with a one-off trigger; a
	// consumer constructed and never read; a task in a test file; poll on
	// an attribute of another type; enqueue and cron on a plain object, a
	// standard library queue and a parameter; callback on a plain object;
	// Lambda functions of another runtime, with an inline or templated
	// handler, or naming no function, and an (event, context) function no
	// template names.
	for k, n := range g.Nodes {
		switch n.Kind {
		case "schedule", "consumer", "command":
		default:
			continue
		}
		if _, ok := want[k]; !ok {
			t.Errorf("unexpected %s node %s", n.Kind, k)
		}
	}
}
