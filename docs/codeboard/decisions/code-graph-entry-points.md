# Entry points other than requests

Date: 2026-12-21. Status: built (extractor `codeboard/110`, graph rules
version 3). Version 2 (`codeboard/109`) left the gaps listed under
"Limits"; most were closed the same day, as each language's section
says.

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

Topics, queues, subjects, patterns and specs that name constants are
resolved to the constant's value, also across files, and keys use it;
what is not constant (a parameter, `fmt.Sprintf` of a variable, a
`${placeholder}`) is kept as written.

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
- Constants: any string constant expression through `go/types`
  (constants of other packages, concatenations), through `&x` and
  `aws.String(x)`, and a string field every assignment in the package
  gives the same constant.
- Consumers kept on struct fields: a field whose type is a kafka-go
  reader, a confluent-kafka consumer, an SQS client or an amqp channel
  (matched by its `types.Var`, by the type's import path) makes the
  method that reads from it the handler, named `Type.Method`. Its topic
  or queue comes from where the field is constructed or subscribed
  (`&W{r: kafka.NewReader(...)}`, `w.c.SubscribeTopics(...)`, through a
  local variable), else it is the framework. A field of another type
  with a `ReadMessage` method is not taken.
- AWS Lambda: `lambda.Start`, `StartWithOptions`, `StartHandlerFunc`,
  `StartHandler` (the value's `Invoke`) and `NewHandler` are consumers
  qualified `aws-lambda`, with the handler's `aws-lambda-go/events` type
  in `Attrs["event"]`.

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
- Commands: click commands and groups (`add_command` re-parents them,
  also with a positional name), and typer commands, nested by
  `add_typer`. Paths are full across modules (an imported or
  re-exported command or group), and a typer `@app.callback()` is its
  app's own command; a sub-app added without a name takes its
  callback's.
- Constants: a module-level `NAME = ...` (a literal, a number, `+` or an
  f-string of constants) bound once, and a module-level class's
  attributes (`Topics.ORDERS`, an enum member's `.value`), through
  imports, re-exports and star imports.
- A Kafka consumer a class keeps on an attribute (`self.consumer =
  KafkaConsumer(...)`, or `.subscribe([...])` on it in any method)
  makes each method that reads it (`for`, `async for`, `poll`,
  `consume`, `getone`, `getmany`) a handler, one node per topic.
- rq: `enqueue`, `enqueue_call(func=)`, `enqueue_in` and `enqueue_at` on
  a queue the code creates (a `Queue(...)`, a variable or attribute
  holding one, a module-level queue imported) and `@job` (also
  django-rq's) are consumers named by the queue, or `rq`; a string
  handler (`"app.jobs.report"`) is looked up as a module and function.
  rq-scheduler `cron` and `schedule(interval=)` are schedules.
- AWS Lambda, from deployment templates, since Python registers no
  handler in code: SAM and CloudFormation (`AWS::Serverless::Function`,
  `AWS::Lambda::Function`, with SAM's `Globals.Function`) and
  Serverless's `serverless.yml`. A function whose runtime is unset or
  Python and whose handler is a module-level function of the corpus is
  a consumer qualified by its template name; its schedule events are
  schedules.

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
- Constants, in a repository-wide pass: `static final` fields
  (interfaces' too) and Kotlin `const val`s (object, companion and
  top-level), found through the class, its supertypes and enclosing
  classes, imports, static imports, the package and on-demand imports,
  with concatenations and Kotlin string templates. Spring Cloud Stream's
  `Sink.INPUT`, `Source.OUTPUT` and `Processor.INPUT` resolve to `input`
  and `output` when imports bind them.
- Spring Cloud Stream functional beans, where the build module (the
  directory of the nearest `pom.xml` or `build.gradle(.kts)`) depends on
  `spring-cloud-stream` or a file in it imports it: `@Bean` methods of
  configuration or component classes returning `Consumer` or `Function`
  (Kotlin function types too) are consumers, `Supplier` beans schedules
  (spec `poller`). A consumer's source is its binding's destination
  from the module's `application*.yml` or `.properties`, else
  `<bean>-in-0`; `spring.cloud.function.definition` filters them.
- AWS Lambda: `RequestHandler` and `RequestStreamHandler`
  implementations' `handleRequest` are consumers (`aws-lambda`), with the
  event type's simple name when it comes from the Lambda events library.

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
  A second pass joins commands made in other modules: commander
  `addCommand` of a command another module exports or a function of it
  returns, and yargs command modules loaded by `.command(m)` or
  `.commandDir(dir)` (not recursive unless `recurse`), nested through
  builders. A command two programs add gets a node per path, and its
  parent contains it across files. A yargs module that nothing loads, in
  a file without yargs, is no command.
- Constants, after parsing and across files: module-level consts, enums,
  `exports.X` and object members, through ES imports, `require()` and
  re-exports, and templates or `+` made only of them; a function's own
  const too.
- AWS Lambda: an export typed with an aws-lambda handler type, a
  `handler` with an aws-lambda event parameter, or one wrapped by middy,
  is a consumer (`aws-lambda`), with `Attrs["event"]` the event type.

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

Version 3 adds data flow: a reached finding says whether the entry's
input reaches the value at its line, and is an error when it does
(`code-graph-findings.md`, "Data flow").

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
- With `codeboard/110` and graph rules version 3, the counts are the
  same: forgejo 10, memos 73, owncast 8, this repository 8, argo-cd 0.
  One of forgejo's (`recreate-table`) now has a flow from the entry's
  input, none of memos's does.

## Limits

Closed in `codeboard/110`: constants in topics and specs, consumers on
fields, commands joined across files, Spring Cloud Stream functional
beans, rq, AWS Lambda handlers, typer callbacks, and data flow
(`code-graph-findings.md`, "Data flow"). What remains:

- Only string constants (and Java's integers) are resolved: numeric
  arguments (gocron `Every(n)`), list constants (`TOPICS = [...]`) and
  Python's or JavaScript's module-level variables bound more than once
  stay as written.
- A topic or queue passed into a constructor as a parameter, a consumer
  embedded in a struct (promoted `ReadMessage`) or kept on a base class
  is not followed.
- TypeScript and JavaScript Lambda handlers are found only by their
  types or middy: `serverless.yml` and SAM templates are read for Python
  only, and `module.exports = { handler }` is not taken.
- commander's executable subcommands (`.command(name, desc)` and a
  `<root>-<name>` file), yargs `.command([a, b])` arrays, a typer root
  app's own callback (its name is in `pyproject.toml`) and composed
  Spring Cloud Function definitions (`a|b`) are not joined.
- Gradle version catalogs, `bootstrap.yml` and configuration outside the
  module's `application*` files are not read for Spring Cloud Stream.
