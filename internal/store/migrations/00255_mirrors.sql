-- +goose Up
-- Mirrors (docs/design/everyday.md, D9): a repo fetched from a remote
-- (pull, at most one, and the repo is then read-only but for it), or
-- pushed to remotes after each push and hourly (push, up to 10). gitdb
-- fetches and pushes (MirrorService); the remote's secret is sealed here
-- and lent to gitdb's secret store for each run only.

CREATE TABLE repo_mirrors (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  repo_id       uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  direction     text NOT NULL CHECK (direction IN ('pull', 'push')),
  url           text NOT NULL CHECK (length(url) BETWEEN 1 AND 2048),
  username      text NOT NULL DEFAULT '' CHECK (length(username) <= 255),
  -- Sealed (internal/secrets), bound to the row; '' for none.
  secret        text NOT NULL DEFAULT '',
  known_hosts   text[] NOT NULL DEFAULT '{}' CHECK (cardinality(known_hosts) <= 20),
  -- How often a pull mirror is fetched; a push mirror's hourly push.
  every         interval NOT NULL DEFAULT '8 hours' CHECK (every >= interval '10 minutes' AND every <= interval '7 days'),
  -- A pull mirror deletes branches the remote no longer has; a push
  -- mirror deletes the remote's that the repo no longer has.
  prune         boolean NOT NULL DEFAULT true,
  enabled       boolean NOT NULL DEFAULT true,
  created_by    uuid REFERENCES principals(id) ON DELETE SET NULL,
  created_at    timestamptz NOT NULL,
  next_at       timestamptz NOT NULL,
  last_at       timestamptz,
  -- ok, failed, or partial (some refs rejected).
  last_status   text CHECK (last_status IN ('ok', 'failed', 'partial')),
  last_error    text NOT NULL DEFAULT '' CHECK (length(last_error) <= 2000),
  failures      int NOT NULL DEFAULT 0,
  -- A worker's claim: none, or until when it holds it.
  lease         uuid,
  lease_until   timestamptz
);
CREATE UNIQUE INDEX repo_mirrors_one_pull ON repo_mirrors (repo_id) WHERE direction = 'pull';
CREATE INDEX repo_mirrors_repo ON repo_mirrors (repo_id, created_at);
CREATE INDEX repo_mirrors_due ON repo_mirrors (next_at) WHERE enabled;

ALTER TABLE repo_mirrors ENABLE ROW LEVEL SECURITY;
CREATE POLICY repo_mirrors_admin ON repo_mirrors FOR ALL TO hagane_app
  USING ('repo.settings.write' = ANY(hagane_request_repo_perms(repo_id)))
  WITH CHECK ('repo.settings.write' = ANY(hagane_request_repo_perms(repo_id)));
GRANT SELECT, INSERT, UPDATE, DELETE ON repo_mirrors TO hagane_app;

-- +goose StatementBegin
CREATE FUNCTION hagane_mirrors_limit() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.direction = 'push' AND (SELECT count(*) FROM repo_mirrors m WHERE m.repo_id = NEW.repo_id AND m.direction = 'push') >= 10 THEN
    RAISE EXCEPTION 'at most 10 push mirrors' USING ERRCODE = 'check_violation', CONSTRAINT = 'repo_mirrors_limit';
  END IF;
  RETURN NEW;
END $$;

-- Where a repo is mirrored from, for anyone who reads it: '' if it isn't.
CREATE FUNCTION hagane_mirrored_from(rid uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT m.url FROM repo_mirrors m WHERE m.repo_id = rid AND m.direction = 'pull' AND m.enabled
    AND 'repo.contents.read' = ANY(hagane_request_repo_perms(rid))), '')
$$;

-- Whether gitdb repo grid is a pull mirror: nobody but Hagane writes it.
CREATE FUNCTION hagane_gitdb_pull_mirror(grid bigint) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM repo_mirrors m JOIN repos r ON r.id = m.repo_id
    WHERE r.gitdb_id = grid AND m.direction = 'pull' AND m.enabled)
$$;

-- The worker's: up to lim mirrors due by now, claimed for lease until
-- until, with what a run needs. A push mirror is also due when its repo
-- was pushed to since its last run (hagane_mirror_pushed).
CREATE FUNCTION hagane_mirror_claim(now_ timestamptz, until_ timestamptz, lease_ uuid, lim integer)
RETURNS TABLE (id uuid, repo_id uuid, gitdb_id bigint, direction text, url text, username text, secret text, known_hosts text[], prune boolean,
  every interval, failures int)
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE repo_mirrors m SET lease = lease_, lease_until = until_
  FROM (SELECT x.id FROM repo_mirrors x JOIN repos r ON r.id = x.repo_id AND r.deleted_at IS NULL
        WHERE x.enabled AND x.next_at <= now_ AND (x.lease_until IS NULL OR x.lease_until < now_)
        ORDER BY x.next_at LIMIT least(greatest(lim, 1), 50) FOR UPDATE OF x SKIP LOCKED) due, repos r
  WHERE m.id = due.id AND r.id = m.repo_id
  RETURNING m.id, m.repo_id, coalesce(r.gitdb_id, 0), m.direction, m.url, m.username, m.secret, m.known_hosts, m.prune, m.every, m.failures
$$;

-- A run's end: when it's next due (sooner after a push for a push mirror,
-- backed off after failures), and what happened.
CREATE FUNCTION hagane_mirror_done(id_ uuid, lease_ uuid, at_ timestamptz, status_ text, error_ text, next_ timestamptz) RETURNS boolean
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE repo_mirrors SET last_at = at_, last_status = status_, last_error = left(error_, 2000), next_at = next_,
    failures = CASE WHEN status_ = 'failed' THEN failures + 1 ELSE 0 END, lease = NULL, lease_until = NULL
  WHERE id = id_ AND lease = lease_
  RETURNING true
$$;

-- A push to the repo makes its push mirrors due now.
CREATE FUNCTION hagane_mirror_pushed(rid uuid, now_ timestamptz) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE repo_mirrors SET next_at = least(next_at, now_) WHERE repo_id = rid AND direction = 'push' AND enabled
$$;
-- +goose StatementEnd
CREATE TRIGGER repo_mirrors_limit BEFORE INSERT ON repo_mirrors FOR EACH ROW EXECUTE FUNCTION hagane_mirrors_limit();
REVOKE ALL ON FUNCTION hagane_mirrors_limit(), hagane_mirrored_from(uuid), hagane_gitdb_pull_mirror(bigint),
  hagane_mirror_claim(timestamptz, timestamptz, uuid, integer), hagane_mirror_done(uuid, uuid, timestamptz, text, text, timestamptz),
  hagane_mirror_pushed(uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_mirrored_from(uuid), hagane_gitdb_pull_mirror(bigint),
  hagane_mirror_claim(timestamptz, timestamptz, uuid, integer), hagane_mirror_done(uuid, uuid, timestamptz, text, text, timestamptz),
  hagane_mirror_pushed(uuid, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_mirror_pushed(uuid, timestamptz);
DROP FUNCTION hagane_mirror_done(uuid, uuid, timestamptz, text, text, timestamptz);
DROP FUNCTION hagane_mirror_claim(timestamptz, timestamptz, uuid, integer);
DROP FUNCTION hagane_gitdb_pull_mirror(bigint);
DROP FUNCTION hagane_mirrored_from(uuid);
DROP TABLE repo_mirrors;
DROP FUNCTION hagane_mirrors_limit();
