package java

import (
	"strings"
	"testing"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract/extracttest"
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
		lst + "::consumer:Sink.INPUT Listeners.onStream":                                                          "consumer",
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
	// Lookalikes from other packages, a Micronaut @KafkaClient's @Topic and
	// test sources are not entry points.
	for k := range nodes {
		if strings.Contains(k, "/fake/") || strings.Contains(k, "src/test/") || strings.Contains(k, "StockClient") ||
			strings.Contains(k, "HelpCommand") {
			t.Errorf("unexpected entry point %s", k)
		}
	}
	if len(nodes) != 22 {
		t.Errorf("%d entry points, want 22", len(nodes))
	}
}

// TestKotlinEntryPoints: @Scheduled, @KafkaListener (also through an
// import alias) and picocli in Kotlin, and lookalikes.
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
	)
	g.WantNodes(t, map[string]string{
		jobs + "0 0 * * * Jobs.nightly":   "schedule",
		jobs + "fixedRate=5000 Jobs.poll": "schedule",
		lst + "orders Listener.onOrder":   "consumer",
		lst + "refunds Listener.onOrder":  "consumer",
		lst + "audit Listener.onAudit":    "consumer",
		cli + "pets":                      "command",
		cli + "pets sub":                  "command",
	})
	g.WantEdges(t, map[string]string{
		"src/main/kotlin/com/pets/jobs/Jobs.kt -contains-> " + jobs + "0 0 * * * Jobs.nightly": ex,
		jobs + "0 0 * * * Jobs.nightly -references-> com.pets.jobs.Jobs.nightly":               ex,
		lst + "orders Listener.onOrder -references-> com.pets.msg.Listener.onOrder":            ex,
		lst + "audit Listener.onAudit -references-> com.pets.msg.Listener.onAudit":             ex,
		cli + "pets -references-> com.pets.cli.Root.run":                                       ex,
		cli + "pets -contains-> " + cli + "pets sub":                                           ex,
		cli + "pets sub -references-> com.pets.cli.Sub.call":                                   ex,
	})
	nodes := entryNodes(g)
	for k := range nodes {
		if strings.Contains(k, "/fake/") {
			t.Errorf("unexpected entry point %s", k)
		}
	}
	if len(nodes) != 7 {
		t.Errorf("%d entry points, want 7", len(nodes))
	}
}
