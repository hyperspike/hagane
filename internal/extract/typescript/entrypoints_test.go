package typescript

import (
	"strings"
	"testing"

	"vouchersecurity.com/codeboard/internal/extract"
	"vouchersecurity.com/codeboard/internal/extract/extracttest"
)

// TestEntryPoints: schedules, queue and topic consumers and command-line
// commands become nodes their files contain, referencing their handlers,
// for each framework the file imports; lookalike calls in files without
// the framework, or calls that are not its entry points, do not.
func TestEntryPoints(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/entrypoints", Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		sch = "src/schedules.ts::schedule:"
		nst = "src/nest.ts::"
		q   = "src/queues.ts::consumer:"
		h   = "src/handlers.ts::"
	)
	nodes := map[string]struct{ kind, name, qual, fw string }{
		// node-cron, cron, node-schedule.
		sch + "0 3 * * * cleanup":                {extract.ScheduleKind, "cleanup", "0 3 * * *", "node-cron"},
		sch + "*/5 * * * * report":               {extract.ScheduleKind, "report", "*/5 * * * *", "cron"},
		sch + "0 0 * * 0 start/inline":           {extract.ScheduleKind, "start/inline", "0 0 * * 0", "cron"},
		sch + "30 2 * * * report":                {extract.ScheduleKind, "report", "30 2 * * *", "node-schedule"},
		sch + "{ hour: 4, minute: 0 } inline":    {extract.ScheduleKind, "inline", "{ hour: 4, minute: 0 }", "node-schedule"},
		sch + "* * * * * inline":                 {extract.ScheduleKind, "inline", "* * * * *", "node-cron"},
		sch + "* * * * * inline#2":               {extract.ScheduleKind, "inline", "* * * * *", "node-cron"},
		"src/legacy.js::schedule:@hourly tick":   {extract.ScheduleKind, "tick", "@hourly", "node-cron"},
		"src/legacy.js::schedule:0 1 * * * tick": {extract.ScheduleKind, "tick", "0 1 * * *", "cron"},
		// @nestjs/schedule.
		nst + "schedule:45 * * * * * Tasks.everyMinute":         {extract.ScheduleKind, "Tasks.everyMinute", "45 * * * * *", "@nestjs/schedule"},
		nst + "schedule:CronExpression.EVERY_HOUR Tasks.hourly": {extract.ScheduleKind, "Tasks.hourly", "CronExpression.EVERY_HOUR", "@nestjs/schedule"},
		nst + "schedule:interval=10000 Tasks.poll":              {extract.ScheduleKind, "Tasks.poll", "interval=10000", "@nestjs/schedule"},
		nst + "schedule:timeout=5000 Tasks.once":                {extract.ScheduleKind, "Tasks.once", "timeout=5000", "@nestjs/schedule"},
		// @nestjs/microservices, @nestjs/bull, @nestjs/bullmq.
		nst + "consumer:{ cmd: 'sum' } Orders.sum":               {extract.ConsumerKind, "Orders.sum", "{ cmd: 'sum' }", "@nestjs/microservices"},
		nst + "consumer:order_created Orders.created":            {extract.ConsumerKind, "Orders.created", "order_created", "@nestjs/microservices"},
		nst + "consumer:audio:transcode AudioConsumer.transcode": {extract.ConsumerKind, "AudioConsumer.transcode", "audio:transcode", "@nestjs/bull"},
		nst + "consumer:audio AudioConsumer.any":                 {extract.ConsumerKind, "AudioConsumer.any", "audio", "@nestjs/bull"},
		"src/nestmq.ts::consumer:video VideoConsumer.process":    {extract.ConsumerKind, "VideoConsumer.process", "video", "@nestjs/bullmq"},
		// bull, bullmq, kafkajs, amqplib, nats, sqs-consumer.
		q + "emails sendEmail":                   {extract.ConsumerKind, "sendEmail", "emails", "bull"},
		q + "emails:welcome sendEmail":           {extract.ConsumerKind, "sendEmail", "emails:welcome", "bull"},
		q + "outbox Mailer.deliver":              {extract.ConsumerKind, "Mailer.deliver", "outbox", "bull"},
		q + "bull:digest Injected.listen/inline": {extract.ConsumerKind, "Injected.listen/inline", "bull:digest", "bull"},
		"src/legacy.js::consumer:jobs:* work":    {extract.ConsumerKind, "work", "jobs:*", "bull"},
		q + "reports inline":                     {extract.ConsumerKind, "inline", "reports", "bullmq"},
		q + "pdf src/processor.ts":               {extract.ConsumerKind, "src/processor.ts", "pdf", "bullmq"},
		q + "orders onOrder":                     {extract.ConsumerKind, "onOrder", "orders", "kafkajs"},
		q + "audit onOrder":                      {extract.ConsumerKind, "onOrder", "audit", "kafkajs"},
		q + "tasks onOrder":                      {extract.ConsumerKind, "onOrder", "tasks", "amqplib"},
		q + "updates.* onOrder":                  {extract.ConsumerKind, "onOrder", "updates.*", "nats"},
		q + "https://sqs/queue onOrder":          {extract.ConsumerKind, "onOrder", "https://sqs/queue", "sqs-consumer"},
		// commander, yargs.
		"src/cli.ts::command:shop":              {extract.CommandKind, "shop", "shop", "commander"},
		"src/cli.ts::command:shop serve":        {extract.CommandKind, "serve", "shop serve", "commander"},
		"src/cli.ts::command:shop db":           {extract.CommandKind, "db", "shop db", "commander"},
		"src/cli.ts::command:shop db migrate":   {extract.CommandKind, "migrate", "shop db migrate", "commander"},
		"src/cli.ts::command:shop db seed":      {extract.CommandKind, "seed", "shop db seed", "commander"},
		"src/cli.ts::command:shop install":      {extract.CommandKind, "install", "shop install", "commander"},
		"src/cli.ts::command:shop report":       {extract.CommandKind, "report", "shop report", "commander"},
		"src/cli.ts::command:shop user add":     {extract.CommandKind, "add", "shop user add", "commander"},
		"src/legacy.js::command:sync":           {extract.CommandKind, "sync", "sync", "commander"},
		"src/yargs.ts::command:tool serve":      {extract.CommandKind, "serve", "tool serve", "yargs"},
		"src/yargs.ts::command:tool db migrate": {extract.CommandKind, "migrate", "tool db migrate", "yargs"},
		"src/yargs.ts::command:tool remote":     {extract.CommandKind, "remote", "tool remote", "yargs"},
		"src/legacy.js::command:gc":             {extract.CommandKind, "gc", "gc", "yargs"},
	}
	for key, w := range nodes {
		n, ok := g.Nodes[key]
		if !ok {
			t.Errorf("missing node %s", key)
			continue
		}
		if n.Kind != w.kind || n.Name != w.name || n.QualifiedName != w.qual || n.Attrs["framework"] != w.fw {
			t.Errorf("%s: kind %s name %q qualified %q framework %v, want %+v", key, n.Kind, n.Name, n.QualifiedName,
				n.Attrs["framework"], w)
		}
		file := key[:strings.Index(key, "::")]
		g.WantEdges(t, map[string]string{file + " -contains-> " + key: ex})
	}
	// The function holding an inline handler is not run by it.
	g.NoEdges(t, sch+"0 0 * * 0 start/inline -references-> src/schedules.ts::start",
		q+"bull:digest Injected.listen/inline -references-> src/queues.ts::Injected.listen")
	g.WantEdges(t, map[string]string{
		sch + "0 3 * * * cleanup -references-> " + h + "cleanup":          ex,
		sch + "*/5 * * * * report -references-> src/schedules.ts::report": ex,
		sch + "30 2 * * * report -references-> src/schedules.ts::report":  ex,
		// Inline: the calls it makes (the enclosing declaration is not
		// referenced; see below).
		sch + "0 0 * * 0 start/inline -calls-> src/schedules.ts::report": ex,
		sch + "{ hour: 4, minute: 0 } inline -calls-> " + h + "cleanup":  ex,
		sch + "* * * * * inline -calls-> src/schedules.ts::report":       ex,
		sch + "* * * * * inline#2 -calls-> " + h + "cleanup":             ex,

		nst + "schedule:45 * * * * * Tasks.everyMinute -references-> " + nst + "Tasks.everyMinute":                ex,
		nst + "schedule:interval=10000 Tasks.poll -references-> " + nst + "Tasks.poll":                            ex,
		nst + "consumer:{ cmd: 'sum' } Orders.sum -references-> " + nst + "Orders.sum":                            ex,
		nst + "consumer:audio:transcode AudioConsumer.transcode -references-> " + nst + "AudioConsumer.transcode": ex,
		"src/nestmq.ts::consumer:video VideoConsumer.process -references-> src/nestmq.ts::VideoConsumer.process":  ex,

		q + "emails sendEmail -references-> " + h + "sendEmail":                 ex,
		q + "outbox Mailer.deliver -references-> src/queues.ts::Mailer.deliver": ex,
		q + "bull:digest Injected.listen/inline -calls-> " + h + "sendEmail":    ex,
		q + "reports inline -calls-> " + h + "onOrder":                          ex,
		q + "pdf src/processor.ts -references-> src/processor.ts":               ex,
		q + "orders onOrder -references-> " + h + "onOrder":                     ex,
		q + "tasks onOrder -references-> " + h + "onOrder":                      ex,
		q + "updates.* onOrder -references-> " + h + "onOrder":                  ex,
		q + "https://sqs/queue onOrder -references-> " + h + "onOrder":          ex,

		"src/cli.ts::command:shop serve -references-> " + h + "serve":                     ex,
		"src/cli.ts::command:shop db migrate -references-> " + h + "migrate":              ex,
		"src/cli.ts::command:shop db seed -calls-> " + h + "migrate":                      ex,
		"src/cli.ts::command:shop report -references-> " + h + "serve":                    ex,
		"src/cli.ts::command:shop -contains-> src/cli.ts::command:shop db":                ex,
		"src/cli.ts::command:shop db -contains-> src/cli.ts::command:shop db migrate":     ex,
		"src/cli.ts::command:shop -contains-> src/cli.ts::command:shop report":            ex,
		"src/cli.ts::command:shop user -contains-> src/cli.ts::command:shop user add":     ex,
		"src/yargs.ts::command:tool serve -references-> " + h + "serve":                   ex,
		"src/yargs.ts::command:tool db -contains-> src/yargs.ts::command:tool db migrate": ex,
		"src/yargs.ts::command:tool db migrate -references-> " + h + "migrate":            ex,
		"src/yargs.ts::command:tool remote -references-> " + h + "serve":                  ex,
	})
	// An entry named like the imported function it runs does not take
	// that name's uses in its file.
	g.NoEdges(t, sch+"{ hour: 4, minute: 0 } inline -calls-> "+sch+"0 3 * * * cleanup")
	if n := g.Nodes["src/cli.ts::command:shop serve"]; n.StartLine != 7 || n.EndLine != 9 || n.Signature != "serve <port>" ||
		n.Summary != "Start the server" {
		t.Errorf("shop serve: lines %d-%d signature %q summary %q", n.StartLine, n.EndLine, n.Signature, n.Summary)
	}
	if n := g.Nodes[sch+"0 3 * * * cleanup"]; n.StartLine != 8 || n.Signature != "cron.schedule('0 3 * * *', cleanup)" {
		t.Errorf("cleanup schedule: line %d signature %q", n.StartLine, n.Signature)
	}
	if n := g.Nodes[nst+"schedule:45 * * * * * Tasks.everyMinute"]; n.StartLine != 9 {
		t.Errorf("@Cron: line %d, want the decorator's", n.StartLine)
	}
	// Lookalikes, test files and methods without decorators.
	for key, n := range g.Nodes {
		switch n.Kind {
		case extract.ScheduleKind, extract.ConsumerKind, extract.CommandKind:
		default:
			continue
		}
		if _, ok := nodes[key]; ok {
			continue
		}
		switch key {
		case "src/cli.ts::command:shop user", "src/yargs.ts::command:tool", "src/yargs.ts::command:tool db":
			continue
		}
		t.Errorf("unexpected %s node %s", n.Kind, key)
	}
}
