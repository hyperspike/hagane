-- +goose Up
-- The sign-in page, and names the site's own paths need.
--
-- The sign-in page: each identity provider gets the name its button shows,
-- and the enabled providers can be listed before anyone is signed in
-- (identity_providers is otherwise unreadable to hagane_app).
ALTER TABLE identity_providers ADD COLUMN display_name text NOT NULL DEFAULT ''
  CHECK (length(display_name) <= 100);

CREATE FUNCTION hagane_sign_in_providers()
RETURNS TABLE (slug text, display_name text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT slug, coalesce(nullif(display_name, ''), slug)
  FROM identity_providers WHERE disabled_at IS NULL
  ORDER BY lower(coalesce(nullif(display_name, ''), slug)), slug
$$;
REVOKE ALL ON FUNCTION hagane_sign_in_providers() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_sign_in_providers() TO hagane_app;

-- The site's own top-level paths can't be an org's or a user's name, which
-- is the first segment of every page under it (/acme/widgets). These are
-- the server's routes (/api, /login, /logout, /mcp, /scim, the issuer's
-- /authorize, /keys and /token), the SPA's built files (/assets), and
-- pages the SPA has or will have. A name already taken keeps working.
ALTER TABLE namespaces DROP CONSTRAINT namespaces_kind_check;
ALTER TABLE namespaces ADD CONSTRAINT namespaces_kind_check CHECK (kind IN ('principal', 'org', 'reserved'));
INSERT INTO namespaces (name, kind, owner_id)
SELECT n, 'reserved', '00000000-0000-0000-0000-000000000000'
FROM unnest(ARRAY['admin', 'api', 'assets', 'authorize', 'explore', 'keys', 'login', 'logout', 'mcp', 'new',
  'notifications', 'orgs', 'repos', 'scim', 'search', 'settings', 'token', 'user', 'users']) AS n
ON CONFLICT (name) DO NOTHING;

-- +goose Down
DELETE FROM namespaces WHERE kind = 'reserved';
ALTER TABLE namespaces DROP CONSTRAINT namespaces_kind_check;
ALTER TABLE namespaces ADD CONSTRAINT namespaces_kind_check CHECK (kind IN ('principal', 'org'));
DROP FUNCTION hagane_sign_in_providers();
ALTER TABLE identity_providers DROP COLUMN display_name;
