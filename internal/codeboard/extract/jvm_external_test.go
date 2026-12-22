package extract_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
)

// JVM packages to Maven artifacts (docs/decisions/package-manifests.md):
// a Maven module and a Gradle project with a lockfile, Java and Kotlin
// imports, artifacts picked by groupId, by the roots table, and by their
// words among tied artifacts of one group.
func TestJVMExternalRefs(t *testing.T) {
	root := writeTree(t, map[string]string{
		"svc/pom.xml": `<project>
  <groupId>com.shop</groupId><artifactId>svc</artifactId><version>1.0</version>
  <dependencies>
    <dependency><groupId>org.slf4j</groupId><artifactId>slf4j-api</artifactId><version>2.0.13</version></dependency>
    <dependency><groupId>com.google.guava</groupId><artifactId>guava</artifactId><version>33.2.1-jre</version></dependency>
    <dependency><groupId>org.apache.logging.log4j</groupId><artifactId>log4j-api</artifactId><version>2.14.1</version></dependency>
    <dependency><groupId>org.apache.logging.log4j</groupId><artifactId>log4j-core</artifactId><version>2.14.1</version></dependency>
    <dependency><groupId>org.slf4j</groupId><artifactId>slf4j-simple</artifactId><version>2.0.13</version><scope>test</scope></dependency>
    <dependency><groupId>com.acme</groupId><artifactId>widgets</artifactId><version>1.0</version></dependency>
    <dependency><groupId>com.acme</groupId><artifactId>gadgets</artifactId><version>1.0</version></dependency>
    <dependency><groupId>org.postgresql</groupId><artifactId>postgresql</artifactId><version>42.7.3</version><scope>runtime</scope></dependency>
  </dependencies>
</project>
`,
		"svc/src/main/java/com/shop/svc/Orders.java": `package com.shop.svc;

import java.util.List;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import com.google.common.collect.ImmutableList;
import org.apache.logging.log4j.core.LoggerContext;
import org.apache.logging.log4j.LogManager;
import com.shop.svc.model.Order;
import com.acme.util.Tool;
import org.postgresql.Driver;

public class Orders {
    private static final Logger log = LoggerFactory.getLogger(Orders.class);

    public List<Order> all() {
        LoggerContext ctx = new LoggerContext("x");
        return ImmutableList.of();
    }
}
`,
		"svc/src/test/java/com/shop/svc/OrdersTest.java":  "package com.shop.svc;\n\nimport org.slf4j.simple.SimpleLogger;\n\nclass OrdersTest {}\n",
		"svc/src/main/java/com/shop/svc/model/Order.java": "package com.shop.svc.model;\n\npublic class Order {}\n",
		"app/build.gradle.kts": `dependencies {
    implementation("com.squareup.okhttp3:okhttp:4.12.0")
    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-core:1.8.1")
}
`,
		"app/gradle.lockfile": "com.squareup.okhttp3:okhttp:4.12.0=compileClasspath\ncom.squareup.okio:okio-jvm:3.6.0=compileClasspath\n" +
			"org.jetbrains.kotlinx:kotlinx-coroutines-core:1.8.1=compileClasspath\nempty=annotationProcessor\n",
		"app/src/main/kotlin/com/shop/app/Client.kt": `package com.shop.app

import okhttp3.OkHttpClient as Http
import okhttp3.Request
import kotlinx.coroutines.launch
import okio.Buffer

fun fetch(url: String) {
    val c = Http()
    val r = Request.Builder().url(url).build()
}
`,
	})
	g := extracttest.RunAll(t, root, languages.All()...)
	var got []string
	for _, f := range g.Files {
		for _, x := range f.ExternalRefs {
			got = append(got, strings.Join([]string{x.Src, x.Kind, x.Ecosystem, x.Package, x.Version, x.Target}, " "))
		}
	}
	slices.Sort(got)
	const orders = "svc/src/main/java/com/shop/svc/Orders.java"
	for _, w := range []string{
		orders + " imports maven org.slf4j:slf4j-api 2.0.13 org.slf4j.Logger",
		orders + " imports maven com.google.guava:guava 33.2.1-jre com.google.common.collect.ImmutableList",
		orders + " imports maven org.apache.logging.log4j:log4j-core 2.14.1 org.apache.logging.log4j.core.LoggerContext",
		orders + " imports maven org.apache.logging.log4j:log4j-api 2.14.1 org.apache.logging.log4j.LogManager",
		"com.shop.svc.Orders.log calls maven org.slf4j:slf4j-api 2.0.13 org.slf4j.LoggerFactory.getLogger",
		"com.shop.svc.Orders.all calls maven com.google.guava:guava 33.2.1-jre com.google.common.collect.ImmutableList.of",
		"app/src/main/kotlin/com/shop/app/Client.kt imports maven com.squareup.okhttp3:okhttp 4.12.0 okhttp3.OkHttpClient",
		"com.shop.app.fetch calls maven com.squareup.okhttp3:okhttp 4.12.0 okhttp3.OkHttpClient",
		"app/src/main/kotlin/com/shop/app/Client.kt imports maven org.jetbrains.kotlinx:kotlinx-coroutines-core 1.8.1 kotlinx.coroutines.launch",
		// a tie: against each artifact
		orders + " imports maven com.acme:gadgets 1.0 com.acme.util.Tool",
		orders + " imports maven com.acme:widgets 1.0 com.acme.util.Tool",
		// lock-only: okio-jvm comes with okhttp
		"app/src/main/kotlin/com/shop/app/Client.kt imports maven com.squareup.okio:okio-jvm 3.6.0 okio.Buffer",
	} {
		if !slices.Contains(got, w) {
			t.Errorf("missing %q in\n%s", w, strings.Join(got, "\n"))
		}
	}
	for _, x := range got {
		if strings.Contains(x, "java.util") || strings.Contains(x, "com.shop.svc.model") {
			t.Errorf("the JDK or the corpus is no dependency: %q", x)
		}
		if strings.HasPrefix(x, orders) && strings.Contains(x, "slf4j-simple") || strings.Contains(x, "postgresql") {
			t.Errorf("a test dependency in main code, or a runtime one: %q", x)
		}
	}
	g.WantEdges(t, map[string]string{
		orders + " -imports-> dep:maven:org.slf4j:slf4j-api":                 codegraph.ProvenanceInferred,
		orders + " -imports-> dep:maven:com.google.guava:guava":              codegraph.ProvenanceInferred,
		orders + " -imports-> dep:maven:org.apache.logging.log4j:log4j-core": codegraph.ProvenanceInferred,
		orders + " -imports-> dep:maven:org.apache.logging.log4j:log4j-api":  codegraph.ProvenanceInferred,
		orders + " -imports-> dep:maven:com.acme:widgets":                    codegraph.ProvenanceAmbiguous,
		orders + " -imports-> dep:maven:com.acme:gadgets":                    codegraph.ProvenanceAmbiguous,
	})
	g.WantEdges(t, map[string]string{
		"svc/src/test/java/com/shop/svc/OrdersTest.java -imports-> dep:maven:org.slf4j:slf4j-simple": codegraph.ProvenanceInferred,
	})
	g.NoEdges(t, orders+" -imports-> dep:maven:org.slf4j:slf4j-simple", orders+" -imports-> dep:maven:org.postgresql:postgresql")
	if err := codegraph.Validate(codegraph.IngestInput{Repo: "r", Ref: "main", Commit: strings.Repeat("a", 40),
		Extractor: "codeboard/1", Full: true, Files: g.Files}); err != nil {
		t.Fatal(err)
	}
}
