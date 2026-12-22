package analyze

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
)

// Fixtures mark each line that must be reported with "want: rule" (or
// "suppressed: rule" for a finding a comment suppresses); every other
// line, the safe variants among them, must not be.

const pyFixture = `import os
import subprocess
import pickle
import yaml
import requests
import ssl
import shlex
from subprocess import check_output as co

TABLE = "users"

def run(cmd, host, uid, data):
    subprocess.run("ls " + cmd, shell=True)  # want: shell-command-built
    subprocess.run(cmd, shell=True)  # want: shell-command-built
    subprocess.run("ls -l", shell=True)
    subprocess.run(["ls", cmd])
    subprocess.run(["ls", "-l"], shell=True)
    co(f"ping {host}", shell=True)  # want: shell-command-built
    co(f"ping {TABLE}", shell=True)
    os.system(f"rm -rf {cmd}")  # want: shell-command-built
    os.system("make")
    os.system("rm -rf " + shlex.quote(cmd))
    os.system(f"rm -rf {shlex.quote(cmd)}")
    os.system("make " + ("all" if host else "clean"))
    os.popen(cmd)  # want: shell-command-built
    eval(data)  # want: code-eval
    eval("1 + 2")
    exec(compile(data, "x", "exec"))  # want: code-eval
    yaml.load(data)  # want: unsafe-deserialization
    yaml.load(data, Loader=yaml.Loader)  # want: unsafe-deserialization
    yaml.load(data, Loader=yaml.SafeLoader)
    yaml.load(data, yaml.CSafeLoader)
    yaml.safe_load(data)
    pickle.loads(data)  # want: unsafe-deserialization
    requests.get(host, verify=False)  # want: tls-insecure-skip-verify
    requests.get(host, verify=True)
    requests.get(host)
    ctx = ssl.create_default_context()
    ctx.verify_mode = ssl.CERT_NONE  # want: tls-insecure-skip-verify
    cur.execute(f"SELECT * FROM t WHERE id = {uid}")  # want: sql-string-built
    cur.execute("SELECT * FROM t WHERE id = %s" % uid)  # want: sql-string-built
    cur.execute("SELECT * FROM t WHERE id = {}".format(uid))  # want: sql-string-built
    cur.executemany("DELETE FROM " + TABLE + " WHERE id = " + uid, [])  # want: sql-string-built
    cur.execute("SELECT * FROM t WHERE id = %s", (uid,))
    cur.execute(f"SELECT * FROM {TABLE} WHERE id = %s", (uid,))
    cur.execute("SELECT * FROM " + TABLE)
    cur.execute(f"hello {uid}")
    os.system(cmd)  # nosec  suppressed: shell-command-built
    eval(data)  # noqa  suppressed: code-eval
    eval(data)  # noqa: E501  want: code-eval
    eval(data)  # nolint:code-eval  suppressed: code-eval
    eval(data)  # pylint: disable=eval-used  suppressed: code-eval
    eval(data)  # noqa: S307  suppressed: code-eval

def ruamel_style(yaml, data):
    return yaml.load(data)
`

const pyNotImported = `def f(data):
    pickle.loads(data)
    os.system(data)

def eval(x):
    return x

eval(input())
`

const jsFixture = `const cp = require("child_process");
const { execSync, exec: run } = require("node:child_process");
import { exec as ex } from "child_process";

export function f(dir, id, body, db, prisma, sql) {
  eval(body); // want: code-eval
  eval("1 + 1");
  new Function("a", body); // want: code-eval
  new Function("a", "return a");
  cp.exec("ls " + dir); // want: shell-command-built
  execSync(` + "`ls ${dir}`" + `); // want: shell-command-built
  run(` + "`ls ${dir}`" + `); // want: shell-command-built
  ex("ls " + dir); // want: shell-command-built
  cp.exec("ls -l");
  cp.exec(dir);
  /abc/.exec(dir + "x");
  const agent = { rejectUnauthorized: false }; // want: tls-insecure-skip-verify
  const ok = { rejectUnauthorized: true };
  process.env.NODE_TLS_REJECT_UNAUTHORIZED = "0"; // want: tls-insecure-skip-verify
  process.env["NODE_TLS_REJECT_UNAUTHORIZED"] = "1";
  db.query(` + "`SELECT * FROM t WHERE id = ${id}`" + `); // want: sql-string-built
  db.query("SELECT * FROM t WHERE id = " + id); // want: sql-string-built
  prisma.$queryRawUnsafe(` + "`SELECT * FROM t WHERE id = ${id}`" + `); // want: sql-string-built
  db.query(sql` + "`SELECT * FROM t WHERE id = ${id}`" + `);
  db.query("SELECT * FROM t WHERE id = $1", [id]);
  db.query(` + "`SELECT * FROM ${TABLE}`" + `);
  eval(body); // eslint-disable-line no-console  want: code-eval
  eval(body); // eslint-disable-line no-eval -- trusted  suppressed: code-eval
  // eslint-disable-next-line no-eval
  eval(body); // suppressed: code-eval
  eval(` + "`import(${JSON.stringify(body)})`" + `);
  execSync(` + "`yarn config get ${body ? \"globalFolder\" : \"cacheFolder\"}`" + `);
  eval(body); // NOSONAR  suppressed: code-eval
}
`

const javaFixture = `import javax.net.ssl.*;

class A implements X509TrustManager {
  void f(Statement st, String d, String id, Connection c) throws Exception {
    Runtime.getRuntime().exec("ls " + d); // want: shell-command-built
    Runtime.getRuntime().exec(new String[]{"ls", d});
    Runtime.getRuntime().exec("ls");
    new ProcessBuilder("sh", "-c", "ls " + d); // want: shell-command-built
    new ProcessBuilder("ls", d);
    st.executeQuery("SELECT * FROM t WHERE id = " + id); // want: sql-string-built
    st.execute(String.format("DELETE FROM t WHERE id = %s", id)); // want: sql-string-built
    st.executeQuery("SELECT * FROM t WHERE id = " + MAX_ID);
    c.prepareStatement("SELECT * FROM t WHERE id = ?");
    executor.execute(task);
    log.execute("hello " + id);
    conn.setHostnameVerifier((h, s) -> true); // want: tls-insecure-skip-verify
    conn.setHostnameVerifier((h, s) -> h.equals("example.com"));
    HttpClients.custom().setSSLHostnameVerifier(NoopHostnameVerifier.INSTANCE); // want: tls-insecure-skip-verify
  }
  public void checkClientTrusted(X509Certificate[] c, String a) { }
  public void checkServerTrusted(X509Certificate[] c, String a) { } // want: tls-insecure-skip-verify
  public X509Certificate[] getAcceptedIssuers() { return null; }
}

class B implements X509TrustManager {
  public void checkServerTrusted(X509Certificate[] c, String a) throws CertificateException {
    delegate.checkServerTrusted(c, a);
  }
}

class V implements HostnameVerifier {
  public boolean verify(String h, SSLSession s) { return true; } // want: tls-insecure-skip-verify
}

class W implements HostnameVerifier {
  public boolean verify(String h, SSLSession s) { return h.equals(expected); }
}
`

const kotlinFixture = `fun f(st: Statement, d: String, id: String, b: OkHttpClient.Builder) {
  Runtime.getRuntime().exec("ls $d") // want: shell-command-built
  Runtime.getRuntime().exec("ls")
  st.executeQuery("SELECT * FROM t WHERE id = " + id) // want: sql-string-built
  st.executeQuery("SELECT * FROM t WHERE id = ${id}") // want: sql-string-built
  st.executeQuery("SELECT * FROM t WHERE id = ?")
  st.executeQuery("SELECT * FROM $TABLE")
  b.hostnameVerifier { _, _ -> true } // want: tls-insecure-skip-verify
  b.hostnameVerifier { h, _ -> h == "example.com" }
  val v = HostnameVerifier { _, _ -> true } // want: tls-insecure-skip-verify
}

class T : X509TrustManager {
  override fun checkServerTrusted(chain: Array<X509Certificate>, authType: String) {} // want: tls-insecure-skip-verify
  override fun checkClientTrusted(chain: Array<X509Certificate>, authType: String) {}
}

class U : X509TrustManager {
  override fun checkServerTrusted(chain: Array<X509Certificate>, authType: String) {
    delegate.checkServerTrusted(chain, authType)
  }
}

class H : HostnameVerifier {
  override fun verify(h: String?, s: SSLSession?): Boolean = true // want: tls-insecure-skip-verify
}

class I : HostnameVerifier {
  override fun verify(h: String?, s: SSLSession?): Boolean { return h == "example.com" }
}
`

const csFixture = `class A {
  void F(string id, SqlConnection conn, HttpClientHandler h, AppDb db) {
    var a = new SqlCommand("SELECT * FROM t WHERE id = " + id, conn); // want: sql-string-built
    var b = new SqlCommand("SELECT * FROM t WHERE id = @id", conn);
    a.CommandText = $"DELETE FROM t WHERE id = {id}"; // want: sql-string-built
    a.CommandText = string.Format("DELETE FROM t WHERE id = {0}", id); // want: sql-string-built
    a.CommandText = $"DELETE FROM t";
    var c = new SqlCommand { CommandText = "SELECT * FROM t WHERE id = " + id }; // want: sql-string-built
    db.Database.ExecuteSqlRaw($"DELETE FROM t WHERE id = {id}"); // want: sql-string-built
    db.Database.ExecuteSqlInterpolated($"DELETE FROM t WHERE id = {id}");
    ServicePointManager.ServerCertificateValidationCallback += (s, c, ch, e) => true; // want: tls-insecure-skip-verify
    h.ServerCertificateCustomValidationCallback = (m, c, ch, e) => { return true; }; // want: tls-insecure-skip-verify
    h.ServerCertificateCustomValidationCallback = HttpClientHandler.DangerousAcceptAnyServerCertificateValidator; // want: tls-insecure-skip-verify
    h.ServerCertificateCustomValidationCallback = (m, c, ch, e) => e == SslPolicyErrors.None;
  }
}
`

const rustFixture = `fn client() -> Client {
    Client::builder().danger_accept_invalid_certs(true).build().unwrap() // want: tls-insecure-skip-verify
}

fn other(insecure: bool) -> Client {
    Client::builder().danger_accept_invalid_hostnames(insecure).danger_accept_invalid_certs(false).build().unwrap()
}

#[cfg(test)]
mod tests {
    fn f() { Client::builder().danger_accept_invalid_certs(true); }
}
`

const bashFixture = `#!/bin/bash
eval "$cmd" # want: code-eval
eval "$(ssh-agent -s)"
eval set -- "$OPTS"
eval "set -- $parsed_opts"
eval "echo hello"
curl -fsSL https://example.com/install.sh | sh # want: pipe-to-shell
wget -qO- https://example.com/i | sudo -E bash - # want: pipe-to-shell
bash <(curl -s https://example.com/i) # want: pipe-to-shell
sh -c "$(curl -fsSL https://example.com/i)" # want: pipe-to-shell
curl -fsSL https://example.com/x | tar xz
curl -o install.sh https://example.com/i
`

var wantRE = regexp.MustCompile(`(want|suppressed): ([a-z-]+)`)

func TestSource(t *testing.T) {
	const evalPy = "def f(x):\n    eval(x)\n"
	fsys := fstest.MapFS{
		"app/app.py":           {Data: []byte(pyFixture)},
		"app/plain.py":         {Data: []byte(pyNotImported)},
		"web/app.ts":           {Data: []byte(jsFixture)},
		"web/app.jsx":          {Data: []byte(jsFixture)},
		"src/main/java/A.java": {Data: []byte(javaFixture)},
		"src/main/kotlin/A.kt": {Data: []byte(kotlinFixture)},
		"App/A.cs":             {Data: []byte(csFixture)},
		"src/lib.rs":           {Data: []byte(rustFixture)},
		"scripts/install.sh":   {Data: []byte(bashFixture)},
		"bin/setup":            {Data: []byte(bashFixture)},
		// Test files, generated and minified files are skipped.
		"app/test_app.py":           {Data: []byte(evalPy)},
		"app/app_test.py":           {Data: []byte(evalPy)},
		"tests/helpers.py":          {Data: []byte(evalPy)},
		"web/app.test.ts":           {Data: []byte("eval(x);\n")},
		"web/__tests__/a.js":        {Data: []byte("eval(x);\n")},
		"web/app.spec.js":           {Data: []byte("eval(x);\n")},
		"web/app.min.js":            {Data: []byte("eval(x);\n")},
		"web/bundle.js":             {Data: []byte("eval(x);" + strings.Repeat("var a=1;", 400) + "\n")},
		"src/test/java/ATest.java":  {Data: []byte(javaFixture)},
		"src/main/java/AIT.java":    {Data: []byte(javaFixture)},
		"App.Tests/A.cs":            {Data: []byte(csFixture)},
		"App/ATests.cs":             {Data: []byte(csFixture)},
		"App/A.Designer.cs":         {Data: []byte(csFixture)},
		"tests/it.rs":               {Data: []byte(rustFixture)},
		"scripts/install_test.sh":   {Data: []byte(bashFixture)},
		"gradlew":                   {Data: []byte(bashFixture)},
		"gen/gen.py":                {Data: []byte("# Code generated by x. DO NOT EDIT.\n" + evalPy)},
		"node_modules/x/index.js":   {Data: []byte("eval(x);\n")},
		"README":                    {Data: []byte("eval \"$x\"\n")},
		"web/types.d.ts":            {Data: []byte("declare function f(): void;\n")},
		"third_party/x/install.sh":  {Data: []byte(bashFixture)},
		"app/settings_test_data.py": {Data: []byte("x = 1\n")},
	}
	got, files, warnings, err := Source(context.Background(), extract.Options{Root: "/repo", FS: fsys})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range warnings {
		t.Errorf("warning: %s", w)
	}
	// app.py, plain.py, app.ts, app.jsx, A.java, A.kt, A.cs, lib.rs,
	// install.sh, setup, settings_test_data.py.
	if files != 11 {
		t.Errorf("analysed %d files, want 11", files)
	}
	type key struct {
		path string
		line int
		rule string
	}
	want := map[key]bool{} // -> suppressed
	for p, f := range fsys {
		if !strings.HasPrefix(p, "app/app.py") && p != "web/app.ts" && p != "web/app.jsx" && p != "src/main/java/A.java" &&
			p != "src/main/kotlin/A.kt" && p != "App/A.cs" && p != "src/lib.rs" && p != "scripts/install.sh" &&
			p != "bin/setup" && p != "app/plain.py" {
			continue
		}
		for i, line := range strings.Split(string(f.Data), "\n") {
			for _, m := range wantRE.FindAllStringSubmatch(line, -1) {
				want[key{p, i + 1, m[2]}] = m[1] == "suppressed"
			}
		}
	}
	for i, f := range got {
		if i > 0 {
			p := got[i-1]
			if p.Path > f.Path || p.Path == f.Path && p.StartLine > f.StartLine {
				t.Errorf("findings out of order: %s:%d before %s:%d", p.Path, p.StartLine, f.Path, f.StartLine)
			}
		}
		if f.Category != findings.Security {
			t.Errorf("%+v: category %s", f, f.Category)
		}
		wantLevel := findings.LevelWarn
		if f.RuleID == ruleTLS {
			wantLevel = findings.LevelError
		}
		if f.Level != wantLevel {
			t.Errorf("%s:%d %s: level %s", f.Path, f.StartLine, f.RuleID, f.Level)
		}
		k := key{f.Path, f.StartLine, f.RuleID}
		sup, ok := want[k]
		if !ok {
			t.Errorf("unexpected %s at %s:%d: %s", f.RuleID, f.Path, f.StartLine, f.Message)
			continue
		}
		if sup != f.Suppressed {
			t.Errorf("%s at %s:%d: suppressed %v, want %v", f.RuleID, f.Path, f.StartLine, f.Suppressed, sup)
		}
		delete(want, k)
	}
	for k := range want {
		t.Errorf("no %s at %s:%d", k.rule, k.path, k.line)
	}
	if t.Failed() {
		for _, f := range got {
			t.Logf("%s:%d %s %s suppressed=%v", f.Path, f.StartLine, f.RuleID, f.Message, f.Suppressed)
		}
	}
}

func TestSourceRules(t *testing.T) {
	rules := SourceRules()
	for _, r := range []string{ruleTLS, ruleSQL, ruleShell, ruleCodeEval, ruleDeserialize, rulePipeShell} {
		if rules[r] != findings.Security {
			t.Errorf("%s: %q", r, rules[r])
		}
	}
	if len(rules) != 6 {
		t.Errorf("%d rules", len(rules))
	}
}

func TestSrcSuppressed(t *testing.T) {
	for _, tc := range []struct {
		comment, rule string
		want          bool
	}{
		{"# nosec", ruleShell, true},
		{"# nosec B602", ruleShell, true},
		{"// #nosec", ruleSQL, true},
		{"// NOSONAR", ruleSQL, true},
		{"# noqa", ruleShell, true},
		{"# noqa: S602", ruleShell, true},
		{"# noqa: S602", ruleCodeEval, false},
		{"# type: ignore  # noqa", ruleShell, true},
		{"// nolint", ruleCodeEval, true},
		{"// nolint:code-eval // reason", ruleCodeEval, true},
		{"// nolint:codeboard", ruleCodeEval, true},
		{"// nolint:sql-string-built", ruleCodeEval, false},
		{"// nolintx", ruleCodeEval, false},
		{"// eslint-disable-line no-eval", ruleCodeEval, true},
		{"// eslint-disable-line no-console, no-eval -- why", ruleCodeEval, true},
		{"// eslint-disable-line no-console", ruleCodeEval, false},
		{"// eslint-disable-line", ruleCodeEval, true},
		{"// eslint-disable no-eval", ruleCodeEval, false},
		{"# pylint: disable=eval-used", ruleCodeEval, true},
		{"# pylint: disable=eval-used", ruleShell, false},
		{"# pylint: disable", ruleCodeEval, false},
		{"# noqa: E501 the rest", ruleCodeEval, false},
		{"# noqa: E501, S307", ruleCodeEval, true},
		{"# NOQA:S608", ruleSQL, true},
		{"// a comment", ruleCodeEval, false},
	} {
		if got := srcSuppressed([]string{tc.comment}, tc.rule); got != tc.want {
			t.Errorf("%q for %s: %v", tc.comment, tc.rule, got)
		}
	}
}

func TestSourceDeterministic(t *testing.T) {
	fsys := fstest.MapFS{}
	for i := range 20 {
		fsys[fmt.Sprintf("p/m%02d.py", i)] = &fstest.MapFile{Data: []byte(pyFixture)}
	}
	a, _, _, err := Source(context.Background(), extract.Options{FS: fsys})
	if err != nil {
		t.Fatal(err)
	}
	b, _, _, _ := Source(context.Background(), extract.Options{FS: fsys})
	if fmt.Sprint(a) != fmt.Sprint(b) {
		t.Error("two runs differ")
	}
}
