#!/usr/bin/env bash
# PreToolUse hook (Bash): refuse shell reads of committed, unmodified source
# files (sed -n, cat, head, tail, wc, awk, nl) and point the agent at the
# Codeboard graph tools instead. Files with uncommitted changes, untracked
# files and anything outside the repository pass through, since the graph
# only holds the committed source.
set -u

input=$(cat)
root=$(git rev-parse --show-toplevel 2>/dev/null) || exit 0

# Print each candidate file path named by a read-style command, one per line.
candidates=$(printf '%s' "$input" | python3 -I -c '
import glob, json, shlex, sys
cmd = json.load(sys.stdin).get("tool_input", {}).get("command", "")
try:
    lex = shlex.shlex(cmd, posix=True, punctuation_chars=True)
    lex.whitespace_split = True
    toks = list(lex)
except ValueError:
    sys.exit(0)
readers = {"cat", "head", "tail", "wc", "nl", "awk", "less", "more", "sed"}
seps = {"|", "||", "&&", ";", "&", "(", ")"}
segs, cur = [], []
for t in toks:
    if t in seps or set(t) <= set("|&;()<>"):
        if cur: segs.append(cur)
        cur = []
    else:
        cur.append(t)
if cur: segs.append(cur)
for seg in segs:
    prog = seg[0].rsplit("/", 1)[-1]
    if prog not in readers:
        continue
    args = seg[1:]
    if prog == "sed" and (not any(a.startswith("-") and "n" in a for a in args)
                          or any(a.startswith("-i") or a == "--in-place" for a in args)):
        continue
    for a in args:
        for p in (glob.glob(a) if any(c in a for c in "*?[") else [a]):
            print(p)
')

source_ext='\.(go|ts|tsx|js|jsx|mjs|py|rs|sql|proto|templ|html|css|sh)$'
hits=()
while IFS= read -r w; do
	[ -n "$w" ] || continue
	[[ "$w" =~ $source_ext ]] || continue
	[ -f "$w" ] || continue
	abs=$(realpath -- "$w" 2>/dev/null) || continue
	[[ "$abs" == "$root"/* ]] || continue
	rel=${abs#"$root"/}
	git -C "$root" ls-files --error-unmatch -- "$rel" >/dev/null 2>&1 || continue
	git -C "$root" diff --quiet HEAD -- "$rel" 2>/dev/null || continue
	hits+=("$rel")
done <<<"$candidates"

[ ${#hits[@]} -gt 0 ] || exit 0

files=$(printf '%s, ' "${hits[@]:0:5}")
files=${files%, }
[ ${#hits[@]} -gt 5 ] && files="$files, ... (${#hits[@]} files)"
reason="Use Codeboard instead of shell reads for committed source ($files). \
Load the tools with ToolSearch \"select:mcp__codeboard__graph_find,mcp__codeboard__graph_node,mcp__codeboard__graph_source\" then: \
graph_find {query: <symbol>, include_source: true} to locate and read a function/type in one call; \
graph_source {node: <key or file path>, context: N} for a declaration or whole file; \
graph_node {node: ...} for its line range, size and callers/callees (instead of wc -l or grepping for line numbers). \
If codeboard_sync_status says the graph is behind HEAD, run codeboard_sync first. \
Files with uncommitted changes are allowed through; for those use the Read tool with offset/limit."

jq -n --arg r "$reason" '{hookSpecificOutput: {hookEventName: "PreToolUse", permissionDecision: "deny", permissionDecisionReason: $r}}'
