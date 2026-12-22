#!/usr/bin/env python3
"""Token benchmark tier 2: agent runs and grading.

See docs/decisions/token-benchmark.md. Four steps, each a subcommand:

  prepare   clone the corpus at its pinned commit into a clean checkout
            with no later history and no agent instructions, and, for
            arm B, sync that checkout's graph to the Codeboard server
  run       run `claude -p` once per question, arm and repetition, in
            shuffled order, and keep each run's stream-JSON transcript
  grade     have a judge model grade each answer against the gold facts,
            blind to the arm, and check every quote it gives
  summarize write the per-arm results JSON for docs/eval/

Only the standard library is used. Tokens come from the CLI's own usage
accounting; tool result sizes are characters, estimated at four a token.
"""

import argparse
import json
import os
import random
import re
import shutil
import subprocess
import sys
import time
from pathlib import Path

ARMS = {
    # A: the baseline, built-in read-only tools.
    "A": {"mcp": False},
    # B: A plus the Codeboard code graph tools.
    "B": {"mcp": True},
}

BUILTIN_TOOLS = "Read,Grep,Glob,Bash"

# Read-only shell commands both arms may run. In -p mode any other command
# is denied without a prompt.
READONLY_BASH = [
    "Bash(ls:*)", "Bash(find:*)", "Bash(cat:*)", "Bash(head:*)",
    "Bash(tail:*)", "Bash(wc:*)", "Bash(grep:*)", "Bash(rg:*)",
    "Bash(sed -n:*)", "Bash(git log:*)", "Bash(git show:*)",
    "Bash(git grep:*)", "Bash(git ls-files:*)", "Bash(git blame:*)",
    "Bash(tree:*)", "Bash(file:*)",
]

# The code graph tools arm B gets. Memory, signal and todo tools are left
# out: the benchmark measures the code graph, and memories describe code
# newer than the pinned commit.
GRAPH_TOOLS = [
    "graph_find", "graph_node", "graph_source", "graph_neighbors",
    "graph_query", "graph_search", "graph_lookup", "graph_traverse",
    "graph_path", "graph_affected", "graph_impact", "graph_community",
    "graph_hubs", "graph_stats", "graph_list", "graph_grep",
    "graph_cycles", "graph_report", "graph_rules", "graph_findings",
    "graph_diff", "graph_advisories", "graph_upgrade_impact",
    "doc_section", "codeboard_sync_status",
]

# Codeboard tools arm B does not see at all, rather than only being denied
# them, so it spends no turns on them.
HIDDEN_TOOLS = [
    "memory_*", "signal_*", "todo_*", "agent_list", "codeboard_sync",
    "codeboard_import_decisions", "codeboard_report",
]

INSTRUCTION_FILES = ["CLAUDE.md", "AGENTS.md", "GEMINI.md", ".mcp.json"]
INSTRUCTION_DIRS = [".claude", ".cursor", ".codex"]

APPEND_PROMPT = (
    "You are answering one question about the code repository in the "
    "current working directory. Investigate it with the tools you have; "
    "stay inside this directory. When you are done, give a complete final "
    "answer in prose, citing file paths and line numbers. If the thing "
    "asked about does not exist, say so plainly."
)

CODEBOARD_ENV = ["CODEBOARD_SERVER", "CODEBOARD_SCOPE", "CODEBOARD_CA_FILE",
                 "CODEBOARD_TOKEN"]


def sh(args, cwd=None, env=None, check=True, capture=True):
    r = subprocess.run(args, cwd=cwd, env=env, text=True,
                       capture_output=capture)
    if check and r.returncode != 0:
        sys.exit(f"command failed ({r.returncode}): {' '.join(args)}\n"
                 f"{r.stderr if capture else ''}")
    return r.stdout.strip() if capture else ""


def load_questions(path):
    d = json.loads(Path(path).read_text())
    return d, d["questions"]


def branch_name(commit):
    return f"tokenbench-{commit[:7]}"


def checkout_dir(work, corpus, commit):
    # The directory name is the repository's name on the server unless
    # CODEBOARD_REPO says otherwise; prepare sets it.
    return Path(work) / f"{corpus}-{commit[:7]}" / corpus


# ---------------------------------------------------------------- prepare

def cmd_prepare(a):
    meta, _ = load_questions(a.questions)
    commit, corpus = meta["commit"], meta["corpus"]
    dest = checkout_dir(a.work, corpus, commit)
    branch = branch_name(commit)
    if dest.exists():
        print(f"checkout exists: {dest}")
    else:
        dest.parent.mkdir(parents=True, exist_ok=True)
        sh(["git", "clone", "--quiet", "--no-local", "--no-checkout",
            a.source, str(dest)])
        g = ["git", "-C", str(dest)]
        sh(g + ["checkout", "--quiet", "-b", branch, commit])
        sh(g + ["remote", "remove", "origin"])
        refs = sh(g + ["for-each-ref", "--format=%(refname)"]).split()
        for ref in refs:
            if ref != f"refs/heads/{branch}":
                sh(g + ["update-ref", "-d", ref])
        # Remove the agent instructions in a commit of their own, so that
        # `git show HEAD:AGENTS.md` and the graph do not carry them either.
        removed = []
        for name in INSTRUCTION_FILES + INSTRUCTION_DIRS:
            for p in sh(g + ["ls-files", "--", name, f"**/{name}"]).split():
                removed.append(p)
        if removed:
            sh(g + ["rm", "-r", "--quiet", "--"] + sorted(set(removed)))
            sh(g + ["-c", "user.name=tokenbench",
                    "-c", "user.email=tokenbench@invalid",
                    "-c", "commit.gpgsign=false", "commit", "--quiet",
                    "-m", "Remove agent instructions for the benchmark"])
        sh(g + ["reflog", "expire", "--expire=now", "--all"])
        sh(g + ["gc", "--quiet", "--prune=now"])
    g = ["git", "-C", str(dest)]
    later = sh(g + ["rev-list", "--all", "--not", commit])
    allowed = sh(g + ["rev-list", f"{commit}..{branch}"])
    if set(later.split()) - set(allowed.split()):
        sys.exit("checkout holds commits that are not on the bench branch")
    if any((dest / n).exists() for n in INSTRUCTION_FILES + INSTRUCTION_DIRS):
        sys.exit("checkout still holds agent instruction files")
    head = sh(g + ["rev-parse", "HEAD"])
    print(f"checkout {dest} on {branch} at {head} (pinned {commit})")
    if a.sync:
        env = os.environ.copy()
        env["CODEBOARD_REPO"] = corpus
        missing = [k for k in CODEBOARD_ENV[:2] if not env.get(k)]
        if missing:
            sys.exit(f"--sync needs {', '.join(missing)} in the environment")
        print("syncing the checkout's graph ...")
        sh(["codeboard", "client", "sync", "-repo", corpus], cwd=dest,
           env=env, capture=False)


# -------------------------------------------------------------------- run

def mcp_config(path, corpus):
    servers = {}
    env = {k: os.environ[k] for k in CODEBOARD_ENV if os.environ.get(k)}
    env["CODEBOARD_REPO"] = corpus
    shim = shutil.which("codeboard-shim") or "codeboard-shim"
    servers["codeboard"] = {"type": "stdio", "command": shim,
                            "args": [], "env": env}
    Path(path).write_text(json.dumps({"mcpServers": servers}, indent=1))


def clean_env():
    """The environment a run sees: enough to find the CLI and its login,
    and nothing from the session that started the benchmark."""
    keep = ["HOME", "PATH", "USER", "LOGNAME", "LANG", "LC_ALL", "TERM",
            "SHELL", "TMPDIR", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME",
            "XDG_DATA_HOME", "XDG_CACHE_HOME"]
    return {k: os.environ[k] for k in keep if k in os.environ}


def run_one(a, q, arm, rep, cwd, corpus, outdir):
    rid = f"{q['id']}.{arm}.{rep}"
    out = outdir / "runs" / f"{rid}.jsonl"
    if out.exists() and not a.force:
        return rid, "skipped (exists)"
    out.parent.mkdir(parents=True, exist_ok=True)
    cfg = outdir / f"mcp-{arm}.json"
    if ARMS[arm]["mcp"]:
        mcp_config(cfg, corpus)
        allowed = READONLY_BASH + ["Read", "Grep", "Glob"] + \
            [f"mcp__codeboard__{t}" for t in GRAPH_TOOLS]
        hidden = [f"mcp__codeboard__{t}" for t in HIDDEN_TOOLS]
    else:
        cfg.write_text(json.dumps({"mcpServers": {}}))
        allowed = READONLY_BASH + ["Read", "Grep", "Glob"]
        hidden = []
    args = ["claude", "-p", q["question"],
            "--output-format", "stream-json", "--verbose",
            "--setting-sources", "", "--strict-mcp-config",
            "--mcp-config", str(cfg), "--tools", BUILTIN_TOOLS,
            "--allowedTools", *allowed,
            *(["--disallowedTools", *hidden] if hidden else []),
            "--append-system-prompt", APPEND_PROMPT,
            "--model", a.model, "--effort", a.effort,
            "--max-turns", str(a.max_turns),
            "--max-budget-usd", str(a.max_budget),
            "--no-session-persistence"]
    t0 = time.time()
    with open(out, "w") as f:
        r = subprocess.run(args, cwd=cwd, env=clean_env(), stdout=f,
                           stderr=subprocess.PIPE, text=True,
                           timeout=a.timeout)
    wall = time.time() - t0
    meta = {"id": rid, "question": q["id"], "arm": arm, "rep": rep,
            "exit": r.returncode, "stderr": r.stderr[-2000:],
            "wall_s": round(wall, 1), "model": a.model, "effort": a.effort,
            "max_turns": a.max_turns, "allowed_tools": allowed}
    (outdir / "runs" / f"{rid}.meta.json").write_text(json.dumps(meta,
                                                                 indent=1))
    return rid, f"exit {r.returncode} in {wall:.0f}s"


def cmd_run(a):
    meta, qs = load_questions(a.questions)
    corpus, commit = meta["corpus"], meta["commit"]
    cwd = checkout_dir(a.work, corpus, commit)
    if not cwd.exists():
        sys.exit(f"no checkout at {cwd}: run prepare first")
    if a.only:
        qs = [q for q in qs if q["id"] in a.only.split(",")]
    arms = a.arms.split(",")
    jobs = [(q, arm, rep) for q in qs for arm in arms
            for rep in range(1, a.runs + 1)]
    random.Random(a.seed).shuffle(jobs)
    outdir = Path(a.out)
    outdir.mkdir(parents=True, exist_ok=True)
    for i, (q, arm, rep) in enumerate(jobs, 1):
        rid, status = run_one(a, q, arm, rep, str(cwd), corpus, outdir)
        print(f"[{i}/{len(jobs)}] {rid}: {status}", flush=True)


# ----------------------------------------------------------------- parse

def parse_run(path, cwd):
    """Reduce one stream-JSON transcript to what the report needs, and
    check the run's isolation."""
    init, result, calls, pending = None, None, [], {}
    for line in open(path):
        try:
            e = json.loads(line)
        except json.JSONDecodeError:
            continue
        t = e.get("type")
        if t == "system" and e.get("subtype") == "init":
            init = e
        elif t == "assistant":
            for c in e.get("message", {}).get("content", []):
                if c.get("type") == "tool_use":
                    call = {"name": c["name"], "input": c.get("input", {}),
                            "result_chars": 0, "error": False}
                    pending[c["id"]] = call
                    calls.append(call)
        elif t == "user":
            content = e.get("message", {}).get("content", [])
            if isinstance(content, str):
                continue
            for c in content:
                if c.get("type") == "tool_result" and \
                        c.get("tool_use_id") in pending:
                    call = pending[c["tool_use_id"]]
                    call["result_chars"] = len(json.dumps(c.get("content")))
                    call["error"] = bool(c.get("is_error"))
        elif t == "result":
            result = e
    problems = []
    if init is None:
        problems.append("no init event")
    if result is None:
        problems.append("no result event")
    for call in calls:
        blob = json.dumps(call["input"])
        for m in re.findall(r"(/[A-Za-z0-9_.\-]+(?:/[A-Za-z0-9_.\-]+)+)", blob):
            if m.startswith("/") and not m.startswith(cwd) and \
                    m.split("/")[1] in ("home", "tmp", "root", "opt", "etc",
                                        "usr", "var", "run", "mnt"):
                problems.append(f"{call['name']} reached outside: {m}")
        if call["name"].startswith("mcp__codeboard__"):
            for k in ("ref", "repo", "scope", "project", "dependency"):
                if k in call["input"]:
                    problems.append(f"{call['name']} set {k}="
                                    f"{call['input'][k]}")
    return init, result, calls, problems


# ------------------------------------------------------------------ grade

JUDGE_SCHEMA = {
    "type": "object",
    "properties": {"facts": {"type": "array", "items": {
        "type": "object",
        "properties": {
            "index": {"type": "integer"},
            "verdict": {"type": "string",
                        "enum": ["covered", "partial", "missing"]},
            "quote": {"type": "string"},
        },
        "required": ["index", "verdict", "quote"]}}},
    "required": ["facts"],
}

JUDGE_PROMPT = """You grade an answer to a question about a code repository.
For each numbered key fact, decide whether the answer states it:
- covered: the answer states the fact, in any words;
- partial: the answer states part of it, or states it vaguely;
- missing: the answer does not state it, or contradicts it.
For covered and partial, "quote" must be copied word for word from the
answer: the shortest passage that supports the verdict. For missing, give
an empty quote. Judge only what the answer says, not whether it is
well written or cites the right lines.

Question:
{question}

Key facts:
{facts}

Answer:
<<<
{answer}
>>>
"""

# Tool and product names are taken out of answers before grading, so the
# judge cannot tell the arms apart by them.
BLIND = re.compile(
    r"mcp__\w+|\b(?:graph_\w+|doc_section|codeboard_sync_status)\b|"
    r"\b(?:Grep|Glob|Read|Bash) tool\b|code graph|the graph\b",
    re.IGNORECASE)


def blind(text):
    return BLIND.sub("[tool]", text)


def norm(s):
    return re.sub(r"\s+", " ", s).strip().lower()


def grade_one(a, q, answer):
    facts = "\n".join(f"{i}. {f}" for i, f in enumerate(q["facts"]))
    prompt = JUDGE_PROMPT.format(question=q["question"], facts=facts,
                                 answer=answer)
    args = ["claude", "-p", prompt, "--output-format", "json",
            "--setting-sources", "", "--strict-mcp-config",
            "--mcp-config", '{"mcpServers":{}}', "--tools", "",
            "--model", a.judge_model, "--effort", a.judge_effort,
            "--json-schema", json.dumps(JUDGE_SCHEMA),
            "--no-session-persistence", "--max-budget-usd", "1"]
    r = subprocess.run(args, env=clean_env(), capture_output=True, text=True,
                       timeout=600, cwd=a.judge_cwd)
    if r.returncode != 0:
        return None, f"judge exit {r.returncode}: {r.stderr[-500:]}"
    out = json.loads(r.stdout)
    verdict = out.get("structured_output")
    if verdict is None:
        try:
            verdict = json.loads(out.get("result", ""))
        except json.JSONDecodeError:
            return None, "judge gave no structured output"
    return {"facts": verdict["facts"],
            "judge_cost_usd": out.get("total_cost_usd")}, None


def cmd_grade(a):
    _, qs = load_questions(a.questions)
    byid = {q["id"]: q for q in qs}
    outdir = Path(a.out)
    Path(a.judge_cwd).mkdir(parents=True, exist_ok=True)
    for meta_path in sorted((outdir / "runs").glob("*.meta.json")):
        meta = json.loads(meta_path.read_text())
        gpath = outdir / "grades" / f"{meta['id']}.json"
        if gpath.exists() and not a.force:
            continue
        _, result, _, _ = parse_run(
            outdir / "runs" / f"{meta['id']}.jsonl", "")
        answer = (result or {}).get("result") or ""
        q = byid[meta["question"]]
        g, err = grade_one(a, q, blind(answer))
        if err:
            print(f"{meta['id']}: {err}", flush=True)
            continue
        # A quote that is not in the answer does not count.
        na = norm(blind(answer))
        verdicts = {}
        for f in g["facts"]:
            v = f["verdict"]
            if v != "missing" and norm(f["quote"]) not in na:
                f["unverified_quote"] = True
                v = "missing"
            verdicts[f["index"]] = v
        scored = [verdicts.get(i, "missing") for i in range(len(q["facts"]))]
        g.update({"id": meta["id"], "verdicts": scored,
                  "coverage": scored.count("covered") / len(scored),
                  "coverage_half_partial":
                      (scored.count("covered") + 0.5 * scored.count("partial"))
                      / len(scored)})
        gpath.parent.mkdir(parents=True, exist_ok=True)
        gpath.write_text(json.dumps(g, indent=1))
        print(f"{meta['id']}: {scored}", flush=True)


# -------------------------------------------------------------- summarize

def median(xs):
    xs = sorted(xs)
    if not xs:
        return None
    n = len(xs)
    return xs[n // 2] if n % 2 else (xs[n // 2 - 1] + xs[n // 2]) / 2


def cmd_summarize(a):
    meta_q, qs = load_questions(a.questions)
    outdir = Path(a.out)
    cwd = str(checkout_dir(a.work, meta_q["corpus"], meta_q["commit"]))
    runs = []
    for meta_path in sorted((outdir / "runs").glob("*.meta.json")):
        meta = json.loads(meta_path.read_text())
        init, result, calls, problems = parse_run(
            outdir / "runs" / f"{meta['id']}.jsonl", cwd)
        expected_mcp = ["codeboard"] if ARMS[meta["arm"]]["mcp"] else []
        if init:
            names = sorted(s["name"] for s in init.get("mcp_servers", []))
            if names != expected_mcp:
                problems.append(f"MCP servers {names}, want {expected_mcp}")
            bad = [s["name"] for s in init.get("mcp_servers", [])
                   if s.get("status") != "connected"]
            if bad:
                problems.append(f"MCP servers not connected: {bad}")
            if init.get("cwd") != cwd:
                problems.append(f"cwd {init.get('cwd')}")
        u = (result or {}).get("usage", {})
        gpath = outdir / "grades" / f"{meta['id']}.json"
        grade = json.loads(gpath.read_text()) if gpath.exists() else None
        runs.append({
            "id": meta["id"], "question": meta["question"],
            "arm": meta["arm"], "rep": meta["rep"],
            "split": next(q["split"] for q in qs
                          if q["id"] == meta["question"]),
            "input_tokens": u.get("input_tokens"),
            "cache_creation_input_tokens":
                u.get("cache_creation_input_tokens"),
            "cache_read_input_tokens": u.get("cache_read_input_tokens"),
            "output_tokens": u.get("output_tokens"),
            "cost_usd": (result or {}).get("total_cost_usd"),
            "turns": (result or {}).get("num_turns"),
            "terminal_reason": (result or {}).get("terminal_reason")
                               or (result or {}).get("subtype"),
            "wall_s": meta["wall_s"],
            "tool_calls": [{"name": c["name"],
                            "result_chars": c["result_chars"],
                            "error": c["error"]} for c in calls],
            "tool_result_chars": sum(c["result_chars"] for c in calls),
            "coverage": grade and grade["coverage"],
            "coverage_half_partial": grade and grade["coverage_half_partial"],
            "verdicts": grade and grade["verdicts"],
            "isolation_problems": problems,
        })
    arms = {}
    for arm in sorted({r["arm"] for r in runs}):
        rs = [r for r in runs if r["arm"] == arm]

        def col(k, rs=rs):
            return [r[k] for r in rs if r[k] is not None]
        all_input = [(r["input_tokens"] or 0) +
                     (r["cache_creation_input_tokens"] or 0) +
                     (r["cache_read_input_tokens"] or 0) for r in rs]
        arms[arm] = {
            "runs": len(rs),
            "median_coverage": median(col("coverage")),
            "mean_coverage": (sum(col("coverage")) / len(col("coverage"))
                              if col("coverage") else None),
            "median_all_input_tokens": median(all_input),
            "median_cost_usd": median(col("cost_usd")),
            "total_cost_usd": round(sum(col("cost_usd")), 4),
            "median_turns": median(col("turns")),
            "runs_with_isolation_problems":
                sum(1 for r in rs if r["isolation_problems"]),
        }
    summary = {"corpus": meta_q["corpus"], "commit": meta_q["commit"],
               "tokens_note": "input, cache write, cache read and output "
                              "tokens are the CLI's own usage accounting; "
                              "tool result sizes are characters",
               "arms": arms, "runs": runs}
    Path(a.summary).write_text(json.dumps(summary, indent=1) + "\n")
    print(json.dumps(arms, indent=1))


# ------------------------------------------------------------------- main

def main():
    root = Path(__file__).resolve().parents[3]
    p = argparse.ArgumentParser(description=__doc__,
                                formatter_class=argparse.RawTextHelpFormatter)
    p.add_argument("--questions", default=str(
        root / "research/tokenbench/codeboard/questions.json"))
    p.add_argument("--work", required=True,
                   help="directory for the clean checkout")
    p.add_argument("--out", help="directory for transcripts and grades")
    sub = p.add_subparsers(dest="cmd", required=True)

    sp = sub.add_parser("prepare")
    sp.add_argument("--source", default=str(root))
    sp.add_argument("--sync", action="store_true",
                    help="sync the checkout's graph for arm B")

    sr = sub.add_parser("run")
    sr.add_argument("--arms", default="A,B")
    sr.add_argument("--runs", type=int, default=1)
    sr.add_argument("--only", help="comma-separated question ids")
    sr.add_argument("--model", default="claude-opus-5-5")
    sr.add_argument("--effort", default="medium")
    sr.add_argument("--max-turns", type=int, default=20)
    sr.add_argument("--max-budget", type=float, default=3.0)
    sr.add_argument("--timeout", type=int, default=1800)
    sr.add_argument("--seed", type=int, default=20261221)
    sr.add_argument("--force", action="store_true")

    sg = sub.add_parser("grade")
    sg.add_argument("--judge-model", default="claude-opus-5-5")
    sg.add_argument("--judge-effort", default="medium")
    sg.add_argument("--judge-cwd", default=None,
                    help="empty directory the judge runs in")
    sg.add_argument("--force", action="store_true")

    ss = sub.add_parser("summarize")
    ss.add_argument("--summary", required=True)

    a = p.parse_args()
    if a.cmd != "prepare" and not a.out:
        p.error("--out is required")
    if a.cmd == "grade" and not a.judge_cwd:
        a.judge_cwd = str(Path(a.out) / "judge")
    {"prepare": cmd_prepare, "run": cmd_run, "grade": cmd_grade,
     "summarize": cmd_summarize}[a.cmd](a)


if __name__ == "__main__":
    main()
