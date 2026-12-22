package analyze

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
)

// graphFindings runs every analysis over fsys and returns the graph rules'
// findings.
func graphFindings(t *testing.T, fsys fstest.MapFS) []findings.Finding {
	t.Helper()
	res, err := All(context.Background(), extract.Options{Root: "/repo", FS: fsys}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res.Runs {
		for _, f := range r.Findings {
			t.Logf("%s %s:%d %s %s: %s", r.Tool, f.Path, f.StartLine, f.Level, f.RuleID, f.Message)
		}
	}
	for _, r := range res.Runs {
		if r.Tool == GraphTool {
			return r.Findings
		}
	}
	t.Fatal("no graph run")
	return nil
}

// wantFlow checks the reached finding at path and line: whether the
// entry's input flows to it, and what its message says.
func wantFlow(t *testing.T, got []findings.Finding, path string, line int, flows bool, has string) {
	t.Helper()
	for _, f := range got {
		if f.Path != path || f.StartLine != line || !strings.HasPrefix(f.RuleID, reachesPrefix) {
			continue
		}
		if flows != (f.Level == findings.LevelError) || !strings.Contains(f.Message, has) {
			t.Errorf("%s:%d: level %s, message %q; want flows=%v and %q", path, line, f.Level, f.Message, flows, has)
		}
		return
	}
	t.Errorf("no reached finding at %s:%d", path, line)
}

const goFlowSrc = `package main

import (
	"database/sql"
	"net/http"
	"os"
	"strings"
)

var db *sql.DB

func main() {
	http.HandleFunc("/items", items)
	_ = http.ListenAndServe(":8080", nil)
}

func items(w http.ResponseWriter, r *http.Request) {
	table := r.URL.Query().Get("table")
	list(5, table)
	count()
	var b strings.Builder
	b.WriteString(r.FormValue("order"))
	order(b.String())
}

func list(limit int, t string) {
	_, _ = db.Query("SELECT * FROM " + t)
}

func count() {
	name := os.Getenv("TABLE")
	_, _ = db.Query("SELECT count(*) FROM " + name)
}

func order(by string) {
	cols := []string{"id"}
	cols = append(cols, by)
	_, _ = db.Query("SELECT * FROM t ORDER BY " + strings.Join(cols, ","))
}
`

func TestFlowGo(t *testing.T) {
	got := graphFindings(t, fstest.MapFS{
		"go.mod":  {Data: []byte("module example.com/app\n\ngo 1.24\n")},
		"main.go": {Data: []byte(goFlowSrc)},
	})
	wantFlow(t, got, "main.go", 27, true, "input flows to it from route /items: items(r) → list(t)")
	wantFlow(t, got, "main.go", 32, false, "but no entry's input was seen to flow to it")
	wantFlow(t, got, "main.go", 38, true, "items(r) → order(by)")
}

const pyFlowSrc = `import sqlite3
from flask import Flask, request

app = Flask(__name__)
db = sqlite3.connect("app.db")


@app.route("/items")
def items():
    table = request.args["table"]
    return Store().find(name=table) + fixed()


class Store:
    def find(self, name):
        parts = []
        parts.append(name)
        return db.execute("SELECT * FROM %s" % ",".join(parts))


def fixed():
    table = "items"
    return db.execute("SELECT count(*) FROM " + table.upper())
`

func TestFlowPython(t *testing.T) {
	got := graphFindings(t, fstest.MapFS{"app.py": {Data: []byte(pyFlowSrc)}})
	wantFlow(t, got, "app.py", 18, true, "items(request) → Store.find(name)")
	wantFlow(t, got, "app.py", 23, false, "no entry's input was seen")
}

const jsFlowSrc = `const { program } = require("commander");
const { exec } = require("child_process");

program.command("run <cmd>").action((cmd) => {
  run(cmd.trim());
});

program.command("ping").action(ping);

function run(cmd) {
  const arg = cmd.trim();
  exec("echo " + arg, () => {});
}

function ping(opts) {
  const host = process.env.HOST;
  exec("ping " + host, () => {});
}
`

func TestFlowJS(t *testing.T) {
	got := graphFindings(t, fstest.MapFS{"app.js": {Data: []byte(jsFlowSrc)}})
	wantFlow(t, got, "app.js", 12, true, "input flows to it from command run: run(cmd)")
	wantFlow(t, got, "app.js", 17, false, "no entry's input was seen")
}

const javaFlowSrc = `package com.shop;

import java.sql.Connection;
import java.sql.Statement;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

@RestController
public class Items {
    private Connection conn;

    @GetMapping("/items")
    public String items(@RequestParam String sort) throws Exception {
        StringBuilder sb = new StringBuilder("SELECT * FROM items ORDER BY ");
        sb.append(sort);
        query(sb.toString());
        return count();
    }

    void query(String sql) throws Exception {
        Statement st = conn.createStatement();
        st.executeQuery("SELECT * FROM (" + sql + ") q");
    }

    String count() throws Exception {
        String table = System.getenv("TABLE");
        conn.createStatement().executeQuery("SELECT count(*) FROM " + table);
        return "";
    }
}
`

func TestFlowJava(t *testing.T) {
	got := graphFindings(t, fstest.MapFS{"src/main/java/com/shop/Items.java": {Data: []byte(javaFlowSrc)}})
	wantFlow(t, got, "src/main/java/com/shop/Items.java", 23, true, "items(sort) → query(sql)")
	wantFlow(t, got, "src/main/java/com/shop/Items.java", 28, false, "no entry's input was seen")
}

func TestFlowKotlinSummary(t *testing.T) {
	src := `package com.pets

import java.sql.Connection

class Repo(private val conn: Connection) {
    fun find(limit: Int, name: String) {
        val clean = name.trim()
        conn.createStatement().executeQuery("SELECT * FROM pets WHERE name = '" + clean + "'")
        audit(who = clean, n = limit)
    }
}
`
	_, _, flows, _, err := source(context.Background(), extract.Options{FS: fstest.MapFS{"src/main/kotlin/Repo.kt": {Data: []byte(src)}}})
	if err != nil {
		t.Fatal(err)
	}
	var find *FuncFlow
	for _, ff := range flows {
		for i, fn := range ff.Funcs {
			if fn.StartLine == 6 {
				find = &ff.Funcs[i]
			}
		}
	}
	if find == nil {
		t.Fatalf("no summary of find: %+v", flows)
	}
	if strings.Join(find.Params, " ") != "limit name" || find.Arity != 2 {
		t.Errorf("params %v, arity %d", find.Params, find.Arity)
	}
	if len(find.Sinks) != 1 || find.Sinks[0].From != param(1) || find.Sinks[0].Line != 8 {
		t.Errorf("sinks %+v, want one at line 8 from name", find.Sinks)
	}
	var audit *CallFlow
	for i, c := range find.Calls {
		if c.Callee == "audit" {
			audit = &find.Calls[i]
		}
	}
	if audit == nil || audit.Named["who"] != param(1) || audit.Named["n"] != param(0) {
		t.Errorf("audit call %+v", audit)
	}
}
