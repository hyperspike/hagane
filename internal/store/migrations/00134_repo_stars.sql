-- +goose Up
-- Stars: users mark repos they like or want to find again. Anyone who can
-- see a repo can star it, and see how many have, and who; your own list
-- shows only repos you can still see.
CREATE TABLE repo_stars (
  principal_id uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
  repo_id      uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  at           timestamptz NOT NULL,
  PRIMARY KEY (principal_id, repo_id)
);
CREATE INDEX repo_stars_repo ON repo_stars (repo_id, at DESC, principal_id);
CREATE INDEX repo_stars_mine ON repo_stars (principal_id, at DESC, repo_id);

ALTER TABLE repo_stars ENABLE ROW LEVEL SECURITY;
CREATE POLICY repo_stars_own ON repo_stars FOR ALL TO hagane_app
  USING (principal_id = hagane_current_principal())
  WITH CHECK (principal_id = hagane_current_principal() AND EXISTS (SELECT 1 FROM repos r WHERE r.id = repo_id)
    AND EXISTS (SELECT 1 FROM principals p WHERE p.id = principal_id AND p.kind = 'user' AND p.deleted_at IS NULL));
GRANT SELECT, INSERT, DELETE ON repo_stars TO hagane_app;

-- +goose StatementBegin
-- How many live users have starred a repo. The caller has been allowed to
-- see the repo already.
CREATE FUNCTION hagane_repo_star_count(repo uuid) RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT count(*) FROM repo_stars s JOIN principals p ON p.id = s.principal_id AND p.deleted_at IS NULL
  WHERE s.repo_id = repo
$$;

-- Who has starred a repo, newest first, after a cursor (at, principal).
CREATE FUNCTION hagane_repo_stargazers(repo uuid, after_at timestamptz, after_id uuid, lim int)
RETURNS TABLE (principal_id uuid, login text, at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.id, p.login, s.at FROM repo_stars s JOIN principals p ON p.id = s.principal_id AND p.deleted_at IS NULL
  WHERE s.repo_id = repo AND (after_at IS NULL OR (s.at, s.principal_id) < (after_at, after_id))
  ORDER BY s.at DESC, s.principal_id DESC
  LIMIT lim
$$;

-- A purged principal's stars go with it (its row stays as a tombstone).
CREATE FUNCTION hagane_repo_stars_purge() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM repo_stars WHERE principal_id = NEW.id;
  RETURN NULL;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_repo_star_count(uuid), hagane_repo_stargazers(uuid, timestamptz, uuid, int), hagane_repo_stars_purge() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_repo_star_count(uuid), hagane_repo_stargazers(uuid, timestamptz, uuid, int) TO hagane_app;
CREATE TRIGGER principals_repo_stars_purge AFTER UPDATE OF purged_at ON principals
  FOR EACH ROW WHEN (NEW.purged_at IS NOT NULL AND OLD.purged_at IS NULL) EXECUTE FUNCTION hagane_repo_stars_purge();

-- Your stars (/stars) are a top-level path in the SPA, so it can't be an
-- org's or a user's name. A name already taken keeps working.
INSERT INTO namespaces (name, kind, owner_id)
VALUES ('stars', 'reserved', '00000000-0000-0000-0000-000000000000')
ON CONFLICT (name) DO NOTHING;

-- +goose Down
DELETE FROM namespaces WHERE name = 'stars' AND kind = 'reserved';
DROP TRIGGER principals_repo_stars_purge ON principals;
DROP FUNCTION hagane_repo_stars_purge();
DROP FUNCTION hagane_repo_stargazers(uuid, timestamptz, uuid, int);
DROP FUNCTION hagane_repo_star_count(uuid);
DROP TABLE repo_stars;
