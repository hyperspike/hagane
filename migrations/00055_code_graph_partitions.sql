-- +goose Up
-- Partition code_nodes and code_edges into the dependency tier and the rest
-- (docs/decisions/graph-projection-maintenance.md, part 2), so pgGraph can
-- project them as two graphs (00056): maintaining the default projection
-- took 89 to 94 s on a copy of the LAN database with the tier in it, and
-- 15 to 20 s without.
--
-- The partition key is a boolean, reference, true for rows of the reference
-- organization. (org_id itself cannot be the key: the tier's organization
-- does not exist until reference.InitTier creates it, after migrations.)
-- Writers set it from org_id: org_id IS NOT DISTINCT FROM cb_reference_org().
-- A trigger on each partition refuses a row of the wrong organization.
--
-- Postgres puts the partition key in every unique key of a partitioned
-- table, so the parents' keys gain reference: (id, reference), (graph_id,
-- key, reference), (graph_id, src, dst, kind, reference). The parents have
-- no primary key; each partition has PRIMARY KEY (id). pgGraph keys its
-- sync log by the source table's primary key, and with the parent's
-- (id, reference) inherited it logged composite keys whose deletes it did
-- not replay (a deleted edge stayed until the next full maintenance). The
-- foreign keys into one tier need the single-column key too. Foreign keys move:
--   - code_edges -> code_nodes: per partition (an edge never leaves its
--     graph, so never its tier);
--   - resolved_node, callback summaries, via_node: to code_nodes_reference
--     (triggers already force tier nodes there);
--   - code_external_refs.src and bound_node, and code_edge_vias.edge_id:
--     to the parent's (id, reference), through a new column that carries
--     the row's tier (src_reference, edge_reference). Dependency graphs
--     have through edges too: the graph worker computes them for every
--     graph it refreshes.
--   - code_node_embeddings: triggers instead of a foreign key. A tier
--     column there would mean updating 765,000 rows on the LAN stack, each
--     through an HNSW index (2.6 ms a row measured, over half an hour).
--     Deleting a node deletes its embeddings; an embedding must name a node
--     of its graph and scope.
--
-- The tables are rebuilt, so this rewrites them (1.3 and 1.8 GB on the LAN
-- stack) and adds a column to code_node_embeddings and code_external_refs.
-- One transaction: it applies whole or not at all. Graph ingests and reads
-- stop while it runs.
--
-- It takes every lock it needs first, so servers still running the previous
-- release wait for it instead of deadlocking with it. Without this, setup.sh
-- on the LAN stack failed with 40P01: the graph worker's DueSimilarityGraphs
-- held code_graphs and waited on code_node_embeddings (locked by the first
-- ALTER below), while DROP TABLE code_edges_unpartitioned, dropping its
-- foreign key, waited on code_graphs. code_graphs comes first because readers
-- take it first. scopes is only referenced by the new foreign keys, so it is
-- locked against writes, not reads.
LOCK TABLE code_graphs, code_nodes, code_edges, code_node_embeddings,
    code_external_refs, code_callback_summaries, code_edge_vias
    IN ACCESS EXCLUSIVE MODE;
LOCK TABLE scopes IN SHARE ROW EXCLUSIVE MODE;

-- Foreign keys into the old tables.
ALTER TABLE code_node_embeddings DROP CONSTRAINT code_node_embeddings_node_id_graph_id_scope_id_fkey;
ALTER TABLE code_external_refs DROP CONSTRAINT code_external_refs_src_fkey;
ALTER TABLE code_external_refs DROP CONSTRAINT code_external_refs_resolved_node_fkey;
ALTER TABLE code_external_refs DROP CONSTRAINT code_external_refs_bound_node_fkey;
ALTER TABLE code_callback_summaries DROP CONSTRAINT code_callback_summaries_func_node_fkey;
ALTER TABLE code_callback_summaries DROP CONSTRAINT code_callback_summaries_slot_node_fkey;
ALTER TABLE code_edge_vias DROP CONSTRAINT code_edge_vias_edge_id_fkey;
ALTER TABLE code_edge_vias DROP CONSTRAINT code_edge_vias_via_node_fkey;

ALTER TABLE code_edges RENAME TO code_edges_unpartitioned;
ALTER TABLE code_nodes RENAME TO code_nodes_unpartitioned;

CREATE TABLE code_nodes (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    org_id uuid NOT NULL,
    scope_id uuid NOT NULL,
    graph_id uuid NOT NULL,
    key text NOT NULL,
    kind text NOT NULL,
    name text NOT NULL,
    qualified_name text,
    file_path text NOT NULL,
    language text,
    start_line integer,
    end_line integer,
    signature text,
    summary text,
    attrs jsonb DEFAULT '{}'::jsonb NOT NULL,
    community integer,
    degree integer DEFAULT 0 NOT NULL,
    hub_score real,
    updated_at timestamptz DEFAULT now() NOT NULL,
    reference boolean DEFAULT false NOT NULL,
    CONSTRAINT code_nodes_attrs_check CHECK (((jsonb_typeof(attrs) = 'object'::text) AND (octet_length((attrs)::text) <= 16384))),
    CONSTRAINT code_nodes_check CHECK ((end_line >= start_line)),
    CONSTRAINT code_nodes_degree_check CHECK ((degree >= 0)),
    CONSTRAINT code_nodes_file_path_check CHECK (((length(file_path) >= 1) AND (length(file_path) <= 4096))),
    CONSTRAINT code_nodes_key_check CHECK (((length(key) >= 1) AND (length(key) <= 2048))),
    CONSTRAINT code_nodes_kind_check CHECK ((kind ~ '^[a-z][a-z0-9_]{0,31}$'::text)),
    CONSTRAINT code_nodes_language_check CHECK ((language ~ '^[a-z][a-z0-9_+#-]{0,31}$'::text)),
    CONSTRAINT code_nodes_name_check CHECK (((length(name) >= 1) AND (length(name) <= 1024))),
    CONSTRAINT code_nodes_qualified_name_check CHECK ((length(qualified_name) <= 2048)),
    CONSTRAINT code_nodes_signature_check CHECK ((length(signature) <= 4096)),
    CONSTRAINT code_nodes_start_line_check CHECK ((start_line >= 1)),
    CONSTRAINT code_nodes_summary_check CHECK ((length(summary) <= 16384))
) PARTITION BY LIST (reference);
CREATE TABLE code_nodes_tenant PARTITION OF code_nodes FOR VALUES IN (false);
CREATE TABLE code_nodes_reference PARTITION OF code_nodes FOR VALUES IN (true);

CREATE TABLE code_edges (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    org_id uuid NOT NULL,
    scope_id uuid NOT NULL,
    graph_id uuid NOT NULL,
    src uuid NOT NULL,
    dst uuid NOT NULL,
    kind text NOT NULL,
    provenance text NOT NULL,
    confidence smallint NOT NULL,
    origin_path text NOT NULL,
    line integer,
    reference boolean DEFAULT false NOT NULL,
    CONSTRAINT code_edges_confidence_check CHECK (((confidence >= 0) AND (confidence <= 100))),
    CONSTRAINT code_edges_kind_check CHECK ((kind ~ '^[a-z][a-z0-9_]{0,31}$'::text)),
    CONSTRAINT code_edges_line_check CHECK ((line >= 1)),
    CONSTRAINT code_edges_origin_path_check CHECK (((length(origin_path) >= 1) AND (length(origin_path) <= 4096))),
    CONSTRAINT code_edges_provenance_check CHECK ((provenance = ANY (ARRAY['extracted'::text, 'inferred'::text, 'ambiguous'::text])))
) PARTITION BY LIST (reference);
CREATE TABLE code_edges_tenant PARTITION OF code_edges FOR VALUES IN (false);
CREATE TABLE code_edges_reference PARTITION OF code_edges FOR VALUES IN (true);

INSERT INTO code_nodes (id, org_id, scope_id, graph_id, key, kind, name, qualified_name, file_path, language, start_line, end_line, signature, summary, attrs, community, degree, hub_score, updated_at, reference)
SELECT id, org_id, scope_id, graph_id, key, kind, name, qualified_name, file_path, language, start_line, end_line, signature, summary, attrs, community, degree, hub_score, updated_at, org_id IS NOT DISTINCT FROM cb_reference_org() FROM code_nodes_unpartitioned;
INSERT INTO code_edges (id, org_id, scope_id, graph_id, src, dst, kind, provenance, confidence, origin_path, line, reference)
SELECT id, org_id, scope_id, graph_id, src, dst, kind, provenance, confidence, origin_path, line, org_id IS NOT DISTINCT FROM cb_reference_org() FROM code_edges_unpartitioned;

DROP TABLE code_edges_unpartitioned;
DROP TABLE code_nodes_unpartitioned;

-- Keys.
ALTER TABLE code_nodes ADD CONSTRAINT code_nodes_id_reference_key UNIQUE (id, reference);
ALTER TABLE code_nodes ADD CONSTRAINT code_nodes_graph_id_key_key UNIQUE (graph_id, key, reference);
ALTER TABLE code_nodes ADD CONSTRAINT code_nodes_id_graph_scope_key UNIQUE (id, graph_id, scope_id, reference);
ALTER TABLE code_nodes_tenant ADD CONSTRAINT code_nodes_tenant_pkey PRIMARY KEY (id);
ALTER TABLE code_nodes_reference ADD CONSTRAINT code_nodes_reference_pkey PRIMARY KEY (id);
ALTER TABLE code_edges ADD CONSTRAINT code_edges_id_reference_key UNIQUE (id, reference);
ALTER TABLE code_edges ADD CONSTRAINT code_edges_graph_id_src_dst_kind_key UNIQUE (graph_id, src, dst, kind, reference);
ALTER TABLE code_edges_tenant ADD CONSTRAINT code_edges_tenant_pkey PRIMARY KEY (id);
ALTER TABLE code_edges_reference ADD CONSTRAINT code_edges_reference_pkey PRIMARY KEY (id);

CREATE INDEX code_edges_dst_idx ON code_edges USING btree (dst);
CREATE INDEX code_edges_graph_origin_idx ON code_edges USING btree (graph_id, origin_path);
CREATE INDEX code_edges_src_idx ON code_edges USING btree (src);
CREATE INDEX code_nodes_blob_idx ON code_nodes USING btree (((attrs ->> 'blob'::text))) WHERE ((kind = 'file'::text) AND (attrs ? 'blob'::text));
CREATE INDEX code_nodes_graph_community_idx ON code_nodes USING btree (graph_id, community) WHERE (community IS NOT NULL);
CREATE INDEX code_nodes_graph_file_idx ON code_nodes USING btree (graph_id, file_path);
CREATE INDEX code_nodes_graph_name_idx ON code_nodes USING btree (graph_id, lower(name));

-- Foreign keys.
ALTER TABLE code_nodes ADD CONSTRAINT code_nodes_graph_id_scope_id_fkey FOREIGN KEY (graph_id, scope_id) REFERENCES code_graphs(id, scope_id) ON DELETE CASCADE;
ALTER TABLE code_nodes ADD CONSTRAINT code_nodes_scope_id_org_id_fkey FOREIGN KEY (scope_id, org_id) REFERENCES scopes(id, org_id);
ALTER TABLE code_edges ADD CONSTRAINT code_edges_graph_id_scope_id_fkey FOREIGN KEY (graph_id, scope_id) REFERENCES code_graphs(id, scope_id) ON DELETE CASCADE;
ALTER TABLE code_edges ADD CONSTRAINT code_edges_scope_id_org_id_fkey FOREIGN KEY (scope_id, org_id) REFERENCES scopes(id, org_id);
ALTER TABLE code_edges_tenant ADD CONSTRAINT code_edges_tenant_src_fkey FOREIGN KEY (src) REFERENCES code_nodes_tenant(id) ON DELETE CASCADE;
ALTER TABLE code_edges_tenant ADD CONSTRAINT code_edges_tenant_dst_fkey FOREIGN KEY (dst) REFERENCES code_nodes_tenant(id) ON DELETE CASCADE;
ALTER TABLE code_edges_reference ADD CONSTRAINT code_edges_reference_src_fkey FOREIGN KEY (src) REFERENCES code_nodes_reference(id) ON DELETE CASCADE;
ALTER TABLE code_edges_reference ADD CONSTRAINT code_edges_reference_dst_fkey FOREIGN KEY (dst) REFERENCES code_nodes_reference(id) ON DELETE CASCADE;

ALTER TABLE code_external_refs ADD COLUMN src_reference boolean NOT NULL DEFAULT false;
-- Writers of references set it, as the columns they already insert.
GRANT INSERT (src_reference) ON code_external_refs TO codeboard_app, codeboard_reference;
UPDATE code_external_refs SET src_reference = true WHERE org_id = cb_reference_org();
ALTER TABLE code_external_refs ADD CONSTRAINT code_external_refs_src_fkey FOREIGN KEY (src, src_reference) REFERENCES code_nodes(id, reference) ON DELETE CASCADE;
ALTER TABLE code_external_refs ADD CONSTRAINT code_external_refs_bound_node_fkey FOREIGN KEY (bound_node, src_reference) REFERENCES code_nodes(id, reference) ON DELETE CASCADE;
ALTER TABLE code_external_refs ADD CONSTRAINT code_external_refs_resolved_node_fkey FOREIGN KEY (resolved_node) REFERENCES code_nodes_reference(id) ON DELETE SET NULL;
-- +goose StatementBegin
CREATE FUNCTION cb_code_node_embeddings_cascade() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    DELETE FROM public.code_node_embeddings WHERE node_id = OLD.id;
    RETURN OLD;
END
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_code_node_embeddings_cascade() FROM PUBLIC;
CREATE TRIGGER code_nodes_embeddings_cascade AFTER DELETE ON code_nodes
    FOR EACH ROW EXECUTE FUNCTION cb_code_node_embeddings_cascade();
-- +goose StatementBegin
CREATE FUNCTION cb_code_node_embeddings_node() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    -- The row the foreign key would have locked: a node deleted in a
    -- concurrent transaction waits for this one, or makes it fail here.
    PERFORM 1 FROM public.code_nodes n
    WHERE n.id = NEW.node_id AND n.graph_id = NEW.graph_id AND n.scope_id = NEW.scope_id
    FOR KEY SHARE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'code_node_embeddings: no node % in graph %', NEW.node_id, NEW.graph_id
            USING ERRCODE = 'foreign_key_violation';
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_code_node_embeddings_node() FROM PUBLIC;
CREATE TRIGGER code_node_embeddings_node BEFORE INSERT OR UPDATE OF node_id, graph_id, scope_id ON code_node_embeddings
    FOR EACH ROW EXECUTE FUNCTION cb_code_node_embeddings_node();
ALTER TABLE code_callback_summaries ADD CONSTRAINT code_callback_summaries_func_node_fkey FOREIGN KEY (func_node) REFERENCES code_nodes_reference(id) ON DELETE CASCADE;
ALTER TABLE code_callback_summaries ADD CONSTRAINT code_callback_summaries_slot_node_fkey FOREIGN KEY (slot_node) REFERENCES code_nodes_reference(id) ON DELETE CASCADE;
ALTER TABLE code_edge_vias ADD COLUMN edge_reference boolean NOT NULL DEFAULT false;
UPDATE code_edge_vias SET edge_reference = true WHERE org_id = cb_reference_org();
ALTER TABLE code_edge_vias ADD CONSTRAINT code_edge_vias_edge_id_fkey FOREIGN KEY (edge_id, edge_reference) REFERENCES code_edges(id, reference) ON DELETE CASCADE;
ALTER TABLE code_edge_vias ADD CONSTRAINT code_edge_vias_via_node_fkey FOREIGN KEY (via_node) REFERENCES code_nodes_reference(id) ON DELETE CASCADE;

-- Each partition holds only its tier's rows.
-- +goose StatementBegin
CREATE FUNCTION cb_code_partition_check() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    IF (NEW.org_id IS NOT DISTINCT FROM public.cb_reference_org()) IS DISTINCT FROM NEW.reference THEN
        RAISE EXCEPTION '%: reference = % for organization %', TG_TABLE_NAME, NEW.reference, NEW.org_id
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_code_partition_check() FROM PUBLIC;
CREATE TRIGGER code_nodes_partition_check BEFORE INSERT OR UPDATE OF org_id, reference ON code_nodes
    FOR EACH ROW EXECUTE FUNCTION cb_code_partition_check();
CREATE TRIGGER code_edges_partition_check BEFORE INSERT OR UPDATE OF org_id, reference ON code_edges
    FOR EACH ROW EXECUTE FUNCTION cb_code_partition_check();
CREATE TRIGGER code_edges_same_graph BEFORE INSERT OR UPDATE OF src, dst, graph_id ON code_edges
    FOR EACH ROW EXECUTE FUNCTION cb_code_edges_same_graph();

-- Row-level security, as before, on the parents (what every query reads).
-- The partitions are read directly only by pgGraph and the operator.
-- pgGraph checks SELECT on a graph's source tables for the session's role,
-- which for a traversal through the reader functions is the app's login,
-- so the app holds SELECT on the partitions; it has no policy there, so
-- reading one directly returns no rows (TestPartitionsShowTheAppNothing).
-- The reader functions' owner bypasses RLS, so pgGraph sees every row.
ALTER TABLE code_nodes ENABLE ROW LEVEL SECURITY;
ALTER TABLE code_nodes FORCE ROW LEVEL SECURITY;
CREATE POLICY app_select ON code_nodes FOR SELECT TO codeboard_app USING (scope_id IN (SELECT a.scope_id FROM public.scope_access a WHERE a.principal_id = public.cb_principal()));
CREATE POLICY app_select_reference ON code_nodes FOR SELECT TO codeboard_app USING (org_id = (SELECT public.cb_reference_org() WHERE public.cb_principal() IS NOT NULL));
CREATE POLICY app_delete ON code_nodes FOR DELETE TO codeboard_app USING (scope_id IN (SELECT a.scope_id FROM public.scope_access a WHERE a.principal_id = public.cb_principal() AND a.rank >= 2));
CREATE POLICY app_update ON code_nodes FOR UPDATE TO codeboard_app USING (scope_id IN (SELECT a.scope_id FROM public.scope_access a WHERE a.principal_id = public.cb_principal() AND a.rank >= 2)) WITH CHECK (scope_id IN (SELECT a.scope_id FROM public.scope_access a WHERE a.principal_id = public.cb_principal() AND a.rank >= 2));
CREATE POLICY graph_select ON code_nodes FOR SELECT TO codeboard_graph USING (true);
CREATE POLICY operator_all ON code_nodes TO codeboard_operator USING (true) WITH CHECK (true);
CREATE POLICY reference_own ON code_nodes TO codeboard_reference USING (org_id = (SELECT public.cb_reference_org())) WITH CHECK (org_id = (SELECT public.cb_reference_org()));
ALTER TABLE code_edges ENABLE ROW LEVEL SECURITY;
ALTER TABLE code_edges FORCE ROW LEVEL SECURITY;
CREATE POLICY app_select ON code_edges FOR SELECT TO codeboard_app USING (scope_id IN (SELECT a.scope_id FROM public.scope_access a WHERE a.principal_id = public.cb_principal()));
CREATE POLICY app_select_reference ON code_edges FOR SELECT TO codeboard_app USING (org_id = (SELECT public.cb_reference_org() WHERE public.cb_principal() IS NOT NULL));
CREATE POLICY app_delete ON code_edges FOR DELETE TO codeboard_app USING (scope_id IN (SELECT a.scope_id FROM public.scope_access a WHERE a.principal_id = public.cb_principal() AND a.rank >= 2));
CREATE POLICY app_update ON code_edges FOR UPDATE TO codeboard_app USING (scope_id IN (SELECT a.scope_id FROM public.scope_access a WHERE a.principal_id = public.cb_principal() AND a.rank >= 2)) WITH CHECK (scope_id IN (SELECT a.scope_id FROM public.scope_access a WHERE a.principal_id = public.cb_principal() AND a.rank >= 2));
CREATE POLICY graph_select ON code_edges FOR SELECT TO codeboard_graph USING (true);
CREATE POLICY operator_all ON code_edges TO codeboard_operator USING (true) WITH CHECK (true);
CREATE POLICY reference_own ON code_edges TO codeboard_reference USING (org_id = (SELECT public.cb_reference_org())) WITH CHECK (org_id = (SELECT public.cb_reference_org()));
CREATE POLICY app_insert ON code_nodes FOR INSERT TO codeboard_app WITH CHECK (scope_id IN (SELECT a.scope_id FROM public.scope_access a WHERE a.principal_id = public.cb_principal() AND a.rank >= 2));
CREATE POLICY app_insert ON code_edges FOR INSERT TO codeboard_app WITH CHECK (scope_id IN (SELECT a.scope_id FROM public.scope_access a WHERE a.principal_id = public.cb_principal() AND a.rank >= 2) AND kind <> 'semantically_similar_to' AND origin_path <> '.codeboard/through');
CREATE POLICY graph_update ON code_nodes FOR UPDATE TO codeboard_graph USING (true) WITH CHECK (true);
CREATE POLICY worker_select ON code_nodes FOR SELECT TO codeboard_worker USING (true);
CREATE POLICY graph_delete ON code_edges FOR DELETE TO codeboard_graph USING (kind = 'semantically_similar_to');
CREATE POLICY graph_delete_through ON code_edges FOR DELETE TO codeboard_graph USING (origin_path = '.codeboard/through');
CREATE POLICY graph_insert ON code_edges FOR INSERT TO codeboard_graph WITH CHECK (kind = 'semantically_similar_to' AND provenance = 'inferred');
CREATE POLICY graph_insert_through ON code_edges FOR INSERT TO codeboard_graph WITH CHECK (kind = 'calls' AND provenance = 'inferred' AND origin_path = '.codeboard/through');
ALTER TABLE code_nodes_tenant ENABLE ROW LEVEL SECURITY;
ALTER TABLE code_nodes_tenant FORCE ROW LEVEL SECURITY;
CREATE POLICY graph_select ON code_nodes_tenant FOR SELECT TO codeboard_graph USING (true);
CREATE POLICY operator_all ON code_nodes_tenant TO codeboard_operator USING (true) WITH CHECK (true);
GRANT SELECT ON code_nodes_tenant TO codeboard_graph, codeboard_graph_reader, codeboard_app;
GRANT SELECT, INSERT, DELETE, UPDATE ON code_nodes_tenant TO codeboard_operator;
ALTER TABLE code_nodes_reference ENABLE ROW LEVEL SECURITY;
ALTER TABLE code_nodes_reference FORCE ROW LEVEL SECURITY;
CREATE POLICY graph_select ON code_nodes_reference FOR SELECT TO codeboard_graph USING (true);
CREATE POLICY operator_all ON code_nodes_reference TO codeboard_operator USING (true) WITH CHECK (true);
GRANT SELECT ON code_nodes_reference TO codeboard_graph, codeboard_graph_reader, codeboard_app;
GRANT SELECT, INSERT, DELETE, UPDATE ON code_nodes_reference TO codeboard_operator;
ALTER TABLE code_edges_tenant ENABLE ROW LEVEL SECURITY;
ALTER TABLE code_edges_tenant FORCE ROW LEVEL SECURITY;
CREATE POLICY graph_select ON code_edges_tenant FOR SELECT TO codeboard_graph USING (true);
CREATE POLICY operator_all ON code_edges_tenant TO codeboard_operator USING (true) WITH CHECK (true);
GRANT SELECT ON code_edges_tenant TO codeboard_graph, codeboard_graph_reader, codeboard_app;
GRANT SELECT, INSERT, DELETE, UPDATE ON code_edges_tenant TO codeboard_operator;
ALTER TABLE code_edges_reference ENABLE ROW LEVEL SECURITY;
ALTER TABLE code_edges_reference FORCE ROW LEVEL SECURITY;
CREATE POLICY graph_select ON code_edges_reference FOR SELECT TO codeboard_graph USING (true);
CREATE POLICY operator_all ON code_edges_reference TO codeboard_operator USING (true) WITH CHECK (true);
GRANT SELECT ON code_edges_reference TO codeboard_graph, codeboard_graph_reader, codeboard_app;
GRANT SELECT, INSERT, DELETE, UPDATE ON code_edges_reference TO codeboard_operator;

-- Grants, as before.
GRANT SELECT,INSERT,DELETE ON TABLE code_edges TO codeboard_app;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE code_edges TO codeboard_operator;
GRANT SELECT,INSERT,DELETE ON TABLE code_edges TO codeboard_graph;
GRANT SELECT,INSERT,DELETE ON TABLE code_edges TO codeboard_reference;
GRANT UPDATE (provenance, confidence, origin_path, line) ON TABLE code_edges TO codeboard_app, codeboard_reference;
GRANT SELECT,INSERT,DELETE ON TABLE code_nodes TO codeboard_app;
GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE code_nodes TO codeboard_operator;
GRANT SELECT ON TABLE code_nodes TO codeboard_graph;
GRANT SELECT,INSERT,DELETE ON TABLE code_nodes TO codeboard_reference;
GRANT SELECT ON TABLE code_nodes TO codeboard_graph_reader;
GRANT SELECT (id, org_id, scope_id, graph_id, kind, name, qualified_name, file_path, signature, summary) ON TABLE code_nodes TO codeboard_worker;
GRANT UPDATE (kind, name, qualified_name, file_path, language, start_line, end_line, signature, summary, attrs, updated_at) ON TABLE code_nodes TO codeboard_app, codeboard_reference;
GRANT UPDATE (community, degree, hub_score) ON TABLE code_nodes TO codeboard_graph;
