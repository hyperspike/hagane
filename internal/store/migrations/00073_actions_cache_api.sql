-- +goose Up
-- S4 A9: people list a repo's cache entries with repo.actions.read, and
-- delete them with repo.actions.write: one, or every one with a key (how
-- a poisoned entry is purged). Their chunks go through blob_garbage.

CREATE POLICY actions_caches_read ON actions_caches FOR SELECT TO hagane_app
  USING (status = 'committed' AND 'repo.actions.read' = ANY(hagane_request_repo_perms(repo_id)));
GRANT SELECT ON actions_caches TO hagane_app;

-- Deletes rid's committed entries: id's, or (id NULL) every one with
-- key_, at ref_ unless it's NULL. NULL without repo.actions.write;
-- otherwise the deleted, which may be none.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_cache_remove(rid uuid, cid bigint, key_ text, ref_ text)
RETURNS TABLE (id bigint, key text, version text, ref text, tier text, size bigint, created_at timestamptz, used_at timestamptz)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT 'repo.actions.write' = ANY(hagane_request_repo_perms(rid)) THEN
    RETURN;
  END IF;
  RETURN QUERY DELETE FROM actions_caches c
  WHERE c.repo_id = rid AND c.status = 'committed'
    AND (cid IS NOT NULL AND c.id = cid OR cid IS NULL AND c.key = key_ AND (ref_ IS NULL OR c.ref = ref_))
  RETURNING c.id, c.key, c.version, c.ref, c.tier, c.size, c.created_at, c.used_at;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_actions_cache_remove(uuid, bigint, text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_cache_remove(uuid, bigint, text, text) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_actions_cache_remove(uuid, bigint, text, text);
REVOKE SELECT ON actions_caches FROM hagane_app;
DROP POLICY actions_caches_read ON actions_caches;
