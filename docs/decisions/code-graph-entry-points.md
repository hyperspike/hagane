# Entry points other than requests

Date: 2026-12-21. Status: built (extractor `codeboard/109`, graph rules
version 2).

## Context

The graph rules (`code-graph-findings.md`) report a dangerous finding
again when an entry point reaches it through calls. Version 1 counted
only requests as entry points: HTTP routes, rpc and OpenAPI operation
implementations, and MCP tools. Code that only a queue consumer, a
scheduled job or a command-line subcommand runs was never reported,
yet that code takes outside input too: a message body, a CronJob's
arguments, a user's flags.

## Decision

The extractors record three more kinds of entry node. Each node
references the functions or methods it runs, is contained by its file,
and is skipped in tests. The contract is in
`internal/extract/entrypoints.go`.

- `schedule`: a task run on a schedule. Key
  `<scope>::schedule:<spec> <handler>`, QualifiedName the spec as written.
- `consumer`: a handler of messages or events from outside the process.
  Key `<scope>::consumer:<source> <handler>`, QualifiedName the topic,
  queue, subject or task name, or the framework when no literal names one.
- `command` (the existing `extract.CommandKind`): a program subcommand,
  `<scope>::command:<path>`.

Every node carries `Attrs["framework"]`. `<scope>` is the package for Go
and the file for the other languages, as for their routes. An inline
handler is named the way the Go compiler names it (`Start.func1`), so a
key does not change when lines move.

Frameworks are recognised by the file's imports and by the shape of the
call or annotation. A `.Subscribe`, `.task` or `@Scheduled` from
anywhere else is not taken; each extractor's tests include such
lookalikes.

### Go (`internal/extract/golang/entrypoints.go`)

- Schedules: robfig/cron `AddFunc` and `AddJob` (the job's `Run`), and
  gocron v1 `Every(...)...Do(f)` and v2 `NewJob(def, NewTask(f))`.
- Consumers:
  - NATS `Subscribe` and `QueueSubscribe`;
  - Watermill handlers;
  - asynq `HandleFunc` and `Handle` on a task type;
  - Pub/Sub `Receive`, with the subscription's name;
  - client-go `ResourceEventHandlerFuncs`;
  - sarama `ConsumeClaim` and controller-runtime `Reconcile` methods;
  - functions that pull messages themselves, through kafka-go or
    confluent-kafka `ReadMessage`/`FetchMessage`, SQS `ReceiveMessage`
    or amqp `Consume`, with the topic or queue when a literal there
    names it.
- Commands: urfave/cli `cli.Command{Name, Action}` literals, also in
  package variables and in `[]*cli.Command{{...}}` lists. They are keyed
  by name alone, since a literal does not say which parent holds it.
  cobra was already extracted.

### Python (`internal/extract/python/entrypoints.go`)

A receiver (`@app.task`, `@cli.command()`) counts only when it resolves,
across imports and re-exports, to a module-level object of that
framework.

- Schedules:
  - APScheduler `add_job` and `@scheduled_job` (not `'date'` triggers);
  - Celery beat entries whose task resolves, and `@periodic_task`;
  - the `schedule` library's `every(...).do(job)`;
  - faust `timer` and `crontab`;
  - kopf timers.
- Consumers:
  - Celery tasks (the task name is the source);
  - dramatiq actors;
  - faust agents (the topic);
  - kopf `on.create`, `on.update`, `on.delete`, `on.resume` and
    `on.event` handlers;
  - functions that build and read a Kafka consumer (kafka-python,
    confluent-kafka, aiokafka), one node per topic.
- Commands: click commands and groups (`add_command` re-parents them),
  and typer commands, nested by `add_typer`.

### Java and Kotlin (`internal/extract/java/entrypoints.go`)

An annotation counts only when the file's imports make its fully
qualified name unambiguous.

- Schedules:
  - Spring and Micronaut `@Scheduled` (cron, fixedRate, fixedDelay);
  - Quartz `Job.execute`.
- Consumers:
  - Spring `@KafkaListener` (one node per topic), `@RabbitListener`,
    `@JmsListener`, `@SqsListener` and `@StreamListener`, and class-level
    listeners' handler methods;
  - Micronaut `@Topic` in a `@KafkaListener`;
  - MicroProfile `@Incoming`;
  - Java Operator SDK `Reconciler.reconcile`.
- Commands:
  - picocli `@Command` classes and methods, with paths followed through
    `subcommands` across files;
  - Spring Boot `CommandLineRunner` and `ApplicationRunner`. These run at
    start, so the shell command linker never links a command line to
    them.

### TypeScript and JavaScript (`internal/extract/typescript/entrypoints.go`)

A framework counts only when the file imports or requires it: ES
imports, `import x = require()`, and plain and destructured `require()`.

- Schedules:
  - node-cron `schedule`;
  - cron `new CronJob(...)`, `CronJob.from` and `job`;
  - node-schedule `scheduleJob`;
  - `@nestjs/schedule` `@Cron`, `@Interval` and `@Timeout`.
- Consumers:
  - bull and bee-queue `process` on a queue the file creates;
  - bullmq `new Worker`;
  - kafkajs `run({eachMessage, eachBatch})`, with the topics the consumer
    subscribes to;
  - amqplib `consume`, nats `subscribe` with a callback, and sqs-consumer;
  - NestJS `@MessagePattern`, `@EventPattern` and bull or bullmq
    `@Processor` classes.
- Commands: commander chains and variables (`program.command('db')`
  then `db.command('migrate')` is `db migrate`), and yargs commands,
  nested through builders. `.name()` and `.scriptName()` name the root.

An inline handler has no node of its own, so the entry takes the inline
function's own calls and references. The enclosing declaration names it
in the key (`start/inline`) but is not referenced, because it usually
registers every handler and would reach all of them, like `main`.

### Graph rules (`internal/analyze/graph.go`)

Entry points come in classes, most exposed first:

1. requests;
2. consumers;
3. schedules, including a command that a Kubernetes CronJob runs (the
   existing shell command links from the CronJob's container args);
4. commands.

The breadth-first walk runs once per class, so a function keeps the
chain from the most exposed class that reaches it. A finding reached
from both a route and a nightly job shows the route, which is the one
to fix first. Messages name the entry: "reached from consumer orders
(nats): onOrder → q2", "reached from CronJob nightly-gc running
command tool gc: gc → q4".

## Alternatives not taken

- **Every `main` as an entry.** `main` reaches everything a program
  runs, so every finding would be reported twice, with nothing learned.
- **One walk over all classes, shortest chain wins.** A schedule one step
  from a function would hide a route three steps away, though the
  route is the more exposed path.
- **Raising the level of consumer- and command-reached findings.**
  Version 1 had already stopped raising levels, because forgejo and
  memos were noisy. These keep the prior finding's level too.

## Measurements (2026-12-21)

- forgejo: three new findings from its urfave/cli `recreate-table`
  command, which formats table names into `ALTER TABLE`.
- cloudnative-pg: 14 reconcilers and its cobra commands.
- argo-cd: its reconciler, informers and a robfig/cron metrics
  schedule.
- Neither cloudnative-pg nor argo-cd gains a finding.
- This repository (8), owncast (8) and memos (73) are unchanged. Their
  findings are all reached from requests.

## Limits

- Specs and topics are kept as written, not normalised: `Sink.INPUT` and
  `fmt.Sprintf("@every %s", d)` stay as they are.
- A consumer kept on a field and read in another method is not found (Go
  pull loops, Python Kafka consumers).
- Spring Cloud Stream functional beans, rq, AWS Lambda handlers and
  typer callbacks are not entry points.
- Data flow is still not followed: a reached function is reported, not
  the value that reaches it.
