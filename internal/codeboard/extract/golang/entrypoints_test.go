package golang

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

const entriesSrc = `package jobs

import (
	"context"

	"cloud.google.com/go/pubsub"
	"github.com/IBM/sarama"
	"github.com/hibiken/asynq"
	"github.com/nats-io/nats.go"
	"github.com/robfig/cron/v3"
	"github.com/segmentio/kafka-go"
	"github.com/urfave/cli/v2"
	"k8s.io/client-go/tools/cache"
	ctrl "sigs.k8s.io/controller-runtime"
)

type cleanup struct{}

func (cleanup) Run() { sweep() }

func sweep() {}

func onOrder(m *nats.Msg) {}

func sendEmail(ctx context.Context, t *asynq.Task) error { return nil }

func Start(c *cron.Cron, nc *nats.Conn, mux *asynq.ServeMux, client *pubsub.Client) {
	c.AddFunc("@every 1h", sweep)
	c.AddJob("0 3 * * *", cleanup{})
	nc.Subscribe("orders.created", onOrder)
	nc.QueueSubscribe("orders.paid", "workers", func(m *nats.Msg) { sweep() })
	mux.HandleFunc("email:send", sendEmail)
	client.Subscription("audit").Receive(context.Background(), func(ctx context.Context, m *pubsub.Message) { sweep() })
	_ = cache.ResourceEventHandlerFuncs{AddFunc: onAdd, DeleteFunc: onDelete}
}

var Migrate = &cli.Command{Name: "migrate", Usage: "x", Action: runMigrate}

func Commands() []*cli.Command {
	return []*cli.Command{{Name: "gc", Action: func(c *cli.Context) error { sweep(); return nil }}}
}

func runMigrate(c *cli.Context) error { return nil }

func onAdd(obj any)    {}
func onDelete(obj any) {}

func Pull(ctx context.Context) {
	r := kafka.NewReader(kafka.ReaderConfig{Topic: "events"})
	for {
		m, _ := r.ReadMessage(ctx)
		_ = m
	}
}

type handler struct{}

func (handler) Setup(sarama.ConsumerGroupSession) error   { return nil }
func (handler) Cleanup(sarama.ConsumerGroupSession) error { return nil }
func (handler) ConsumeClaim(s sarama.ConsumerGroupSession, c sarama.ConsumerGroupClaim) error {
	sweep()
	return nil
}

type FooReconciler struct{}

func (r *FooReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	return ctrl.Result{}, nil
}
`

// Lookalikes: the same method names without the frameworks' imports.
const lookalikeSrc = `package other

type bus struct{}

func (bus) Subscribe(s string, f func()) {}
func (bus) AddFunc(s string, f func())   {}
func (bus) ReadMessage() {}

func h() {}

func Wire(b bus) {
	b.Subscribe("x", h)
	b.AddFunc("@daily", h)
	b.ReadMessage()
}

type R struct{}

func (R) Reconcile(a, b int) (int, error) { return 0, nil }
`

func TestEntryPoints(t *testing.T) {
	fsys := fstest.MapFS{
		"go.mod":         {Data: []byte("module example.com/m\n")},
		"jobs/jobs.go":   {Data: []byte(entriesSrc)},
		"other/other.go": {Data: []byte(lookalikeSrc)},
		"jobs/jobs_test.go": {Data: []byte("package jobs\n\nimport \"github.com/robfig/cron/v3\"\n\n" +
			"func TestX(c *cron.Cron) { c.AddFunc(\"@daily\", sweep) }\n")},
	}
	files, warnings, err := Extractor{}.Extract(context.Background(), extract.Options{FS: fsys})
	if err != nil || len(warnings) > 0 {
		t.Fatalf("err %v, warnings %v", err, warnings)
	}
	nodes := map[string]codegraph.Node{}
	refs := map[string][]string{}
	for _, f := range files {
		for _, n := range f.Nodes {
			if n.Kind == extract.ScheduleKind || n.Kind == extract.ConsumerKind || n.Kind == extract.CommandKind {
				nodes[n.Key] = n
			}
		}
		for _, e := range f.Edges {
			if e.Kind == "references" || e.Kind == "calls" {
				refs[e.Src] = append(refs[e.Src], e.Dst)
			}
		}
	}
	want := map[string]struct {
		kind, framework string
		runs            []string
	}{
		"jobs::schedule:@every 1h sweep":                                  {extract.ScheduleKind, "cron", []string{"jobs::sweep"}},
		"jobs::schedule:0 3 * * * cleanup{}":                              {extract.ScheduleKind, "cron", []string{"jobs::cleanup.Run"}},
		"jobs::consumer:orders.created onOrder":                           {extract.ConsumerKind, "nats", []string{"jobs::onOrder"}},
		"jobs::consumer:orders.paid Start.func1":                          {extract.ConsumerKind, "nats", []string{"jobs::sweep"}},
		"jobs::consumer:email:send sendEmail":                             {extract.ConsumerKind, "asynq", []string{"jobs::sendEmail"}},
		"jobs::consumer:audit Start.func2":                                {extract.ConsumerKind, "pubsub", []string{"jobs::sweep"}},
		"jobs::consumer:informer onAdd,onDelete":                          {extract.ConsumerKind, "informer", []string{"jobs::onAdd", "jobs::onDelete"}},
		"jobs::command:migrate":                                           {extract.CommandKind, "urfave-cli", []string{"jobs::runMigrate"}},
		"jobs::command:gc":                                                {extract.CommandKind, "urfave-cli", []string{"jobs::sweep"}},
		"jobs::consumer:events Pull":                                      {extract.ConsumerKind, "kafka", []string{"jobs::Pull"}},
		"jobs::consumer:kafka handler.ConsumeClaim":                       {extract.ConsumerKind, "sarama", []string{"jobs::handler.ConsumeClaim"}},
		"jobs::consumer:controller FooReconciler FooReconciler.Reconcile": {extract.ConsumerKind, "controller-runtime", []string{"jobs::FooReconciler.Reconcile"}},
	}
	for key, w := range want {
		n, ok := nodes[key]
		if !ok {
			t.Errorf("no %s", key)
			continue
		}
		if n.Kind != w.kind || n.Attrs["framework"] != w.framework {
			t.Errorf("%s: %+v", key, n)
		}
		for _, r := range w.runs {
			if !slices.Contains(refs[key], r) {
				t.Errorf("%s does not reference %s: %v", key, r, refs[key])
			}
		}
		delete(nodes, key)
	}
	for key := range nodes {
		t.Errorf("unexpected entry point %s", key)
	}
	for src, dsts := range refs {
		for _, d := range dsts {
			if strings.Contains(d, "::consumer:") && strings.HasPrefix(src, "other::") {
				t.Errorf("lookalike %s registers %s", src, d)
			}
		}
	}
}

// entryNodes extracts fsys and returns its entry-point nodes and each
// node's references and calls.
func entryNodes(t *testing.T, fsys fstest.MapFS) (map[string]codegraph.Node, map[string][]string) {
	t.Helper()
	files, warnings, err := Extractor{}.Extract(context.Background(), extract.Options{FS: fsys})
	if err != nil || len(warnings) > 0 {
		t.Fatalf("err %v, warnings %v", err, warnings)
	}
	nodes := map[string]codegraph.Node{}
	refs := map[string][]string{}
	for _, f := range files {
		for _, n := range f.Nodes {
			if n.Kind == extract.ScheduleKind || n.Kind == extract.ConsumerKind || n.Kind == extract.CommandKind {
				nodes[n.Key] = n
			}
		}
		for _, e := range f.Edges {
			if e.Kind == "references" || e.Kind == "calls" {
				refs[e.Src] = append(refs[e.Src], e.Dst)
			}
		}
	}
	return nodes, refs
}

const subjectsSrc = `package subjects

const (
	Orders = "orders.created"
	Prefix = "billing."
)
`

// Constants in specs and subjects, consumers kept on struct fields, and
// AWS Lambda handlers.
const resolvedSrc = `package svc

import (
	"context"
	"fmt"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-lambda-go/lambda"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	ckafka "github.com/confluentinc/confluent-kafka-go/v2/kafka"
	"github.com/go-co-op/gocron/v2"
	"github.com/nats-io/nats.go"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/robfig/cron/v3"
	"github.com/segmentio/kafka-go"

	"example.com/m/subjects"
)

const (
	spec     = "@every 1h"
	topic    = "orders"
	queueURL = "https://sqs.us-east-1.amazonaws.com/1/jobs"
)

func sweep()              {}
func onOrder(m *nats.Msg) {}

func Start(c *cron.Cron, nc *nats.Conn, s gocron.Scheduler, d string) {
	c.AddFunc(spec, sweep)
	c.AddFunc(fmt.Sprintf("@every %s", d), sweep)
	nc.Subscribe(subjects.Orders, onOrder)
	nc.Subscribe(subjects.Prefix+"paid", onOrder)
	s.NewJob(gocron.CronJob(spec, false), gocron.NewTask(sweep))
}

// A reader constructed in a literal.
type Reader struct{ r *kafka.Reader }

func NewReader() *Reader {
	return &Reader{r: kafka.NewReader(kafka.ReaderConfig{Topic: topic + ".v1"})}
}

func (x *Reader) Run(ctx context.Context) {
	for {
		m, _ := x.r.FetchMessage(ctx)
		_ = m
	}
}

// A reader assigned to the field, read in another file.
type Tailer struct{ r *kafka.Reader }

func NewTailer() *Tailer {
	t := &Tailer{}
	t.r = kafka.NewReader(kafka.ReaderConfig{Topic: subjects.Orders})
	return t
}

// A reader whose topic is not known.
type Late struct{ r *kafka.Reader }

func NewLate(cfg kafka.ReaderConfig) *Late { return &Late{r: kafka.NewReader(cfg)} }

func (l *Late) Run(ctx context.Context) { l.r.ReadMessage(ctx) }

// A confluent consumer subscribed through a local variable.
type Consumer struct{ c *ckafka.Consumer }

func NewConsumer() (*Consumer, error) {
	c, err := ckafka.NewConsumer(&ckafka.ConfigMap{})
	if err != nil {
		return nil, err
	}
	c.SubscribeTopics([]string{"payments"}, nil)
	return &Consumer{c: c}, nil
}

func (x *Consumer) Run() {
	for {
		x.c.ReadMessage(-1)
	}
}

// A confluent consumer subscribed on the field.
type Billing struct{ c *ckafka.Consumer }

func (b *Billing) Open() {
	b.c, _ = ckafka.NewConsumer(nil)
	b.c.SubscribeTopics([]string{subjects.Prefix + "invoices"}, nil)
}

func (b *Billing) Poll() {
	for {
		b.c.ReadMessage(-1)
	}
}

// An SQS client whose queue URL is a field set to a constant.
type Queue struct {
	client *sqs.Client
	url    string
}

func NewQueue(c *sqs.Client) *Queue { return &Queue{client: c, url: queueURL} }

func (q *Queue) Drain(ctx context.Context) {
	q.client.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{QueueUrl: aws.String(q.url)})
}

// An amqp channel consuming the queue a field names.
type Rabbit struct {
	ch    *amqp.Channel
	queue string
}

func Dial(conn *amqp.Connection) *Rabbit {
	ch, _ := conn.Channel()
	return &Rabbit{ch: ch, queue: "emails"}
}

func (r *Rabbit) Listen() {
	msgs, _ := r.ch.Consume(r.queue, "", true, false, false, false, nil)
	for range msgs {
	}
}

// Lookalike: a field of another type with a ReadMessage method, in a
// file that imports kafka-go.
type tape struct{}

func (tape) ReadMessage(ctx context.Context) {}

type Fake struct{ t tape }

func (f *Fake) Run(ctx context.Context) { f.t.ReadMessage(ctx) }

func handle(ctx context.Context, e events.SQSEvent) error         { return nil }
func handle2(ctx context.Context, e *events.KinesisEvent) error   { return nil }

type api struct{}

func (api) Serve(ctx context.Context, r *events.APIGatewayProxyRequest) (events.APIGatewayProxyResponse, error) {
	return events.APIGatewayProxyResponse{}, nil
}

type invoker struct{}

func (invoker) Invoke(ctx context.Context, b []byte) ([]byte, error) { sweep(); return nil, nil }

// Lookalike: a Start method that is not lambda's.
type server struct{}

func (server) Start(h any) {}

func Lambda(a api, srv server, which int) {
	switch which {
	case 0:
		lambda.Start(handle)
	case 1:
		lambda.StartWithOptions(a.Serve, lambda.WithContext(context.Background()))
	case 2:
		lambda.Start(func(ctx context.Context, e events.SNSEvent) { sweep() })
	case 3:
		lambda.StartHandler(invoker{})
	case 4:
		lambda.StartHandler(lambda.NewHandler(handle2))
	case 5:
		srv.Start(handle)
	}
}
`

const tailerRunSrc = `package svc

import "context"

func (t *Tailer) Loop(ctx context.Context) {
	for {
		t.r.ReadMessage(ctx)
	}
}
`

// Lookalike: a package named kafka that is not kafka-go.
const fakeKafkaSrc = `package kafka

type Reader struct{}

func (*Reader) ReadMessage() {}
`

const fakeKafkaUserSrc = `package lookalike

import "example.com/m/kafka"

type W struct{ r *kafka.Reader }

func New() *W { return &W{r: &kafka.Reader{}} }

func (w *W) Run() { w.r.ReadMessage() }
`

func TestEntryPointsResolved(t *testing.T) {
	nodes, refs := entryNodes(t, fstest.MapFS{
		"go.mod":                 {Data: []byte("module example.com/m\n")},
		"subjects/subjects.go":   {Data: []byte(subjectsSrc)},
		"svc/svc.go":             {Data: []byte(resolvedSrc)},
		"svc/run.go":             {Data: []byte(tailerRunSrc)},
		"kafka/kafka.go":         {Data: []byte(fakeKafkaSrc)},
		"lookalike/lookalike.go": {Data: []byte(fakeKafkaUserSrc)},
	})
	want := map[string]struct {
		kind, framework, event string
		runs                   []string
	}{
		"svc::schedule:@every 1h sweep":                                        {extract.ScheduleKind, "cron", "", []string{"svc::sweep"}},
		`svc::schedule:fmt.Sprintf("@every %s", d) sweep`:                      {extract.ScheduleKind, "cron", "", []string{"svc::sweep"}},
		`svc::schedule:gocron.CronJob("@every 1h", false) sweep`:               {extract.ScheduleKind, "gocron", "", []string{"svc::sweep"}},
		"svc::consumer:orders.created onOrder":                                 {extract.ConsumerKind, "nats", "", []string{"svc::onOrder"}},
		"svc::consumer:billing.paid onOrder":                                   {extract.ConsumerKind, "nats", "", []string{"svc::onOrder"}},
		"svc::consumer:orders.v1 Reader.Run":                                   {extract.ConsumerKind, "kafka", "", []string{"svc::Reader.Run"}},
		"svc::consumer:orders.created Tailer.Loop":                             {extract.ConsumerKind, "kafka", "", []string{"svc::Tailer.Loop"}},
		"svc::consumer:kafka Late.Run":                                         {extract.ConsumerKind, "kafka", "", []string{"svc::Late.Run"}},
		"svc::consumer:payments Consumer.Run":                                  {extract.ConsumerKind, "kafka", "", []string{"svc::Consumer.Run"}},
		"svc::consumer:billing.invoices Billing.Poll":                          {extract.ConsumerKind, "kafka", "", []string{"svc::Billing.Poll"}},
		"svc::consumer:https://sqs.us-east-1.amazonaws.com/1/jobs Queue.Drain": {extract.ConsumerKind, "sqs", "", []string{"svc::Queue.Drain"}},
		"svc::consumer:emails Rabbit.Listen":                                   {extract.ConsumerKind, "amqp", "", []string{"svc::Rabbit.Listen"}},
		"svc::consumer:aws-lambda handle":                                      {extract.ConsumerKind, "aws-lambda", "SQSEvent", []string{"svc::handle"}},
		"svc::consumer:aws-lambda Serve":                                       {extract.ConsumerKind, "aws-lambda", "APIGatewayProxyRequest", []string{"svc::api.Serve"}},
		"svc::consumer:aws-lambda Lambda.func1":                                {extract.ConsumerKind, "aws-lambda", "SNSEvent", []string{"svc::sweep"}},
		"svc::consumer:aws-lambda invoker{}":                                   {extract.ConsumerKind, "aws-lambda", "", []string{"svc::invoker.Invoke"}},
		"svc::consumer:aws-lambda handle2":                                     {extract.ConsumerKind, "aws-lambda", "KinesisEvent", []string{"svc::handle2"}},
	}
	for key, w := range want {
		n, ok := nodes[key]
		if !ok {
			t.Errorf("no %s", key)
			continue
		}
		if n.Kind != w.kind || n.Attrs["framework"] != w.framework {
			t.Errorf("%s: %+v", key, n)
		}
		if ev, _ := n.Attrs["event"].(string); ev != w.event {
			t.Errorf("%s: event %q, want %q", key, ev, w.event)
		}
		if w.framework == "aws-lambda" && n.QualifiedName != "aws-lambda" {
			t.Errorf("%s: qualified %q", key, n.QualifiedName)
		}
		for _, r := range w.runs {
			if !slices.Contains(refs[key], r) {
				t.Errorf("%s does not reference %s: %v", key, r, refs[key])
			}
		}
		delete(nodes, key)
	}
	for key := range nodes {
		t.Errorf("unexpected entry point %s", key)
	}
}
