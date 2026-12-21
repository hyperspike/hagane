package extract

// Entry points besides HTTP routes, rpcs, OpenAPI operations and MCP
// tools: code that runs without a request. Each is a node that
// references (edge kind "references") the functions or methods it runs,
// and that its file contains, as a route node does. The graph rules
// (internal/analyze/graph.go) walk calls from them.
//
// Program commands (CommandKind) are entry points too: a subcommand of a
// command-line program (cobra, urfave/cli, click, typer, picocli,
// commander, yargs), and Spring Boot's CommandLineRunner and
// ApplicationRunner beans (framework "spring-boot"), which run at start
// and which shell command lines never link to.
const (
	// ScheduleKind is a task run on a schedule: a cron expression or an
	// interval registered in code (robfig/cron, APScheduler, Spring's
	// @Scheduled, node-cron). Key "<scope>::schedule:<spec> <handler>",
	// Name the handler's name, QualifiedName the spec as written ("@every
	// 1h", "0 3 * * *", "fixedRate=5000"), Attrs "framework".
	ScheduleKind = "schedule"
	// ConsumerKind is a handler of messages or events that arrive from
	// outside the process: a queue, topic or subject consumer (Kafka,
	// NATS, AMQP, SQS, Pub/Sub, Celery and other task queues) or a
	// Kubernetes controller's reconciler. Key "<scope>::consumer:<source>
	// <handler>", Name the handler's name, QualifiedName the source as
	// written (topic, queue, subject, task name, or the framework when
	// there is none), Attrs "framework".
	ConsumerKind = "consumer"
)
