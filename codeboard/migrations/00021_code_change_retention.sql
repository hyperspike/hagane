-- +goose Up
-- Retention for the ingest change log (00019,
-- docs/decisions/code-graph-cycles-and-diff.md, "Ingest history").
--
-- The change log stays append-only: nobody may update or truncate it, and
-- the only rows anyone may delete are those whose ingest is older than the
-- retention period, so recent history cannot be rewritten, by the
-- operator either. The graph worker prunes expired rows through
-- cb_prune_code_graph_changes; graph_diff refuses ranges reaching past
-- retention rather than returning a partial diff.

CREATE TABLE code_change_log_settings (
    id             boolean PRIMARY KEY DEFAULT true CHECK (id),
    retention_days integer NOT NULL DEFAULT 180 CHECK (retention_days BETWEEN 1 AND 36500)
);
INSERT INTO code_change_log_settings DEFAULT VALUES;
-- Deployment-wide, not tenant data: readable by the roles that need it,
-- changed by the operator only.
GRANT SELECT ON code_change_log_settings TO codeboard_app, codeboard_graph;
GRANT SELECT, UPDATE ON code_change_log_settings TO codeboard_operator;

-- Deletes only of expired rows; updates and truncation never. SECURITY
-- DEFINER so the age check reads the commit even when RLS would hide it
-- from the caller; search_path pinned (TestFunctionsIgnoreTempTables).
-- +goose StatementBegin
CREATE FUNCTION cb_code_graph_changes_guard() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    IF TG_OP = 'DELETE' AND EXISTS (
        SELECT 1 FROM public.code_graph_commits c, public.code_change_log_settings s
        WHERE c.id = OLD.commit_id AND c.ingested_at < now() - make_interval(days => s.retention_days)) THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'table % is append-only (% rejected; only change rows past retention may be deleted)', TG_TABLE_NAME, TG_OP
        USING ERRCODE = 'insufficient_privilege';
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_code_graph_changes_guard() FROM PUBLIC;
DROP TRIGGER code_graph_changes_append_only ON code_graph_changes;
CREATE TRIGGER code_graph_changes_append_only BEFORE UPDATE OR DELETE ON code_graph_changes
    FOR EACH ROW EXECUTE FUNCTION cb_code_graph_changes_guard();

-- Deletes at most max_rows expired change rows and returns how many. The
-- graph worker calls it; it deletes nothing else, whoever calls it.
-- +goose StatementBegin
CREATE FUNCTION cb_prune_code_graph_changes(max_rows integer) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE n bigint;
BEGIN
    DELETE FROM public.code_graph_changes ch
    WHERE (ch.commit_id, ch.seq) IN (
        SELECT x.commit_id, x.seq FROM public.code_graph_changes x
        JOIN public.code_graph_commits c ON c.id = x.commit_id
        CROSS JOIN public.code_change_log_settings s
        WHERE c.ingested_at < now() - make_interval(days => s.retention_days)
        LIMIT greatest(max_rows, 0));
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_prune_code_graph_changes(integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_prune_code_graph_changes(integer) TO codeboard_graph, codeboard_operator;
