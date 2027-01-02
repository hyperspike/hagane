-- Hard column limits on a board (docs/design/planning.md, "Hard column
-- limits as built").
--
-- A view's column_limits keeps, for each column, either a number (a soft
-- limit, as before) or {"limit": n, "hard": true}. Nothing here changes
-- the column: every limit there is stays soft, the trigger that takes
-- out gone option ids (hagane_project_view_columns_gone) removes keys
-- whatever their value, and org export and import copy the object as it
-- is.
--
-- hagane_project_column_count counts a column for the check a person's
-- or agent's write makes before it commits: every unarchived item of the
-- project whose value of the field is the column's (col, an option or
-- iteration id, or none), whoever may read it and whatever a view
-- filters, less the items of deleted issues and repos, which no one
-- sees. It first takes a transaction lock on the field's columns, held to
-- the commit, so two writes into one column count one after the other:
-- the second counts after the first has committed (read committed), and
-- one of two racing for the last place is refused. The caller takes the
-- locks of several fields in the fields' id order.

-- +goose Up
-- +goose StatementBegin
CREATE FUNCTION hagane_project_column_count(pid uuid, fid uuid, col text) RETURNS bigint
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
BEGIN
  IF NOT coalesce('project.write' = ANY(hagane_request_project_perms(pid)), false) THEN
    RAISE EXCEPTION 'project.write is needed' USING ERRCODE = 'insufficient_privilege';
  END IF;
  IF NOT EXISTS (SELECT 1 FROM project_fields f WHERE f.id = fid AND f.project_id = pid) THEN
    RETURN 0;
  END IF;
  PERFORM pg_advisory_xact_lock(hashtextextended('hagane_project_column:' || fid::text, 0));
  RETURN (SELECT count(*) FROM project_items it
    LEFT JOIN project_item_values v ON v.item_id = it.id AND v.field_id = fid
    LEFT JOIN issues i ON i.id = it.issue_id
    LEFT JOIN repos r ON r.id = i.repo_id
    WHERE it.project_id = pid AND it.archived_at IS NULL
      AND (it.issue_id IS NULL OR (i.deleted_at IS NULL AND r.deleted_at IS NULL))
      AND CASE WHEN col = 'none' THEN v.option_id IS NULL AND v.iteration_id IS NULL
        ELSE coalesce(v.option_id, v.iteration_id)::text = col END);
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_project_column_count(uuid, uuid, text) FROM PUBLIC;
GRANT ALL ON FUNCTION hagane_project_column_count(uuid, uuid, text) TO hagane_app;

-- +goose Down
-- Hard limits go back to soft ones, the shape the code before this reads.
UPDATE project_views w SET column_limits = (SELECT coalesce(jsonb_object_agg(e.key,
    CASE WHEN jsonb_typeof(e.value) = 'object' THEN e.value->'limit' ELSE e.value END), '{}')
  FROM jsonb_each(w.column_limits) e)
WHERE EXISTS (SELECT 1 FROM jsonb_each(w.column_limits) e WHERE jsonb_typeof(e.value) = 'object');
DROP FUNCTION IF EXISTS hagane_project_column_count(uuid, uuid, text);
