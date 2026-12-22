package java

import (
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

// entryNodes are the schedule, consumer and command nodes in g.
func entryNodes(g extracttest.Graph) map[string]codegraph.Node {
	out := map[string]codegraph.Node{}
	for k, n := range g.Nodes {
		switch n.Kind {
		case "schedule", "consumer", "command":
			out[k] = n
		}
	}
	return out
}

// TestEntryPoints: Spring and Micronaut @Scheduled, Quartz jobs, Spring
// Kafka, AMQP, JMS, SQS and Cloud Stream listeners, Micronaut Kafka,
// MicroProfile @Incoming, Java Operator SDK reconcilers, picocli commands
// and Spring Boot runners, and same-named annotations from elsewhere.
func TestEntryPoints(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/entry", Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		ex    = codegraph.ProvenanceExtracted
		jobs  = "src/main/java/com/shop/jobs/Jobs.java"
		lst   = "src/main/java/com/shop/msg/Listeners.java"
		tool  = "src/main/java/com/shop/cli/Tool.java::command:tool"
		admin = "src/main/java/com/shop/cli/admin/Admin.java::command:tool admin"
		boot  = "src/main/java/com/shop/boot/Startup.java::command:"
	)
	g.WantNodes(t, map[string]string{
		jobs + "::schedule:0 3 * * * Jobs.nightly":                                                                "schedule",
		jobs + "::schedule:fixedRate=5000 Jobs.poll":                                                              "schedule",
		jobs + "::schedule:fixedDelayString=${poll.delay:PT1M} Jobs.slow":                                         "schedule",
		"src/main/java/com/shop/jobs/MnJobs.java::schedule:fixedRate=5m MnJobs.refresh":                           "schedule",
		"src/main/java/com/shop/jobs/ReportJob.java::schedule:quartz ReportJob.execute":                           "schedule",
		lst + "::consumer:orders Listeners.onOrder":                                                               "consumer",
		lst + "::consumer:refunds Listeners.onOrder":                                                              "consumer",
		lst + "::consumer:mail Listeners.onMail":                                                                  "consumer",
		lst + "::consumer:audit Listeners.onAudit":                                                                "consumer",
		lst + "::consumer:events Listeners.onEvent":                                                               "consumer",
		lst + "::consumer:input Listeners.onStream":                                                               "consumer",
		lst + "::consumer:prices Listeners.onPrice":                                                               "consumer",
		"src/main/java/com/shop/msg/PaymentHandlers.java::consumer:payments PaymentHandlers.card":                 "consumer",
		"src/main/java/com/shop/msg/Stock.java::consumer:stock StockListener.onStock":                             "consumer",
		"src/main/java/com/shop/msg/WebappReconciler.java::consumer:java-operator-sdk WebappReconciler.reconcile": "consumer",
		tool:             "command",
		admin:            "command",
		admin + " purge": "command",
		"src/main/java/com/shop/cli/admin/Rotate.java::command:tool admin rotate": "command",
		boot + "com.shop.boot.Startup":                                            "command",
		boot + "com.shop.boot.Seeds.seed":                                         "command",
	})
	g.WantEdges(t, map[string]string{
		jobs + " -contains-> " + jobs + "::schedule:0 3 * * * Jobs.nightly":                                                                                             ex,
		jobs + "::schedule:0 3 * * * Jobs.nightly -references-> com.shop.jobs.Jobs.nightly":                                                                             ex,
		"com.shop.jobs.Jobs.nightly -calls-> com.shop.jobs.Jobs.cleanup":                                                                                                ex,
		"src/main/java/com/shop/jobs/ReportJob.java::schedule:quartz ReportJob.execute -references-> com.shop.jobs.ReportJob.execute":                                   ex,
		lst + "::consumer:orders Listeners.onOrder -references-> com.shop.msg.Listeners.onOrder":                                                                        ex,
		"src/main/java/com/shop/msg/PaymentHandlers.java::consumer:payments PaymentHandlers.card -references-> com.shop.msg.PaymentHandlers.card":                       ex,
		"src/main/java/com/shop/msg/WebappReconciler.java::consumer:java-operator-sdk WebappReconciler.reconcile -references-> com.shop.msg.WebappReconciler.reconcile": ex,
		// picocli: subcommands across files and packages, a method
		// subcommand, and the call() or run() each runs.
		tool + " -references-> com.shop.cli.Tool.run":                                                                          ex,
		tool + " -contains-> " + admin:                                                                                         ex,
		admin + " -contains-> " + admin + " purge":                                                                             ex,
		admin + " -contains-> src/main/java/com/shop/cli/admin/Rotate.java::command:tool admin rotate":                         ex,
		admin + " purge -references-> com.shop.cli.admin.Admin.purge":                                                          ex,
		"src/main/java/com/shop/cli/admin/Rotate.java::command:tool admin rotate -references-> com.shop.cli.admin.Rotate.call": ex,
		// Spring Boot runners: an implementation's run and an @Bean factory.
		boot + "com.shop.boot.Startup -references-> com.shop.boot.Startup.run":                   ex,
		boot + "com.shop.boot.Seeds.seed -references-> com.shop.boot.Seeds.seed":                 ex,
		"src/main/java/com/shop/boot/Startup.java -contains-> " + boot + "com.shop.boot.Startup": ex,
	})
	nodes := entryNodes(g)
	for k, want := range map[string]string{
		jobs + "::schedule:0 3 * * * Jobs.nightly":                                      "spring",
		"src/main/java/com/shop/jobs/MnJobs.java::schedule:fixedRate=5m MnJobs.refresh": "micronaut",
		lst + "::consumer:mail Listeners.onMail":                                        "spring-rabbit",
		lst + "::consumer:prices Listeners.onPrice":                                     "microprofile-messaging",
		tool:                           "picocli",
		boot + "com.shop.boot.Startup": "spring-boot",
	} {
		if got := nodes[k].Attrs["framework"]; got != want {
			t.Errorf("%s framework = %v, want %s", k, got, want)
		}
	}
	n := nodes[jobs+"::schedule:0 3 * * * Jobs.nightly"]
	if n.Name != "nightly" || n.QualifiedName != "0 3 * * *" || n.StartLine != 8 {
		t.Errorf("schedule node = %+v", n)
	}
	if r := nodes["src/main/java/com/shop/msg/WebappReconciler.java::consumer:java-operator-sdk WebappReconciler.reconcile"]; r.Attrs["resource"] != "Webapp" {
		t.Errorf("reconciler attrs = %v", r.Attrs)
	}
	if c := nodes[admin]; c.Name != "admin" || c.QualifiedName != "tool admin" {
		t.Errorf("command node = %+v", c)
	}
	if c := nodes[boot+"com.shop.boot.Startup"]; c.Name != "Startup" || c.QualifiedName != "com.shop.boot.Startup" {
		t.Errorf("runner node = %+v", c)
	}
	// Lookalikes from other packages, a Micronaut @KafkaClient's @Topic,
	// functional beans without Spring Cloud Stream, outside a
	// configuration class or not in the function definition, and test
	// sources are not entry points.
	for k := range nodes {
		if strings.Contains(k, "/fake/") || strings.Contains(k, "src/test/") || strings.Contains(k, "StockClient") ||
			strings.Contains(k, "HelpCommand") || strings.HasPrefix(k, "nostream/") || strings.Contains(k, "unbound") {
			t.Errorf("unexpected entry point %s", k)
		}
	}
	if len(nodes) != 40 {
		t.Errorf("%d entry points, want 40", len(nodes))
	}
}

// TestEntryConstants: topics, queues, destinations and schedule specs
// that name constants resolve: a field of the class, of a class of the
// package, of an imported class, a static import, an inherited interface
// constant, concatenations of them, and Spring Cloud Stream's own
// binding names. Placeholders, non-final fields and classes outside the
// repository stay as written.
func TestEntryConstants(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/entry", Extractor{})
	const f = "src/main/java/com/shop/msg/ConstListeners.java::"
	g.WantNodes(t, map[string]string{
		f + "consumer:shop.orders ConstListeners.onOrder":       "consumer",
		f + "consumer:local ConstListeners.onOrder":             "consumer",
		f + "consumer:${app.topic} ConstListeners.onOrder":      "consumer",
		f + "consumer:mail.v2 ConstListeners.onMail":            "consumer",
		f + "consumer:prod.payments ConstListeners.onAudit":     "consumer",
		f + "consumer:input ConstListeners.onStream":            "consumer",
		f + "consumer:External.TOPIC ConstListeners.onExternal": "consumer",
		f + "consumer:Topics.MUTABLE ConstListeners.onMutable":  "consumer",
		f + "consumer:prod Inherits.onEnv":                      "consumer",
		f + "schedule:0 4 * * * ConstListeners.nightly":         "schedule",
		f + "schedule:fixedRate=300000 ConstListeners.sweep":    "schedule",
	})
	g.WantEdges(t, map[string]string{
		f + "consumer:shop.orders ConstListeners.onOrder -references-> com.shop.msg.ConstListeners.onOrder": codegraph.ProvenanceExtracted,
	})
	n := entryNodes(g)[f+"consumer:prod.payments ConstListeners.onAudit"]
	if n.Name != "onAudit" || n.QualifiedName != "prod.payments" || n.Attrs["framework"] != "spring-jms" {
		t.Errorf("consumer node = %+v", n)
	}
}

// TestStreamFunctionBeans: Spring Cloud Stream's Consumer, Function and
// Supplier beans in a module that depends on it, with destinations and
// binding names from application.yml, and not in a module that only
// imports its BOM.
func TestStreamFunctionBeans(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/entry", Extractor{})
	const (
		ex = codegraph.ProvenanceExtracted
		f  = "stream/src/main/java/com/shop/stream/StreamApp.java::"
	)
	g.WantNodes(t, map[string]string{
		f + "consumer:shop.orders StreamApp.orders":  "consumer",
		f + "consumer:shop.retries StreamApp.orders": "consumer",
		f + "consumer:raw StreamApp.enrich":          "consumer",
		f + "schedule:poller StreamApp.ticks":        "schedule",
	})
	g.WantEdges(t, map[string]string{
		f + "consumer:shop.orders StreamApp.orders -references-> com.shop.stream.StreamApp.orders": ex,
		// The lambda's calls are the bean method's.
		"com.shop.stream.StreamApp.orders -calls-> com.shop.stream.StreamApp.record":                               ex,
		"stream/src/main/java/com/shop/stream/StreamApp.java -contains-> " + f + "schedule:poller StreamApp.ticks": ex,
	})
	nodes := entryNodes(g)
	for k, want := range map[string]map[string]any{
		f + "consumer:shop.orders StreamApp.orders": {"framework": "spring-cloud-stream", "binding": "orders-in-0"},
		f + "consumer:raw StreamApp.enrich":         {"framework": "spring-cloud-stream", "binding": "enrichInput"},
		f + "schedule:poller StreamApp.ticks": {"framework": "spring-cloud-stream", "binding": "ticks-out-0",
			"destination": "clock"},
	} {
		for a, v := range want {
			if got := nodes[k].Attrs[a]; got != v {
				t.Errorf("%s %s = %v, want %v", k, a, got, v)
			}
		}
	}
	if n := nodes[f+"consumer:raw StreamApp.enrich"]; n.Name != "enrich" || n.QualifiedName != "raw" || n.StartLine != 16 {
		t.Errorf("bean node = %+v", n)
	}
}

// TestLambdaHandlers: RequestHandler and RequestStreamHandler
// implementations, with the event type when it is one of the Lambda
// events library's.
func TestLambdaHandlers(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/entry", Extractor{})
	const f = "src/main/java/com/shop/lambda/OrderHandler.java::consumer:aws-lambda "
	g.WantNodes(t, map[string]string{
		f + "OrderHandler.handleRequest": "consumer",
		f + "RawHandler.handleRequest":   "consumer",
		f + "MapHandler.handleRequest":   "consumer",
	})
	g.WantEdges(t, map[string]string{
		f + "OrderHandler.handleRequest -references-> com.shop.lambda.OrderHandler.handleRequest":  codegraph.ProvenanceExtracted,
		"com.shop.lambda.OrderHandler.handleRequest -calls-> com.shop.lambda.OrderHandler.process": codegraph.ProvenanceExtracted,
	})
	nodes := entryNodes(g)
	for k, want := range map[string]any{
		f + "OrderHandler.handleRequest": "SQSEvent",
		f + "RawHandler.handleRequest":   nil,
		f + "MapHandler.handleRequest":   nil,
	} {
		n := nodes[k]
		if n.Attrs["event"] != want || n.Attrs["framework"] != "aws-lambda" || n.QualifiedName != "aws-lambda" {
			t.Errorf("%s = %+v, want event %v", k, n, want)
		}
	}
}

// TestKotlinEntryPoints: @Scheduled, @KafkaListener (also through an
// import alias) and picocli in Kotlin, constants in their arguments
// (object, companion and top-level const vals, string templates),
// Spring Cloud Stream function beans, Lambda handlers, and lookalikes.
func TestKotlinEntryPoints(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/ktentry", Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	const (
		ex   = codegraph.ProvenanceExtracted
		jobs = "src/main/kotlin/com/pets/jobs/Jobs.kt::schedule:"
		lst  = "src/main/kotlin/com/pets/msg/Listener.kt::consumer:"
		cli  = "src/main/kotlin/com/pets/cli/Cli.kt::command:"
		ct   = "src/main/kotlin/com/pets/msg/ConstListener.kt::"
		st   = "src/main/kotlin/com/pets/stream/Streams.kt::"
	)
	g.WantNodes(t, map[string]string{
		jobs + "0 0 * * * Jobs.nightly":   "schedule",
		jobs + "fixedRate=5000 Jobs.poll": "schedule",
		lst + "orders Listener.onOrder":   "consumer",
		lst + "refunds Listener.onOrder":  "consumer",
		lst + "audit Listener.onAudit":    "consumer",
		cli + "pets":                      "command",
		cli + "pets sub":                  "command",
		// Constants: an object's, a companion's built from an imported
		// top-level one, a concatenation; a plain val and a placeholder
		// stay as written.
		ct + "consumer:pets.orders ConstListener.onOrder":       "consumer",
		ct + "consumer:pets.audit ConstListener.onOrder":        "consumer",
		ct + "consumer:${app.topic} ConstListener.onOrder":      "consumer",
		ct + "consumer:pets.refunds ConstListener.onRefund":     "consumer",
		ct + "consumer:Topics.NOT_CONST ConstListener.onRefund": "consumer",
		ct + "schedule:0 0 * * * * ConstListener.hourly":        "schedule",
		// Function beans, Spring Cloud Stream in build.gradle.kts, a
		// destination from application.properties.
		st + "consumer:pets.events Streams.pets":                                                "consumer",
		st + "consumer:audit-in-0 Streams.audit":                                                "consumer",
		st + "schedule:poller Streams.clock":                                                    "schedule",
		"src/main/kotlin/com/pets/lambda/Handler.kt::consumer:aws-lambda Handler.handleRequest": "consumer",
	})
	g.WantEdges(t, map[string]string{
		"src/main/kotlin/com/pets/jobs/Jobs.kt -contains-> " + jobs + "0 0 * * * Jobs.nightly": ex,
		jobs + "0 0 * * * Jobs.nightly -references-> com.pets.jobs.Jobs.nightly":               ex,
		lst + "orders Listener.onOrder -references-> com.pets.msg.Listener.onOrder":            ex,
		lst + "audit Listener.onAudit -references-> com.pets.msg.Listener.onAudit":             ex,
		cli + "pets -references-> com.pets.cli.Root.run":                                       ex,
		cli + "pets -contains-> " + cli + "pets sub":                                           ex,
		cli + "pets sub -references-> com.pets.cli.Sub.call":                                   ex,
		st + "consumer:pets.events Streams.pets -references-> com.pets.stream.Streams.pets":    ex,
		"com.pets.stream.Streams.pets -calls-> com.pets.stream.Streams.handle":                 ex,
	})
	nodes := entryNodes(g)
	for k := range nodes {
		if strings.Contains(k, "/fake/") || strings.Contains(k, "noop") {
			t.Errorf("unexpected entry point %s", k)
		}
	}
	if b := nodes[st+"consumer:pets.events Streams.pets"].Attrs["binding"]; b != "pets-in-0" {
		t.Errorf("binding = %v", b)
	}
	if ev := nodes["src/main/kotlin/com/pets/lambda/Handler.kt::consumer:aws-lambda Handler.handleRequest"].Attrs["event"]; ev != "S3Event" {
		t.Errorf("event = %v", ev)
	}
	if len(nodes) != 17 {
		t.Errorf("%d entry points, want 17", len(nodes))
	}
}
