-- A pull request as the Actions worker reads it (docs/dogfood.md, #23):
-- for the pull_request runs a label, an edit or a draft's change starts,
-- whose own event carries no head or base, and for the github.event of
-- every pull_request run, in GitHub's shape. sender is who acted; author
-- is the pull request's, whose trust a fork's run takes (not whoever
-- labeled it).

-- +goose Up
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_pull(rid uuid, number_ bigint, actor uuid) RETURNS jsonb
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
DECLARE i issues; p pulls;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO i FROM issues x WHERE x.repo_id = rid AND x.number = number_ AND x.kind = 'pull';
  IF NOT FOUND OR i.confidential OR i.deleted_at IS NOT NULL THEN
    RETURN NULL;
  END IF;
  SELECT * INTO p FROM pulls x WHERE x.issue_id = i.id;
  IF NOT FOUND THEN
    RETURN NULL;
  END IF;
  RETURN jsonb_build_object(
    'author', i.author_id,
    'sender', (SELECT jsonb_build_object('login', a.login, 'type', CASE WHEN a.kind = 'user' THEN 'User' ELSE 'Bot' END)
      FROM principals a WHERE a.id = actor),
    'pull_request', jsonb_build_object('number', i.number, 'title', i.title, 'body', i.body, 'state', i.state,
      'draft', p.draft, 'merged', p.merged_at IS NOT NULL, 'merged_at', p.merged_at, 'merge_commit_sha', p.merge_commit_sha,
      'locked', i.locked_at IS NOT NULL, 'created_at', i.created_at, 'updated_at', i.updated_at, 'closed_at', i.closed_at,
      'user', (SELECT jsonb_build_object('login', a.login, 'type', CASE WHEN a.kind = 'user' THEN 'User' ELSE 'Bot' END)
        FROM principals a WHERE a.id = i.author_id),
      'labels', (SELECT coalesce(jsonb_agg(jsonb_build_object('name', l.name, 'color', l.color, 'description', l.description)
        ORDER BY l.name), '[]') FROM issue_labels il JOIN labels l ON l.id = il.label_id WHERE il.issue_id = i.id),
      'head', jsonb_build_object('ref', p.head_ref, 'sha', p.head_sha,
        'repo', (SELECT jsonb_build_object('id', r.id, 'name', r.name, 'full_name', o.login || '/' || r.name,
          'owner', jsonb_build_object('login', o.login), 'fork', r.fork_of IS NOT NULL)
          FROM repos r JOIN orgs o ON o.id = r.org_id
          WHERE r.id = CASE WHEN p.cross_repo THEN p.head_repo_id ELSE rid END AND r.deleted_at IS NULL)),
      'base', jsonb_build_object('ref', p.base_ref, 'sha', p.base_sha,
        'repo', (SELECT jsonb_build_object('id', r.id, 'name', r.name, 'full_name', o.login || '/' || r.name,
          'owner', jsonb_build_object('login', o.login), 'fork', r.fork_of IS NOT NULL)
          FROM repos r JOIN orgs o ON o.id = r.org_id WHERE r.id = rid))));
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_actions_pull(uuid, bigint, uuid) FROM PUBLIC;
GRANT ALL ON FUNCTION hagane_actions_pull(uuid, bigint, uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION IF EXISTS hagane_actions_pull(uuid, bigint, uuid);
