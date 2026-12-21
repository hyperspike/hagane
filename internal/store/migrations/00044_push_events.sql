-- +goose Up
-- Push events (internal/server/pushes.go): Hagane consumes gitdb's
-- StreamRefUpdates, the ref log of every committed ref change, by git or
-- by API. For each change it writes a push.* event to the outbox, keeps
-- open pull requests on the branch up to date (head_sha, a head_updated
-- entry, pull.synchronize; a fork's head mirrored into the base), and
-- notes a pull request whose head reached its base outside Hagane as
-- merged. The consumer runs as no one, through these functions alone,
-- which refuse a request principal (as the webhook worker's do).

-- Where the consumer resumes, by stream name.
CREATE TABLE gitdb_cursors (
  name       text PRIMARY KEY,
  cursor     text NOT NULL,
  updated_at timestamptz NOT NULL
);
-- The ref transactions handled: delivery is at least once, so a handler
-- runs once per (repo, generation).
CREATE TABLE ref_events_seen (
  repo_id    uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  generation bigint NOT NULL,
  at         timestamptz NOT NULL,
  PRIMARY KEY (repo_id, generation)
);
CREATE INDEX ref_events_seen_at ON ref_events_seen (at);

-- +goose StatementBegin
CREATE FUNCTION hagane_worker_only() RETURNS void
LANGUAGE plpgsql STABLE AS $$
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    RAISE EXCEPTION 'a worker''s function' USING ERRCODE = 'insufficient_privilege';
  END IF;
END $$;

CREATE FUNCTION hagane_push_cursor(name_ text) RETURNS text
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN coalesce((SELECT cursor FROM gitdb_cursors WHERE name = name_), '');
END $$;

CREATE FUNCTION hagane_push_set_cursor(name_ text, cursor_ text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO gitdb_cursors (name, cursor, updated_at) VALUES (name_, cursor_, now_at)
  ON CONFLICT (name) DO UPDATE SET cursor = EXCLUDED.cursor, updated_at = EXCLUDED.updated_at;
END $$;

-- The repo a ref transaction is about (by Hagane id, or else gitdb id),
-- once: none when it was handled already, or isn't a live Hagane repo.
CREATE FUNCTION hagane_push_begin(rid uuid, gid bigint, gen bigint, now_at timestamptz)
RETURNS TABLE (id uuid, enterprise_id uuid, org_id uuid, gitdb_id bigint, full_name text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r repos;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO r FROM repos x WHERE x.deleted_at IS NULL AND (x.id = rid OR (rid IS NULL AND x.gitdb_id = gid));
  IF NOT FOUND THEN RETURN; END IF;
  INSERT INTO ref_events_seen (repo_id, generation, at) VALUES (r.id, gen, now_at) ON CONFLICT DO NOTHING;
  IF NOT FOUND THEN RETURN; END IF;
  RETURN QUERY SELECT r.id, r.enterprise_id, r.org_id, r.gitdb_id, o.login || '/' || r.name FROM orgs o WHERE o.id = r.org_id;
END $$;

-- Who pushed: the user a service acted for, or the pusher, by gitdb id.
CREATE FUNCTION hagane_push_actor(principal_gid bigint, acting_gid bigint)
RETURNS TABLE (id uuid, login text, kind text, on_behalf_of uuid, on_behalf_login text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT p.id, p.login, p.kind, p.on_behalf_of, coalesce(h.login, '')
  FROM principals p LEFT JOIN principals h ON h.id = p.on_behalf_of
  WHERE p.gitdb_id = CASE WHEN acting_gid <> 0 THEN acting_gid ELSE principal_gid END AND p.deleted_at IS NULL;
END $$;

-- An outbox event about repo rid, by actor. With none (a write by
-- Hagane's service account, or by someone gitdb knows and Hagane doesn't)
-- the event's actor is Hagane itself: login hagane, a bot.
CREATE FUNCTION hagane_push_event(rid uuid, typ text, perm_ text, actor uuid, payload_ jsonb, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO events (enterprise_id, type, org_id, repo_id, perm, actor_id, actor_login, actor_kind, on_behalf_of, on_behalf_login, payload, at)
  SELECT r.enterprise_id, typ, r.org_id, r.id, perm_, p.id, coalesce(p.login, 'hagane'), coalesce(p.kind, 'bot'), p.on_behalf_of,
    coalesce(h.login, ''), payload_, now_at
  FROM repos r LEFT JOIN principals p ON p.id = actor LEFT JOIN principals h ON h.id = p.on_behalf_of
  WHERE r.id = rid;
END $$;

-- The open pull requests a change to branch ref of repo rid touches: as
-- their head (in rid, or from rid as a fork) or as their base.
CREATE FUNCTION hagane_push_pulls(rid uuid, ref text)
RETURNS TABLE (issue_id uuid, number bigint, base_repo uuid, base_gitdb bigint, side text, cross_repo boolean,
               head_ref text, base_ref text, head_sha text, base_sha text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  SELECT p.issue_id, i.number, p.repo_id, r.gitdb_id, s.side, p.cross_repo, p.head_ref, p.base_ref, p.head_sha, p.base_sha
  FROM pulls p JOIN issues i ON i.id = p.issue_id AND i.state = 'open' AND i.deleted_at IS NULL
  JOIN repos r ON r.id = p.repo_id
  CROSS JOIN LATERAL (VALUES
    (CASE WHEN p.head_ref = ref AND rid = CASE WHEN p.cross_repo THEN p.head_repo_id ELSE p.repo_id END THEN 'head' END),
    (CASE WHEN p.base_ref = ref AND p.repo_id = rid THEN 'base' END)) AS s(side)
  WHERE p.merged_at IS NULL AND s.side IS NOT NULL;
END $$;

-- The head moved to after (by a push): unless Hagane recorded it already.
CREATE FUNCTION hagane_pull_synchronize(issue uuid, after text, actor uuid, payload_ jsonb, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE p pulls; behalf uuid;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO p FROM pulls WHERE issue_id = issue FOR UPDATE;
  IF NOT FOUND OR p.merged_at IS NOT NULL OR p.head_sha = after THEN RETURN false; END IF;
  UPDATE pulls SET head_sha = after WHERE issue_id = issue;
  SELECT on_behalf_of INTO behalf FROM principals WHERE id = actor;
  INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, on_behalf_of, data, at)
  VALUES (issue, p.repo_id, 'head_updated', actor, behalf, jsonb_build_object('method', 'push', 'from', p.head_sha, 'to', after), now_at);
  UPDATE issues SET updated_at = now_at WHERE id = issue;
  PERFORM hagane_push_event(p.repo_id, 'pull.synchronize', 'repo.pulls.read', actor, payload_ || jsonb_build_object('before', p.head_sha), now_at);
  RETURN true;
END $$;

CREATE FUNCTION hagane_pull_base_moved(issue uuid, after text) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE pulls SET base_sha = after WHERE issue_id = issue AND merged_at IS NULL;
END $$;

-- The head reached the base outside Hagane (a push to the base that
-- contains it): the pull request is merged, by the pusher, at sha.
CREATE FUNCTION hagane_pull_merged_outside(issue uuid, sha text, actor uuid, payload_ jsonb, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE p pulls; behalf uuid;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO p FROM pulls WHERE issue_id = issue FOR UPDATE;
  IF NOT FOUND OR p.merged_at IS NOT NULL THEN RETURN false; END IF;
  UPDATE pulls SET merged_at = now_at, merged_by = actor, merge_commit_sha = sha, base_sha = sha WHERE issue_id = issue;
  UPDATE issues SET state = 'closed', state_reason = 'completed', closed_at = now_at, closed_by = actor, updated_at = now_at
  WHERE id = issue AND state = 'open';
  SELECT on_behalf_of INTO behalf FROM principals WHERE id = actor;
  INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, on_behalf_of, data, at)
  VALUES (issue, p.repo_id, 'merged', actor, behalf, jsonb_build_object('sha', sha, 'base', p.base_ref, 'outside', true), now_at);
  PERFORM hagane_push_event(p.repo_id, 'pull.merged', 'repo.pulls.read', actor, payload_, now_at);
  RETURN true;
END $$;

CREATE FUNCTION hagane_push_prune(before timestamptz) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n bigint;
BEGIN
  PERFORM hagane_worker_only();
  DELETE FROM ref_events_seen WHERE at < before;
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_push_cursor(text), hagane_push_set_cursor(text, text, timestamptz),
  hagane_push_begin(uuid, bigint, bigint, timestamptz), hagane_push_actor(bigint, bigint),
  hagane_push_event(uuid, text, text, uuid, jsonb, timestamptz), hagane_push_pulls(uuid, text),
  hagane_pull_synchronize(uuid, text, uuid, jsonb, timestamptz), hagane_pull_base_moved(uuid, text),
  hagane_pull_merged_outside(uuid, text, uuid, jsonb, timestamptz), hagane_push_prune(timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_push_cursor(text), hagane_push_set_cursor(text, text, timestamptz),
  hagane_push_begin(uuid, bigint, bigint, timestamptz), hagane_push_actor(bigint, bigint),
  hagane_push_event(uuid, text, text, uuid, jsonb, timestamptz), hagane_push_pulls(uuid, text),
  hagane_pull_synchronize(uuid, text, uuid, jsonb, timestamptz), hagane_pull_base_moved(uuid, text),
  hagane_pull_merged_outside(uuid, text, uuid, jsonb, timestamptz), hagane_push_prune(timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_push_prune(timestamptz);
DROP FUNCTION hagane_pull_merged_outside(uuid, text, uuid, jsonb, timestamptz);
DROP FUNCTION hagane_pull_base_moved(uuid, text);
DROP FUNCTION hagane_pull_synchronize(uuid, text, uuid, jsonb, timestamptz);
DROP FUNCTION hagane_push_pulls(uuid, text);
DROP FUNCTION hagane_push_event(uuid, text, text, uuid, jsonb, timestamptz);
DROP FUNCTION hagane_push_actor(bigint, bigint);
DROP FUNCTION hagane_push_begin(uuid, bigint, bigint, timestamptz);
DROP FUNCTION hagane_push_set_cursor(text, text, timestamptz);
DROP FUNCTION hagane_push_cursor(text);
DROP FUNCTION hagane_worker_only();
DROP TABLE ref_events_seen;
DROP TABLE gitdb_cursors;
