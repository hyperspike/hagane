#!/usr/bin/env bash
# tier_projection.sh: does giving the dependency tier its own tables, and a
# named pgGraph graph, make the default projection cheap to maintain?
# docs/decisions/graph-projection-maintenance.md, part 2. Runs on a copy of
# the LAN database (codeboard_perf on the dev Postgres): it MOVES the tier's
# rows out of code_nodes and code_edges. Never run it on a live database.
set -u
X() { docker exec -i codeboard-postgres-1 psql -U codeboard -d codeboard_perf -qAt -c "$1" 2>&1; }
T() { local s=$(date +%s%N); X "$1" >/dev/null; echo $(( ($(date +%s%N) - s) / 1000000 )); }
G=bd25e520-5b09-4a73-8151-946103cd856e
pend() { X "UPDATE code_edges SET confidence = confidence WHERE id IN (SELECT id FROM code_edges WHERE graph_id = '$G' LIMIT $1)" >/dev/null; }
echo "sizes: nodes $(X 'SELECT count(*) FROM code_nodes') edges $(X 'SELECT count(*) FROM code_edges')"
T "SELECT count(*) FROM graph.maintenance()" >/dev/null   # settle
pend 1000; echo "1. full projection, maintenance with 1000 pending: $(T 'SELECT count(*) FROM graph.maintenance()') ms"
pend 1000; echo "   again: $(T 'SELECT count(*) FROM graph.maintenance()') ms"

echo "2. moving the tier to reference_nodes / reference_edges"
X "SET session_replication_role = replica;
CREATE TABLE reference_nodes AS SELECT * FROM code_nodes WHERE org_id = cb_reference_org();
ALTER TABLE reference_nodes ADD PRIMARY KEY (id);
CREATE TABLE reference_edges AS SELECT * FROM code_edges WHERE org_id = cb_reference_org();
ALTER TABLE reference_edges ADD PRIMARY KEY (id);
DELETE FROM code_edges WHERE org_id = cb_reference_org();
DELETE FROM code_external_refs WHERE org_id = cb_reference_org();
DELETE FROM code_nodes WHERE org_id = cb_reference_org();
SET session_replication_role = origin;
TRUNCATE graph._sync_log;" | tail -2
X "VACUUM (ANALYZE) code_nodes, code_edges, reference_nodes, reference_edges"
echo "   default build: $(T 'SELECT 1 FROM graph.build()') ms; sizes: nodes $(X 'SELECT count(*) FROM code_nodes') edges $(X 'SELECT count(*) FROM code_edges') / tier nodes $(X 'SELECT count(*) FROM reference_nodes') edges $(X 'SELECT count(*) FROM reference_edges')"
T "SELECT count(*) FROM graph.maintenance()" >/dev/null
pend 1000; echo "3. tenant-only projection, maintenance with 1000 pending: $(T 'SELECT count(*) FROM graph.maintenance()') ms"
pend 1000; echo "   again: $(T 'SELECT count(*) FROM graph.maintenance()') ms"
pend 20000 2>/dev/null; echo "   with 20000 pending: $(T 'SELECT count(*) FROM graph.maintenance()') ms"

echo "4. the tier as named graph 'reference'"
X "SELECT graph.create_graph('reference')" | tail -1
X "SELECT graph.add_table_to_graph('reference', 'public.reference_nodes'::regclass, 'id', ARRAY['name','qualified_name','kind','file_path'], 'graph_id')" | tail -1
X "SELECT graph.add_edge_to_graph('reference', 'public.reference_edges'::regclass, 'src', 'public.reference_nodes'::regclass, 'dst', 'related', false, 'confidence', 'kind')" | tail -1
echo "   reference build: $(T "SELECT graph.build_graph('reference')") ms"
X "SELECT graph_name, graph_kind FROM graph.list_graphs()"
# One backend: default read, switch to reference, read, switch back.
TN=$(X "SELECT id FROM code_nodes WHERE key='internal/extract/link.go' AND graph_id='$G'")
RG=$(X "SELECT graph_id FROM reference_nodes WHERE kind='function' LIMIT 1"); RN=$(X "SELECT id FROM reference_nodes WHERE graph_id='$RG' AND kind='function' LIMIT 1")
docker exec -i codeboard-postgres-1 psql -U codeboard -d codeboard_perf -qAt <<SQL 2>&1 | grep -E 'Time|ERROR|^@'
\timing on
SET graph.tenant_setting = 'app.graph_tenant';
\echo @default-read
BEGIN; SELECT set_config('app.graph_tenant', '$G', true) \g /dev/null
SELECT count(*) FROM graph.traverse('public.code_nodes'::regclass::oid, '$TN'::text, 1, NULL::text[], 'in'::text, NULL::oid[], NULL::jsonb, NULL::text, 'bfs'::text, 'node_global'::text, true, false, 101, 0, 100000, 100000); COMMIT;
\echo @default-read-warm
BEGIN; SELECT set_config('app.graph_tenant', '$G', true) \g /dev/null
SELECT count(*) FROM graph.traverse('public.code_nodes'::regclass::oid, '$TN'::text, 1, NULL::text[], 'in'::text, NULL::oid[], NULL::jsonb, NULL::text, 'bfs'::text, 'node_global'::text, true, false, 101, 0, 100000, 100000); COMMIT;
\echo @select-reference
SELECT graph_name, loaded FROM graph.select_graph('reference');
\echo @reference-read
BEGIN; SELECT set_config('app.graph_tenant', '$RG', true) \g /dev/null
SELECT count(*) FROM graph.traverse('public.reference_nodes'::regclass::oid, '$RN'::text, 2, NULL::text[], 'any'::text, NULL::oid[], NULL::jsonb, NULL::text, 'bfs'::text, 'node_global'::text, true, false, 101, 0, 100000, 100000); COMMIT;
\echo @reference-read-warm
BEGIN; SELECT set_config('app.graph_tenant', '$RG', true) \g /dev/null
SELECT count(*) FROM graph.traverse('public.reference_nodes'::regclass::oid, '$RN'::text, 2, NULL::text[], 'any'::text, NULL::oid[], NULL::jsonb, NULL::text, 'bfs'::text, 'node_global'::text, true, false, 101, 0, 100000, 100000); COMMIT;
\echo @select-default
SELECT graph_name, loaded FROM graph.select_graph('default');
\echo @default-read-after-switch
BEGIN; SELECT set_config('app.graph_tenant', '$G', true) \g /dev/null
SELECT count(*) FROM graph.traverse('public.code_nodes'::regclass::oid, '$TN'::text, 1, NULL::text[], 'in'::text, NULL::oid[], NULL::jsonb, NULL::text, 'bfs'::text, 'node_global'::text, true, false, 101, 0, 100000, 100000); COMMIT;
SQL
