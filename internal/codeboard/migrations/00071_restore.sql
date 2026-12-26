-- +goose Up
-- Restore (docs/design/backup-restore.md §3; #11 slice 2): reconcile reads
-- every branch graph and the commit it reflects, so it can queue a build
-- where gitdb's branch has moved and a drop where the branch is gone.
-- +goose StatementBegin
CREATE FUNCTION cb_restore_graphs() RETURNS TABLE (repo_id uuid, ref text, head_commit text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT g.repo_id, g.ref, coalesce(g.head_commit, '') FROM code_graphs g ORDER BY 1, 2
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION cb_restore_graphs() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_restore_graphs() TO codeboard_app;

-- +goose Down
DROP FUNCTION cb_restore_graphs();
