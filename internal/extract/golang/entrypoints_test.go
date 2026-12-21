package golang

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract"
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
