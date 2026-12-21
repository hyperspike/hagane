package python

import (
	"testing"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract/extracttest"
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
	// Lookalikes: .command, .group, .task and add_job on a plain object;
	// a beat entry naming no task; add_job with a one-off trigger; a
	// consumer constructed and never read; a task in a test file.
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
