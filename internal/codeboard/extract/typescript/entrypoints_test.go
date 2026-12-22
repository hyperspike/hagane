package typescript

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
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

// TestEntryLinks: constants in specs resolve across files; commander
// commands and yargs command modules made in other files join their
// parents, with full paths; AWS Lambda handlers are consumers.
func TestEntryLinks(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/entrylink", Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		c   = "src/consumers.ts::consumer:"
		h   = "src/handlers.ts::"
		cli = "src/cli/"
		lam = "src/lambda/"
	)
	type want struct{ kind, name, qual, fw, event string }
	nodes := map[string]want{
		// Same file, named, namespace and re-exported imports, require,
		// objects, enums, templates and concatenations.
		c + "orders,payments onOrder":                  {extract.ConsumerKind, "onOrder", "orders,payments", "kafkajs", ""},
		c + "updates.* onOrder":                        {extract.ConsumerKind, "onOrder", "updates.*", "nats", ""},
		c + "shop.local onOrder":                       {extract.ConsumerKind, "onOrder", "shop.local", "nats", ""},
		c + "shop.events onOrder":                      {extract.ConsumerKind, "onOrder", "shop.events", "nats", ""},
		c + "orders.dlq onOrder":                       {extract.ConsumerKind, "onOrder", "orders.dlq", "nats", ""},
		c + "audit onOrder":                            {extract.ConsumerKind, "onOrder", "audit", "nats", ""},
		c + "deep onOrder":                             {extract.ConsumerKind, "onOrder", "deep", "nats", ""},
		c + "payments onOrder":                         {extract.ConsumerKind, "onOrder", "payments", "nats", ""},
		c + "reports onOrder":                          {extract.ConsumerKind, "onOrder", "reports", "bullmq", ""},
		c + "emails onOrder":                           {extract.ConsumerKind, "onOrder", "emails", "bullmq", ""},
		c + "payments src/handlers.ts":                 {extract.ConsumerKind, "src/handlers.ts", "payments", "bullmq", ""},
		"src/consumers.ts::schedule:0 3 * * * onOrder": {extract.ScheduleKind, "onOrder", "0 3 * * *", "node-cron", ""},
		// Parameters, lets, a shadowing parameter and unknown names stay
		// as written.
		c + "topic onOrder":   {extract.ConsumerKind, "onOrder", "topic", "nats", ""},
		c + "mutable onOrder": {extract.ConsumerKind, "onOrder", "mutable", "nats", ""},
		c + "ORDERS onOrder":  {extract.ConsumerKind, "onOrder", "ORDERS", "nats", ""},
		c + "UNKNOWN onOrder": {extract.ConsumerKind, "onOrder", "UNKNOWN", "nats", ""},
		// Decorators.
		"src/nest.ts::schedule:0 3 * * * Jobs.nightly":   {extract.ScheduleKind, "Jobs.nightly", "0 3 * * *", "@nestjs/schedule", ""},
		"src/nest.ts::schedule:interval=10000 Jobs.poll": {extract.ScheduleKind, "Jobs.poll", "interval=10000", "@nestjs/schedule", ""},
		"src/nest.ts::consumer:payments Jobs.paid":       {extract.ConsumerKind, "Jobs.paid", "payments", "@nestjs/microservices", ""},
		// commander across files: a function's command, an exported
		// variable, a default export, a re-exported arrow, and a command
		// two programs add.
		cli + "main.ts::command:tool":                   {extract.CommandKind, "tool", "tool", "commander", ""},
		cli + "db.ts::command:tool db":                  {extract.CommandKind, "db", "tool db", "commander", ""},
		cli + "db.ts::command:tool db migrate":          {extract.CommandKind, "migrate", "tool db migrate", "commander", ""},
		cli + "other.ts::command:other":                 {extract.CommandKind, "other", "other", "commander", ""},
		cli + "db.ts::command:other db":                 {extract.CommandKind, "db", "other db", "commander", ""},
		cli + "db.ts::command:other db migrate":         {extract.CommandKind, "migrate", "other db migrate", "commander", ""},
		cli + "user.ts::command:tool user":              {extract.CommandKind, "user", "tool user", "commander", ""},
		cli + "user.ts::command:tool user add":          {extract.CommandKind, "add", "tool user add", "commander", ""},
		cli + "cache.ts::command:tool cache":            {extract.CommandKind, "cache", "tool cache", "commander", ""},
		cli + "cache.ts::command:tool cache clear":      {extract.CommandKind, "clear", "tool cache clear", "commander", ""},
		cli + "admin-impl.ts::command:tool admin":       {extract.CommandKind, "admin", "tool admin", "commander", ""},
		cli + "admin-impl.ts::command:tool admin reset": {extract.CommandKind, "reset", "tool admin reset", "commander", ""},
		// yargs: required and imported modules, commandDir (plain, nested
		// in a module's builder, and recursive), and a module in a file
		// importing yargs that nothing loads.
		"src/y/main.js::command:ytool":                            {extract.CommandKind, "ytool", "ytool", "yargs", ""},
		"src/y/cmds/serve.js::command:ytool serve":                {extract.CommandKind, "serve", "ytool serve", "yargs", ""},
		"src/y/cmds/remote.js::command:ytool remote":              {extract.CommandKind, "remote", "ytool remote", "yargs", ""},
		"src/y/cmds/remote_cmds/add.ts::command:ytool remote add": {extract.CommandKind, "add", "ytool remote add", "yargs", ""},
		"src/y/ts-main.ts::command:yt":                            {extract.CommandKind, "yt", "yt", "yargs", ""},
		"src/y/status.ts::command:yt status":                      {extract.CommandKind, "status", "yt status", "yargs", ""},
		"src/y/info.ts::command:yt info":                          {extract.CommandKind, "info", "yt info", "yargs", ""},
		"src/y/more/a/x.ts::command:yt x":                         {extract.CommandKind, "x", "yt x", "yargs", ""},
		"src/y/kept.ts::command:kept":                             {extract.CommandKind, "kept", "kept", "yargs", ""},
		// AWS Lambda.
		lam + "sqs.ts::consumer:aws-lambda handler":           {extract.ConsumerKind, "handler", "aws-lambda", "aws-lambda", "SQSEvent"},
		lam + "api.ts::consumer:aws-lambda handler":           {extract.ConsumerKind, "handler", "aws-lambda", "aws-lambda", "APIGatewayProxyEvent"},
		lam + "generic.ts::consumer:aws-lambda main":          {extract.ConsumerKind, "main", "aws-lambda", "aws-lambda", "S3Event"},
		lam + "v2.ts::consumer:aws-lambda handler":            {extract.ConsumerKind, "handler", "aws-lambda", "aws-lambda", "APIGatewayProxyEventV2"},
		lam + "middy.js::consumer:aws-lambda base":            {extract.ConsumerKind, "base", "aws-lambda", "aws-lambda", ""},
		lam + "middy5.ts::consumer:aws-lambda handler/inline": {extract.ConsumerKind, "handler/inline", "aws-lambda", "aws-lambda", "SQSEvent"},
		lam + "cjs.ts::consumer:aws-lambda handler":           {extract.ConsumerKind, "handler", "aws-lambda", "aws-lambda", "ScheduledEvent"},
	}
	for key, w := range nodes {
		n, ok := g.Nodes[key]
		if !ok {
			t.Errorf("missing node %s", key)
			continue
		}
		ev, _ := n.Attrs["event"].(string)
		if n.Kind != w.kind || n.Name != w.name || n.QualifiedName != w.qual || n.Attrs["framework"] != w.fw || ev != w.event {
			t.Errorf("%s: kind %s name %q qualified %q framework %v event %q, want %+v", key, n.Kind, n.Name, n.QualifiedName,
				n.Attrs["framework"], ev, w)
		}
		file := key[:strings.Index(key, "::")]
		g.WantEdges(t, map[string]string{file + " -contains-> " + key: ex})
	}
	g.WantEdges(t, map[string]string{
		c + "payments src/handlers.ts -references-> src/handlers.ts":                          ex,
		"src/nest.ts::schedule:interval=10000 Jobs.poll -references-> src/nest.ts::Jobs.poll": ex,

		cli + "main.ts::command:tool -contains-> " + cli + "db.ts::command:tool db":                              ex,
		cli + "db.ts::command:tool db -contains-> " + cli + "db.ts::command:tool db migrate":                     ex,
		cli + "db.ts::command:tool db migrate -references-> " + h + "migrate":                                    ex,
		cli + "other.ts::command:other -contains-> " + cli + "db.ts::command:other db":                           ex,
		cli + "db.ts::command:other db -contains-> " + cli + "db.ts::command:other db migrate":                   ex,
		cli + "db.ts::command:other db migrate -references-> " + h + "migrate":                                   ex,
		cli + "main.ts::command:tool -contains-> " + cli + "user.ts::command:tool user":                          ex,
		cli + "user.ts::command:tool user -contains-> " + cli + "user.ts::command:tool user add":                 ex,
		cli + "main.ts::command:tool -contains-> " + cli + "cache.ts::command:tool cache":                        ex,
		cli + "main.ts::command:tool -contains-> " + cli + "admin-impl.ts::command:tool admin":                   ex,
		cli + "admin-impl.ts::command:tool admin -contains-> " + cli + "admin-impl.ts::command:tool admin reset": ex,

		"src/y/main.js::command:ytool -contains-> src/y/cmds/serve.js::command:ytool serve":                              ex,
		"src/y/main.js::command:ytool -contains-> src/y/cmds/remote.js::command:ytool remote":                            ex,
		"src/y/cmds/remote.js::command:ytool remote -contains-> src/y/cmds/remote_cmds/add.ts::command:ytool remote add": ex,
		"src/y/cmds/serve.js::command:ytool serve -calls-> " + h + "serve":                                               ex,
		"src/y/cmds/remote_cmds/add.ts::command:ytool remote add -references-> src/y/cmds/remote_cmds/add.ts::handler":   ex,
		"src/y/ts-main.ts::command:yt -contains-> src/y/status.ts::command:yt status":                                    ex,
		"src/y/ts-main.ts::command:yt -contains-> src/y/info.ts::command:yt info":                                        ex,
		"src/y/ts-main.ts::command:yt -contains-> src/y/more/a/x.ts::command:yt x":                                       ex,
		"src/y/status.ts::command:yt status -references-> src/y/status.ts::handler":                                      ex,
		"src/y/info.ts::command:yt info -references-> " + h + "serve":                                                    ex,

		lam + "sqs.ts::consumer:aws-lambda handler -references-> " + lam + "sqs.ts::handler":   ex,
		lam + "api.ts::consumer:aws-lambda handler -references-> " + lam + "api.ts::handler":   ex,
		lam + "generic.ts::consumer:aws-lambda main -references-> " + lam + "generic.ts::main": ex,
		lam + "middy.js::consumer:aws-lambda base -references-> " + lam + "middy.js::base":     ex,
		lam + "middy5.ts::consumer:aws-lambda handler/inline -calls-> " + h + "onOrder":        ex,
		lam + "cjs.ts::consumer:aws-lambda handler -calls-> " + h + "onOrder":                  ex,
	})
	// Lookalikes: a module below a directory loaded without recurse, a
	// module shape nothing loads in a file without yargs, addCommand on
	// another object, handler exports without aws-lambda or its types,
	// and commands that joined a parent are not also nodes on their own.
	for key, n := range g.Nodes {
		switch n.Kind {
		case extract.ScheduleKind, extract.ConsumerKind, extract.CommandKind:
		default:
			continue
		}
		if _, ok := nodes[key]; !ok {
			t.Errorf("unexpected %s node %s", n.Kind, key)
		}
	}
}
