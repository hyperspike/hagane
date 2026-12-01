#!/usr/bin/env bash
# graph_perf.sh: time the pgGraph queries behind graph_path and graph_affected
# on the LAN stack, with and without row-level security, under a deadline.
#
# Why: on 2026-12-01 a graph_path that found no path and a graph_affected on
# a hub (internal/codegraph::File) each ran for about 30 minutes, at about
# 1.6 GB RSS and one CPU each, until cancelled by hand
# (research/perf/runaway-queries-2026-12-01.txt). pg_stat_statements showed
# completed shortest_path calls averaging 28 s, the slowest 99 s.
# statement_timeout, graph.operation_timeout_ms and
# client_connection_check_interval are all 0 there, and nginx allows the
# upstream an hour, so nothing stops such a query.
#
# Each case runs twice in one session, in read-only transactions that
# commit, as the server's reads do. (A graph pgGraph loads inside a
# transaction that rolls back is discarded, so rolling back would make
# every run pay the 3 to 5 s load again.) The two modes:
#   owner  as the superuser, so RLS does not apply (pgGraph's own cost);
#   app    as cb_app with app.principal_id, app.org_id and app.auth_method
#          set, as postgres.WithActorTx does (pgGraph plus RLS visibility).
# The difference between the two is the RLS cost. Every query has
# statement_timeout and graph.operation_timeout_ms set to TIMEOUT_MS, so a
# runaway is reported as a timeout instead of running on.
#
# Usage: research/scripts/graph_perf.sh [case ...]
#   cases: path_neg path_pos path_imports_neg traverse_hub traverse_small
#          traverse_small_filtered traverse_hub_filtered
#          fn_traverse_small fn_traverse_hub fn_path_pos fn_path_neg
#          (through the reader functions of migration 00051; MODES=app)
#   env:   PGCONTAINER (codeboard-lan-postgres-1), PGDATABASE (codeboard), GRAPH (codeboard main),
#          PRINCIPAL, TIMEOUT_MS (60000), EXPLAIN=1 for EXPLAIN ANALYZE,
#          OUT (research/perf/graph-perf-<UTC timestamp>.tsv), MODES
#          ("owner app")
set -euo pipefail

PGCONTAINER=${PGCONTAINER:-codeboard-lan-postgres-1}
PGDATABASE=${PGDATABASE:-codeboard}
GRAPH=${GRAPH:-bd25e520-5b09-4a73-8151-946103cd856e}
PRINCIPAL=${PRINCIPAL:-}
TIMEOUT_MS=${TIMEOUT_MS:-60000}
EXPLAIN=${EXPLAIN:-0}
# SETTINGS: extra settings for each run, as 'name=value;name=value'
# (e.g. graph.query_freshness=off), to attribute a cost to one of them.
SETTINGS=${SETTINGS:-}
ROOT=$(git -C "$(dirname "$0")" rev-parse --show-toplevel)
OUT=${OUT:-$ROOT/research/perf/graph-perf-$(date -u +%Y%m%dT%H%M%SZ).tsv}
DEP_KINDS='{calls,invokes,indirect_call,imports,imports_deferred,imports_from,inherits,mixes_in,references,re_exports,tests,generated_from,middleware}'

psql_() { docker exec -i "$PGCONTAINER" psql -U codeboard -d "$PGDATABASE" -v ON_ERROR_STOP=1 -qAt "$@"; }

node_id() {
	psql_ -c "SELECT id FROM code_nodes WHERE graph_id = '$GRAPH' AND key = '$1'"
}

read -r ORG SCOPE < <(psql_ -F ' ' -c "SELECT org_id, scope_id FROM code_graphs WHERE id = '$GRAPH'")
if [[ -z $PRINCIPAL ]]; then
	# The principal with the highest rank on the graph's scope.
	PRINCIPAL=$(psql_ -c "SELECT principal_id FROM scope_access WHERE scope_id = '$SCOPE' ORDER BY rank DESC LIMIT 1")
fi

# case name -> SQL returning one row count. Node ids are looked up by key.
declare -A SQL
case_sql() {
	local memory mcp file link
	memory=$(node_id internal/memory)
	mcp=$(node_id internal/mcp)
	file=$(node_id internal/codegraph::File)
	link=$(node_id internal/extract/link.go)
	# pgGraph refuses an edge type the graph has none of, so keep only the
	# present ones, as codegraph.presentKinds does.
	local kinds
	kinds=$(psql_ -c "SELECT '{' || string_agg(k, ',') || '}' FROM unnest('$DEP_KINDS'::text[]) k
		WHERE EXISTS (SELECT 1 FROM code_edges e WHERE e.graph_id = '$GRAPH' AND e.kind = k)")
	local sp="SELECT count(*) FROM graph.shortest_path('public.code_nodes'::regclass::oid, \$a\$%s\$a\$::text, 'public.code_nodes'::regclass::oid, \$a\$%s\$a\$::text, 12::integer, false, '%s'::text[])"
	local tr="SELECT count(*) FROM graph.traverse('public.code_nodes'::regclass::oid, '%s'::text, %d::integer, '$kinds'::text[], 'in'::text, NULL::oid[], NULL::jsonb, NULL::text, 'bfs'::text, 'node_global'::text, true, false, %d::integer, 0::integer, 100000::integer, 100000::integer)"
	# shellcheck disable=SC2059
	{
		SQL[path_neg]=$(printf "$sp" "$memory" "$mcp" '{contains,imports}')        # holds: no path (the slow case)
		SQL[path_pos]=$(printf "$sp" "$mcp" "$memory" '{contains,imports}')        # two hops
		SQL[path_imports_neg]=$(printf "$sp" "$memory" "$mcp" '{imports}')         # file->package edges only
		SQL[traverse_hub]=$(printf "$tr" "$file" 3 101)                             # 294-degree struct
		SQL[traverse_small]=$(printf "$tr" "$link" 1 101)
		# The same, told to stay in this graph: graph_id is a registered
		# filter column (migration 00011), which traverseSQL never passes.
		local filter="graph.eq('graph_id', '$GRAPH'::text)" trf
		trf=${tr/NULL::jsonb/$filter}
		SQL[traverse_small_filtered]=$(printf "$trf" "$link" 1 101)
		# Through the reader functions (migration 00051), as the server
		# calls them since then. Run these in app mode: the owner (a
		# superuser) passes their access check only through identity.
		local fn_tr="SELECT count(*) FROM cb_graph_traverse('$GRAPH', '%s', %d, '$kinds'::text[], 'in', %d)"
		local fn_sp="SELECT count(*) FROM cb_graph_shortest_path('$GRAPH', '%s', '%s', 12, %s)"
		SQL[fn_traverse_small]=$(printf "$fn_tr" "$link" 1 101)
		SQL[fn_traverse_hub]=$(printf "$fn_tr" "$file" 3 101)
		SQL[fn_path_pos]=$(printf "$fn_sp" "$mcp" "$memory" "'{contains,imports}'::text[]")
		SQL[fn_path_neg]=$(printf "$fn_sp" "$memory" "$mcp" "'{contains,imports}'::text[]")
		SQL[traverse_hub_filtered]=$(printf "$trf" "$file" 3 101)
	}
}
case_sql

run() { # mode case -> "cold_ms<TAB>warm_ms<TAB>rows<TAB>error"
	# One session: the first run includes loading the graph into the
	# backend (graph.auto_load), the second finds it loaded, as a pooled
	# server connection usually does.
	local mode=$1 name=$2 setup="" q=${SQL[$2]}
	if [[ $mode == app ]]; then
		setup="SET LOCAL ROLE cb_app;
SELECT set_config('app.principal_id', '$PRINCIPAL', true), set_config('app.org_id', '$ORG', true), set_config('app.auth_method', 'pat', true) \\g /dev/null"
	fi
	if [[ $EXPLAIN == 1 ]]; then
		q="EXPLAIN (ANALYZE, BUFFERS) $q"
	fi
	local extra="" kv
	IFS=';' read -ra kv <<<"$SETTINGS"
	for kv in "${kv[@]}"; do
		[[ -n $kv ]] && extra+="SET LOCAL ${kv%%=*} = '${kv#*=}';"$'\n'
	done
	local script="\\timing on" phase
	for phase in cold warm; do
		script+="
BEGIN READ ONLY;
SET LOCAL statement_timeout = $TIMEOUT_MS;
SET LOCAL graph.operation_timeout_ms = $TIMEOUT_MS;
$extra$setup
\\echo @$phase
$q;
\\echo @end
COMMIT;"
	done
	local out
	out=$(docker exec -i "$PGCONTAINER" psql -U codeboard -d "$PGDATABASE" -qAt 2>&1 <<<"$script" || true)
	if [[ $EXPLAIN == 1 ]]; then
		printf '%s\n' "$out" >"${OUT%.tsv}-$name-$mode.plan"
	fi
	# Between @phase and @end: the row count (or ERROR) and its Time line.
	awk -v explain="$EXPLAIN" '
		/^@(cold|warm)$/ { p = substr($0, 2); next }
		/^@end$/ { p = ""; next }
		p == "" { next }
		/^Time: / { ms[p] = $2; next }
		/ERROR:/ { sub(/.*ERROR: +/, ""); err[p] = $0; next }
		explain != 1 && /^[0-9]+$/ { rows[p] = $0 }
		END {
			e = err["cold"]; if (err["warm"] != "" && err["warm"] != e) e = e " | warm: " err["warm"]
			printf "%d\t%d\t%s\t%s\n", ms["cold"], ms["warm"], rows["warm"] != "" ? rows["warm"] : rows["cold"], e
		}' <<<"$out"
}

cases=("$@")
((${#cases[@]})) || cases=(path_pos traverse_small path_imports_neg traverse_hub path_neg)
mkdir -p "$(dirname "$OUT")"
{
	printf '# graph %s at %s, timeout %s ms, settings %s, pgGraph %s\n' "$GRAPH" \
		"$(psql_ -c "SELECT head_commit FROM code_graphs WHERE id = '$GRAPH'")" "$TIMEOUT_MS" "${SETTINGS:-default}" \
		"$(psql_ -c "SELECT extversion FROM pg_extension WHERE extname = 'graph'")"
	printf 'case\tmode\tcold_ms\twarm_ms\trows\terror\n'
} >"$OUT"
for c in "${cases[@]}"; do
	[[ -n ${SQL[$c]:-} ]] || { echo "unknown case $c" >&2; exit 2; }
	for mode in ${MODES:-owner app}; do
		line=$(run "$mode" "$c")
		printf '%s\t%s\t%s\n' "$c" "$mode" "$line" | tee -a "$OUT"
	done
done
echo "results: $OUT" >&2
