-- Issue templates (docs/design/collaboration.md, C3). A template's labels
-- and assignees are set on an issue whoever opens it, because someone who
-- can push chose them; issue_labels and issue_assignees need
-- repo.issues.triage. So this function sets them, only on an issue the
-- caller has just opened: theirs, with nothing on its timeline yet. An
-- assignee sees a confidential issue, so on one of those only people who
-- read them anyway are assigned: its author chose no one. It returns whom
-- it assigned.

-- +goose Up
-- +goose StatementBegin
CREATE FUNCTION hagane_apply_issue_template(iid uuid, label_ids uuid[], assignee_ids uuid[]) RETURNS uuid[]
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE rid uuid; secret boolean; assigned uuid[];
BEGIN
  SELECT i.repo_id, i.confidential INTO rid, secret FROM issues i
   WHERE i.id = iid AND i.kind = 'issue' AND i.author_id = hagane_current_principal()
     AND 'repo.issues.create' = ANY(hagane_request_repo_perms(i.repo_id))
     AND NOT EXISTS (SELECT 1 FROM issue_events e WHERE e.issue_id = i.id);
  IF rid IS NULL THEN
    RAISE EXCEPTION 'not an issue the caller has just opened' USING ERRCODE = 'insufficient_privilege';
  END IF;
  INSERT INTO issue_labels (issue_id, label_id)
  SELECT iid, l.id FROM labels l WHERE l.id = ANY(label_ids) AND l.repo_id = rid
  ON CONFLICT DO NOTHING;
  WITH added AS (INSERT INTO issue_assignees (issue_id, principal_id)
  SELECT iid, p.id FROM principals p
   WHERE p.id = ANY(assignee_ids) AND p.deleted_at IS NULL
     AND p.enterprise_id = (SELECT r.enterprise_id FROM repos r WHERE r.id = rid)
     AND ARRAY['repo.issues.read', CASE WHEN secret THEN 'repo.issues.confidential.read' ELSE 'repo.issues.read' END]
         <@ hagane_effective_repo_perms(p.id, NULL, rid)
  ON CONFLICT DO NOTHING RETURNING principal_id)
  SELECT coalesce(array_agg(principal_id), '{}') INTO assigned FROM added;
  RETURN assigned;
END
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_apply_issue_template(uuid, uuid[], uuid[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_apply_issue_template(uuid, uuid[], uuid[]) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_apply_issue_template(uuid, uuid[], uuid[]);
