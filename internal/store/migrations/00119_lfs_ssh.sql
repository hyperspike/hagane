-- Git LFS for SSH clones (docs/design/lfs.md §8): gitdb's SSH door asks
-- Hagane for a token when git-lfs runs git-lfs-authenticate. A user's key
-- acts as its user. A deploy key has no principal: its requests name the
-- key in hagane.lfs_deploy_key, and only LFS's own functions look there.

-- +goose Up
-- +goose StatementBegin
-- What the request may do with the repo's files: its principal's
-- permissions, or a live deploy key's on its own repo.
CREATE FUNCTION hagane_lfs_perms(rid uuid) RETURNS text[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE cred bigint := nullif(current_setting('hagane.lfs_deploy_key', true), '')::bigint; w boolean;
BEGIN
  IF cred IS NULL OR hagane_current_principal() IS NOT NULL THEN
    RETURN hagane_request_repo_perms(rid);
  END IF;
  SELECT d.write INTO w FROM deploy_keys d JOIN repos r ON r.id = d.repo_id AND r.deleted_at IS NULL
  WHERE d.gitdb_id = cred AND d.deleted_at IS NULL AND d.repo_id = rid;
  IF NOT FOUND THEN
    RETURN '{}';
  END IF;
  RETURN CASE WHEN w THEN ARRAY['repo.branches.write', 'repo.contents.read'] ELSE ARRAY['repo.contents.read'] END;
END $$;

CREATE OR REPLACE FUNCTION hagane_lfs_find(rid uuid, oids text[]) RETURNS TABLE (oid text, size bigint, blob_key text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT o.oid, o.size, o.blob_key FROM lfs_objects o JOIN repos r ON r.id = rid AND r.enterprise_id = o.enterprise_id
  WHERE o.oid = ANY(oids) AND EXISTS (SELECT 1 FROM lfs_links l WHERE l.repo_id = rid AND l.object_id = o.id)
    AND 'repo.contents.read' = ANY(hagane_lfs_perms(rid))
$$;

CREATE OR REPLACE FUNCTION hagane_lfs_bytes(rid uuid) RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(sum(o.size), 0)::bigint FROM lfs_links l JOIN lfs_objects o ON o.id = l.object_id
  WHERE l.repo_id = rid AND NOT l.inherited AND 'repo.branches.write' = ANY(hagane_lfs_perms(rid))
$$;

CREATE OR REPLACE FUNCTION hagane_lfs_add(rid uuid, oid_ text, size_ bigint, key_ text, quota bigint, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT coalesce('repo.branches.write' = ANY(hagane_lfs_perms(rid)), false)
     OR EXISTS (SELECT 1 FROM repos r WHERE r.id = rid AND r.archived) THEN
    RAISE EXCEPTION 'you may not push to the repo' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN hagane_lfs_link(rid, oid_, size_, key_, quota, hagane_current_principal(), now_at);
END $$;

-- For git-lfs-authenticate: gitdb's repo by name, and the principal gitdb
-- calls gp; none for the user that holds deploy keys.
CREATE FUNCTION hagane_lfs_ssh(gp bigint, grid bigint) RETURNS TABLE (principal uuid, owner text, name text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT (SELECT p.id FROM principals p WHERE p.gitdb_id = gp AND p.deleted_at IS NULL), o.login, r.name
  FROM repos r JOIN orgs o ON o.id = r.org_id WHERE r.gitdb_id = grid AND r.deleted_at IS NULL;
END $$;

-- The repo of the request's deploy key, by its address; none when the key
-- is gone or another repo's.
CREATE FUNCTION hagane_lfs_deploy_repo(owner_ text, name_ text)
RETURNS TABLE (id uuid, enterprise_id uuid, org_id uuid, gitdb_id bigint, owner text, name text, archived boolean, perms text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT r.id, r.enterprise_id, r.org_id, coalesce(r.gitdb_id, 0), o.login, r.name, r.archived, hagane_lfs_perms(r.id)
  FROM deploy_keys d JOIN repos r ON r.id = d.repo_id AND r.deleted_at IS NULL JOIN orgs o ON o.id = r.org_id
  WHERE d.gitdb_id = nullif(current_setting('hagane.lfs_deploy_key', true), '')::bigint AND d.deleted_at IS NULL
    AND hagane_current_principal() IS NULL AND lower(o.login) = lower(owner_) AND lower(r.name) = lower(name_)
$$;

-- A deploy key's upload in the audit log, which it can't write itself.
CREATE FUNCTION hagane_lfs_audit_deploy(rid uuid, ip text, ua text, detail_ jsonb, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF hagane_current_principal() IS NOT NULL OR NOT 'repo.branches.write' = ANY(hagane_lfs_perms(rid)) THEN
    RAISE EXCEPTION 'not a deploy key that may push' USING ERRCODE = 'insufficient_privilege';
  END IF;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_id, actor_login, actor_kind, resource, source_ip, user_agent, detail, org_id)
  SELECT r.enterprise_id, now_at, 'lfs.object.uploaded', 'lfsUpload', d.id, d.title, 'deploy_key', 'repo:' || r.id, ip, ua, detail_, r.org_id
  FROM deploy_keys d JOIN repos r ON r.id = d.repo_id
  WHERE d.gitdb_id = current_setting('hagane.lfs_deploy_key')::bigint AND d.deleted_at IS NULL;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_lfs_perms(uuid), hagane_lfs_ssh(bigint, bigint), hagane_lfs_deploy_repo(text, text),
  hagane_lfs_audit_deploy(uuid, text, text, jsonb, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_lfs_perms(uuid), hagane_lfs_ssh(bigint, bigint), hagane_lfs_deploy_repo(text, text),
  hagane_lfs_audit_deploy(uuid, text, text, jsonb, timestamptz) TO hagane_app;

-- A deploy key's push heeds others' locks; it holds none.
DROP POLICY lfs_locks_read ON lfs_locks;
CREATE POLICY lfs_locks_read ON lfs_locks FOR SELECT TO hagane_app
  USING ('repo.contents.read' = ANY(hagane_lfs_perms(repo_id)));

-- +goose Down
DROP POLICY lfs_locks_read ON lfs_locks;
CREATE POLICY lfs_locks_read ON lfs_locks FOR SELECT TO hagane_app
  USING ('repo.contents.read' = ANY(hagane_request_repo_perms(repo_id)));
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_lfs_find(rid uuid, oids text[]) RETURNS TABLE (oid text, size bigint, blob_key text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT o.oid, o.size, o.blob_key FROM lfs_objects o JOIN repos r ON r.id = rid AND r.enterprise_id = o.enterprise_id
  WHERE o.oid = ANY(oids) AND EXISTS (SELECT 1 FROM lfs_links l WHERE l.repo_id = rid AND l.object_id = o.id)
    AND 'repo.contents.read' = ANY(hagane_request_repo_perms(rid))
$$;
CREATE OR REPLACE FUNCTION hagane_lfs_bytes(rid uuid) RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(sum(o.size), 0)::bigint FROM lfs_links l JOIN lfs_objects o ON o.id = l.object_id
  WHERE l.repo_id = rid AND NOT l.inherited AND 'repo.branches.write' = ANY(hagane_request_repo_perms(rid))
$$;
CREATE OR REPLACE FUNCTION hagane_lfs_add(rid uuid, oid_ text, size_ bigint, key_ text, quota bigint, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT coalesce('repo.branches.write' = ANY(hagane_request_repo_perms(rid)), false)
     OR EXISTS (SELECT 1 FROM repos r WHERE r.id = rid AND r.archived) THEN
    RAISE EXCEPTION 'you may not push to the repo' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN hagane_lfs_link(rid, oid_, size_, key_, quota, hagane_current_principal(), now_at);
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_lfs_audit_deploy(uuid, text, text, jsonb, timestamptz);
DROP FUNCTION hagane_lfs_deploy_repo(text, text);
DROP FUNCTION hagane_lfs_ssh(bigint, bigint);
DROP FUNCTION hagane_lfs_perms(uuid);
