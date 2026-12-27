-- +goose Up
-- Contributor graphs (docs/design/everyday.md, D7): commit authors matched
-- to people by an address their identity provider vouches for (SCIM's, or
-- the last OIDC sign-in's, as hagane_email_address reads them), never one
-- typed in. Only people of the caller's enterprise, and only an address
-- that is one person's: an address two people have matches nobody.

-- +goose StatementBegin
CREATE FUNCTION hagane_people_by_email(addresses text[]) RETURNS TABLE (email text, principal_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH wanted AS (SELECT DISTINCT lower(a) AS email FROM unnest(addresses[1:1000]) a WHERE a <> ''),
  known AS (
    SELECT lower(e->>'value') AS email, u.principal_id, u.provider_id
    FROM scim_users u CROSS JOIN LATERAL jsonb_array_elements(u.emails) e
    WHERE lower(e->>'value') IN (SELECT w.email FROM wanted w)
    UNION
    SELECT lower(x.email), x.principal_id, x.provider_id FROM external_identities x
    WHERE lower(x.email) IN (SELECT w.email FROM wanted w)
  )
  SELECT k.email, min(k.principal_id::text)::uuid
  FROM known k
  JOIN identity_providers ip ON ip.id = k.provider_id AND ip.disabled_at IS NULL AND ip.enterprise_id = hagane_current_enterprise()
  JOIN principals p ON p.id = k.principal_id AND p.kind = 'user' AND p.deleted_at IS NULL
  GROUP BY k.email HAVING count(DISTINCT k.principal_id) = 1
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_people_by_email(text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_people_by_email(text[]) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_people_by_email(text[]);
