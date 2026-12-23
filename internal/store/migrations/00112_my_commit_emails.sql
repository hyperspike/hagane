-- +goose Up
-- The emails a commit verifies by (a user's SCIM emails, in lower case)
-- in one place, so the keys page can show users their own, and commit
-- verification and that page can't disagree.
-- +goose StatementBegin
CREATE FUNCTION hagane_commit_emails(p uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT array_agg(DISTINCT lower(e->>'value') ORDER BY lower(e->>'value'))
    FROM scim_users s, jsonb_array_elements(s.emails) e
    WHERE s.principal_id = p AND e->>'value' IS NOT NULL), '{}')
$$;

CREATE FUNCTION hagane_my_commit_emails() RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT hagane_commit_emails(hagane_current_principal())
$$;

CREATE OR REPLACE FUNCTION hagane_commit_keys_for(repo uuid, ids text[])
RETURNS TABLE (key_id uuid, kind text, public_key text, fingerprint text, login text, emails text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT k.id, k.kind, k.public_key, k.fingerprint, p.login, hagane_commit_emails(p.id)
  FROM repos r
  JOIN commit_signing_keys k ON k.enterprise_id = r.enterprise_id AND k.deleted_at IS NULL AND k.key_ids && ids
  JOIN principals p ON p.id = k.principal_id AND p.deleted_at IS NULL
  WHERE r.id = repo
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_commit_emails(uuid), hagane_my_commit_emails() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_my_commit_emails() TO hagane_app;

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_commit_keys_for(repo uuid, ids text[])
RETURNS TABLE (key_id uuid, kind text, public_key text, fingerprint text, login text, emails text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT k.id, k.kind, k.public_key, k.fingerprint, p.login,
    coalesce((SELECT array_agg(lower(e->>'value')) FROM scim_users s, jsonb_array_elements(s.emails) e
              WHERE s.principal_id = p.id AND e->>'value' IS NOT NULL), '{}')
  FROM repos r
  JOIN commit_signing_keys k ON k.enterprise_id = r.enterprise_id AND k.deleted_at IS NULL AND k.key_ids && ids
  JOIN principals p ON p.id = k.principal_id AND p.deleted_at IS NULL
  WHERE r.id = repo
$$;
-- +goose StatementEnd
DROP FUNCTION hagane_my_commit_emails();
DROP FUNCTION hagane_commit_emails(uuid);
