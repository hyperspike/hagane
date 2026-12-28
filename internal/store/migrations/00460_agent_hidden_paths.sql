-- Hiding chosen files from agents (docs/design/agent-hidden-files.md).
-- An org's patterns (repo_id NULL) apply to all its repos; a repo's are
-- added to its org's. Patterns are gitignore syntax, matched in Go
-- (internal/agenthide). They live here, not in a file of the repo, so an
-- agent can't edit what hides files from it. The table has no policies:
-- the functions below are the only way in.

-- +goose Up
CREATE TABLE agent_hidden_paths (
  org_id     uuid REFERENCES orgs ON DELETE CASCADE,
  repo_id    uuid REFERENCES repos ON DELETE CASCADE,
  patterns   text[] NOT NULL CHECK (cardinality(patterns) BETWEEN 1 AND 200),
  updated_by uuid REFERENCES principals ON DELETE SET NULL,
  updated_at timestamptz NOT NULL,
  CONSTRAINT agent_hidden_paths_scope CHECK (num_nonnulls(org_id, repo_id) = 1)
);
CREATE UNIQUE INDEX agent_hidden_paths_org ON agent_hidden_paths (org_id) WHERE org_id IS NOT NULL;
CREATE UNIQUE INDEX agent_hidden_paths_repo ON agent_hidden_paths (repo_id) WHERE repo_id IS NOT NULL;
CREATE INDEX agent_hidden_paths_updated_by ON agent_hidden_paths (updated_by);
ALTER TABLE agent_hidden_paths ENABLE ROW LEVEL SECURITY; -- no policies

-- Whether the request's caller is an agent, as hiding goes: an agent
-- principal (its own token or a task's), an outside agent (a wag
-- credential, or a principal bound to a workload, bot or agent), or the
-- job token of an agent's Actions run (whose principal is the Actions bot).
CREATE FUNCTION hagane_agent_caller() RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM principals p WHERE p.id = hagane_current_principal() AND p.kind = 'agent')
    OR EXISTS (SELECT 1 FROM agent_wag_bindings b WHERE b.principal_id = hagane_current_principal())
    OR EXISTS (SELECT 1 FROM credentials c WHERE c.id = hagane_current_credential() AND c.kind = 'wag')
    OR EXISTS (SELECT 1 FROM credentials c JOIN job_tasks t ON t.id = c.task_id JOIN workflow_jobs j ON j.id = t.job_id
               JOIN workflow_runs w ON w.id = j.run_id WHERE c.id = hagane_current_credential() AND w.trust = 'agent')
$$;

-- A repo's patterns, its org's and its own, with no check: for the
-- functions below.
CREATE FUNCTION hagane_agent_hidden_of(rid uuid, OUT org_patterns text[], OUT repo_patterns text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT h.patterns FROM agent_hidden_paths h JOIN repos r ON r.org_id = h.org_id WHERE r.id = rid), '{}'),
         coalesce((SELECT h.patterns FROM agent_hidden_paths h WHERE h.repo_id = rid), '{}')
$$;

-- What the request's caller has hidden from it in repo rid: none for
-- anyone who isn't an agent.
-- +goose StatementBegin
CREATE FUNCTION hagane_agent_hidden_paths(rid uuid, OUT org_patterns text[], OUT repo_patterns text[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  org_patterns := '{}'; repo_patterns := '{}';
  IF hagane_agent_caller() THEN
    SELECT h.org_patterns, h.repo_patterns INTO org_patterns, repo_patterns FROM hagane_agent_hidden_of(rid) h;
  END IF;
END $$;
-- +goose StatementEnd

-- The settings, for a person who may read them: an org's (rid NULL, with
-- org.agenthidden.read) or a repo's (repo.agenthidden.read), which shows
-- its org's too. ok is false when the caller may not.
-- +goose StatementBegin
CREATE FUNCTION hagane_agent_hidden_settings(oid uuid, rid uuid,
  OUT ok boolean, OUT org_patterns text[], OUT patterns text[], OUT updated_by text, OUT updated_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE h agent_hidden_paths;
BEGIN
  ok := false; org_patterns := '{}'; patterns := '{}'; updated_by := '';
  IF hagane_agent_caller() THEN
    RETURN;
  END IF;
  IF rid IS NULL THEN
    IF NOT coalesce('org.agenthidden.read' = ANY(hagane_request_org_perms(oid)), false) THEN
      RETURN;
    END IF;
    SELECT * INTO h FROM agent_hidden_paths WHERE org_id = oid;
  ELSE
    IF NOT coalesce('repo.agenthidden.read' = ANY(hagane_request_repo_perms(rid)), false) THEN
      RETURN;
    END IF;
    SELECT x.org_patterns INTO org_patterns FROM hagane_agent_hidden_of(rid) x;
    SELECT * INTO h FROM agent_hidden_paths WHERE repo_id = rid;
  END IF;
  ok := true;
  IF h.patterns IS NOT NULL THEN
    patterns := h.patterns;
    updated_at := h.updated_at;
    updated_by := coalesce((SELECT p.login FROM principals p WHERE p.id = h.updated_by), '');
  END IF;
END $$;
-- +goose StatementEnd

-- Sets an org's patterns (rid NULL) or a repo's; none removes them. It
-- returns '' or why not: 'agent' (no agent changes what hides files from
-- agents), 'forbidden'. gitdb is told, so agents' git reads are decided
-- again at once.
-- +goose StatementBegin
CREATE FUNCTION hagane_set_agent_hidden_paths(oid uuid, rid uuid, ps text[], at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  me uuid := hagane_current_principal();
  gids bigint[];
BEGIN
  IF me IS NULL OR hagane_agent_caller() THEN
    RETURN 'agent';
  END IF;
  IF rid IS NULL THEN
    IF NOT coalesce('org.agenthidden.write' = ANY(hagane_request_org_perms(oid)), false) THEN
      RETURN 'forbidden';
    END IF;
    IF cardinality(ps) = 0 THEN
      DELETE FROM agent_hidden_paths WHERE org_id = oid;
    ELSE
      INSERT INTO agent_hidden_paths (org_id, patterns, updated_by, updated_at) VALUES (oid, ps, me, at)
      ON CONFLICT (org_id) WHERE org_id IS NOT NULL DO UPDATE SET patterns = excluded.patterns, updated_by = me, updated_at = at;
    END IF;
    gids := ARRAY(SELECT r.gitdb_id FROM repos r WHERE r.org_id = oid AND r.gitdb_id IS NOT NULL);
  ELSE
    IF NOT coalesce('repo.agenthidden.write' = ANY(hagane_request_repo_perms(rid)), false)
       OR NOT EXISTS (SELECT 1 FROM repos r WHERE r.id = rid AND r.deleted_at IS NULL) THEN
      RETURN 'forbidden';
    END IF;
    IF cardinality(ps) = 0 THEN
      DELETE FROM agent_hidden_paths WHERE repo_id = rid;
    ELSE
      INSERT INTO agent_hidden_paths (repo_id, patterns, updated_by, updated_at) VALUES (rid, ps, me, at)
      ON CONFLICT (repo_id) WHERE repo_id IS NOT NULL DO UPDATE SET patterns = excluded.patterns, updated_by = me, updated_at = at;
    END IF;
    gids := ARRAY(SELECT r.gitdb_id FROM repos r WHERE r.id = rid AND r.gitdb_id IS NOT NULL
                  UNION SELECT w.wiki_gitdb_id FROM repos w WHERE w.id = rid AND w.wiki_gitdb_id IS NOT NULL);
  END IF;
  PERFORM pg_notify('hagane_authz', json_build_object('principals', '{}'::bigint[], 'repos', gids)::text);
  RETURN '';
END $$;
-- +goose StatementEnd

-- For gitdb's AuthzProvider and policy hook: the patterns that hide files
-- of gitdb repo grid from gitdb principal gp, when gp is an agent (or a
-- principal bound to an outside agent); none otherwise.
CREATE FUNCTION hagane_gitdb_agent_hidden(gp bigint, grid bigint, OUT org_patterns text[], OUT repo_patterns text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(h.org_patterns, '{}'), coalesce(h.repo_patterns, '{}')
  FROM (SELECT 1) one
  LEFT JOIN LATERAL (
    SELECT x.org_patterns, x.repo_patterns
    FROM principals p, repos r, hagane_agent_hidden_of(r.id) x
    WHERE p.gitdb_id = gp AND p.deleted_at IS NULL AND r.gitdb_id = grid AND r.deleted_at IS NULL
      AND (p.kind = 'agent' OR EXISTS (SELECT 1 FROM agent_wag_bindings b WHERE b.principal_id = p.id))
  ) h ON true
$$;

-- For the git proxy: whether a job token is an agent's run's, on a repo
-- that hides files from agents.
CREATE FUNCTION hagane_actions_git_hidden(secret bytea, now_at timestamptz) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (
    SELECT 1 FROM credentials c JOIN job_tasks t ON t.id = c.task_id AND t.status = 'running'
      JOIN workflow_jobs j ON j.id = t.job_id JOIN workflow_runs w ON w.id = j.run_id,
      hagane_agent_hidden_of(t.repo_id) x
    WHERE c.secret_hash = secret AND c.revoked_at IS NULL AND c.expires_at > now_at AND w.trust = 'agent'
      AND cardinality(x.org_patterns) + cardinality(x.repo_patterns) > 0)
$$;

-- Org export (internal/export): an org's patterns (rid NULL) or a repo's.
-- +goose StatementBegin
CREATE FUNCTION hagane_export_agent_hidden_paths(oid uuid, rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('patterns', to_jsonb(h.patterns),
    'updated_by', hagane_export_who(h.updated_by), 'updated_at', h.updated_at))
  FROM agent_hidden_paths h WHERE CASE WHEN rid IS NULL THEN h.org_id = oid ELSE h.repo_id = rid END;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_org_import_agent_hidden_paths(iid uuid, rid uuid, recs jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO agent_hidden_paths (org_id, repo_id, patterns, updated_by, updated_at)
  SELECT CASE WHEN rid IS NULL THEN i.org_id END, rid, ARRAY(SELECT jsonb_array_elements_text(x->'patterns')),
    hagane_org_import_who(iid, x->>'updated_by'), (x->>'updated_at')::timestamptz
  FROM org_imports i, jsonb_array_elements(hagane_org_import_arr(recs)) x
  WHERE i.id = iid AND jsonb_array_length(coalesce(x->'patterns', '[]')) > 0
  ON CONFLICT DO NOTHING;
  RETURN '{}';
END $$;
-- +goose StatementEnd

-- What repo rid hides from principal pid when it is an agent (by kind or
-- a WAG binding): for the merge queue's worker, which merges what pid
-- enqueued outside pid's request.
-- +goose StatementBegin
CREATE FUNCTION hagane_queue_agent_hidden(rid uuid, pid uuid, OUT org_patterns text[], OUT repo_patterns text[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  org_patterns := '{}'; repo_patterns := '{}';
  IF EXISTS (SELECT 1 FROM principals p WHERE p.id = pid AND p.kind = 'agent')
     OR EXISTS (SELECT 1 FROM agent_wag_bindings b WHERE b.principal_id = pid) THEN
    SELECT h.org_patterns, h.repo_patterns INTO org_patterns, repo_patterns FROM hagane_agent_hidden_of(rid) h;
  END IF;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_agent_caller(), hagane_agent_hidden_of(uuid), hagane_agent_hidden_paths(uuid),
  hagane_agent_hidden_settings(uuid, uuid), hagane_set_agent_hidden_paths(uuid, uuid, text[], timestamptz),
  hagane_gitdb_agent_hidden(bigint, bigint), hagane_actions_git_hidden(bytea, timestamptz),
  hagane_export_agent_hidden_paths(uuid, uuid), hagane_org_import_agent_hidden_paths(uuid, uuid, jsonb), hagane_queue_agent_hidden(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_agent_caller(), hagane_agent_hidden_paths(uuid),
  hagane_agent_hidden_settings(uuid, uuid), hagane_set_agent_hidden_paths(uuid, uuid, text[], timestamptz),
  hagane_gitdb_agent_hidden(bigint, bigint), hagane_actions_git_hidden(bytea, timestamptz),
  hagane_export_agent_hidden_paths(uuid, uuid), hagane_org_import_agent_hidden_paths(uuid, uuid, jsonb), hagane_queue_agent_hidden(uuid, uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_queue_agent_hidden(uuid, uuid);
DROP FUNCTION hagane_org_import_agent_hidden_paths(uuid, uuid, jsonb);
DROP FUNCTION hagane_export_agent_hidden_paths(uuid, uuid);
DROP FUNCTION hagane_actions_git_hidden(bytea, timestamptz);
DROP FUNCTION hagane_gitdb_agent_hidden(bigint, bigint);
DROP FUNCTION hagane_set_agent_hidden_paths(uuid, uuid, text[], timestamptz);
DROP FUNCTION hagane_agent_hidden_settings(uuid, uuid);
DROP FUNCTION hagane_agent_hidden_paths(uuid);
DROP FUNCTION hagane_agent_hidden_of(uuid);
DROP FUNCTION hagane_agent_caller();
DROP TABLE agent_hidden_paths;
