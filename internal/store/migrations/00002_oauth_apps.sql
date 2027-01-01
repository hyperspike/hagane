-- OAuth apps (docs/design/tool-compat.md §5, docs/guides/oauth-apps.md):
-- Hagane as an OAuth 2.0 / OpenID Connect provider. An app is the
-- enterprise's or an org's; people let it in (a grant), it trades a code
-- for an access token (a credential, kind token, of an hour) and a
-- refresh token that is replaced at each use, and reuse of either a code
-- or a refresh token revokes what they issued.
--
-- The token endpoint's caller is anonymous (the client authenticates with
-- its own secret), so what it does is in SECURITY DEFINER functions, as
-- devices' are (hagane_device_*); the apps' owners reach oauth_apps
-- through row-level security.

-- +goose Up
-- +goose StatementBegin
CREATE TABLE oauth_apps (
    -- The client_id, generated, never chosen.
    id uuid DEFAULT gen_random_uuid() PRIMARY KEY,
    enterprise_id uuid NOT NULL REFERENCES enterprises(id) ON DELETE CASCADE,
    org_id uuid REFERENCES orgs(id) ON DELETE CASCADE,
    name text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    redirect_uris text[] NOT NULL CHECK (cardinality(redirect_uris) BETWEEN 1 AND 32),
    confidential boolean NOT NULL,
    trusted boolean NOT NULL DEFAULT false,
    -- sha256 of the client secret; a public app has none.
    secret_hash bytea UNIQUE,
    secret_created_at timestamptz,
    created_by uuid REFERENCES principals(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    deleted_at timestamptz,
    -- Only the enterprise's own apps skip consent.
    CONSTRAINT oauth_apps_trusted_enterprise CHECK (NOT trusted OR org_id IS NULL),
    CONSTRAINT oauth_apps_secret CHECK (deleted_at IS NOT NULL OR confidential = (secret_hash IS NOT NULL)),
    CONSTRAINT oauth_apps_secret_at CHECK ((secret_hash IS NULL) = (secret_created_at IS NULL))
);
CREATE INDEX oauth_apps_enterprise ON oauth_apps (enterprise_id, created_at, id) WHERE deleted_at IS NULL AND org_id IS NULL;
CREATE INDEX oauth_apps_org ON oauth_apps (org_id, created_at, id) WHERE deleted_at IS NULL AND org_id IS NOT NULL;
-- A name is its owner's one app of that name (forge-operator adopts an app
-- it made by its name).
CREATE UNIQUE INDEX oauth_apps_enterprise_name ON oauth_apps (enterprise_id, name) WHERE deleted_at IS NULL AND org_id IS NULL;
CREATE UNIQUE INDEX oauth_apps_org_name ON oauth_apps (org_id, name) WHERE deleted_at IS NULL AND org_id IS NOT NULL;

-- A person's consent to an app, with the scopes they granted it; a request
-- for no more than these isn't asked again.
CREATE TABLE oauth_grants (
    app_id uuid NOT NULL REFERENCES oauth_apps(id) ON DELETE CASCADE,
    principal_id uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
    scopes text[] NOT NULL,
    granted_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (app_id, principal_id)
);
CREATE INDEX oauth_grants_principal ON oauth_grants (principal_id, granted_at DESC);

-- An authorization request waiting on the consent page, for the session
-- that made it.
CREATE TABLE oauth_requests (
    id uuid DEFAULT gen_random_uuid() PRIMARY KEY,
    app_id uuid NOT NULL REFERENCES oauth_apps(id) ON DELETE CASCADE,
    principal_id uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
    session_id uuid NOT NULL REFERENCES credentials(id) ON DELETE CASCADE,
    redirect_uri text NOT NULL,
    scopes text[] NOT NULL,
    permissions text[] NOT NULL,
    state text NOT NULL DEFAULT '' CHECK (length(state) <= 1024),
    nonce text NOT NULL DEFAULT '' CHECK (length(nonce) <= 512),
    code_challenge text NOT NULL DEFAULT '' CHECK (code_challenge = '' OR code_challenge ~ '^[A-Za-z0-9_-]{43}$'),
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL
);
CREATE INDEX oauth_requests_expires ON oauth_requests (expires_at);

-- The chain of tokens one code started: its refresh token, the one before
-- it (whose reuse revokes the chain), and its current access token.
CREATE TABLE oauth_tokens (
    id uuid DEFAULT gen_random_uuid() PRIMARY KEY,
    app_id uuid NOT NULL REFERENCES oauth_apps(id) ON DELETE CASCADE,
    principal_id uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
    scopes text[] NOT NULL,
    permissions text[] NOT NULL,
    auth_time timestamptz NOT NULL,
    refresh_hash bytea UNIQUE,
    prev_refresh_hash bytea UNIQUE,
    credential_id uuid REFERENCES credentials(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL,
    refreshed_at timestamptz NOT NULL,
    refresh_expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    revoke_reason text NOT NULL DEFAULT '' CHECK (revoke_reason IN ('', 'person', 'reused', 'code_reused', 'credential', 'app')),
    CONSTRAINT oauth_tokens_revoked CHECK ((revoked_at IS NULL) = (revoke_reason = ''))
);
CREATE INDEX oauth_tokens_app_principal ON oauth_tokens (app_id, principal_id) WHERE revoked_at IS NULL;

-- A code, used once within its minute, bound to its app, redirect
-- address, PKCE challenge and nonce. token_id is what it issued, revoked
-- if it is presented again.
CREATE TABLE oauth_codes (
    code_hash bytea PRIMARY KEY,
    app_id uuid NOT NULL REFERENCES oauth_apps(id) ON DELETE CASCADE,
    principal_id uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
    redirect_uri text NOT NULL,
    scopes text[] NOT NULL,
    permissions text[] NOT NULL,
    nonce text NOT NULL DEFAULT '',
    code_challenge text NOT NULL DEFAULT '',
    auth_time timestamptz NOT NULL,
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    used_at timestamptz,
    token_id uuid REFERENCES oauth_tokens(id) ON DELETE SET NULL
);
CREATE INDEX oauth_codes_expires ON oauth_codes (expires_at);

ALTER TABLE credentials ADD COLUMN oauth_token_id uuid REFERENCES oauth_tokens(id) ON DELETE SET NULL;
CREATE INDEX credentials_oauth_token ON credentials (oauth_token_id) WHERE oauth_token_id IS NOT NULL;

-- Row-level security: an app's owners see and manage it; the rest goes
-- through the functions below.
ALTER TABLE oauth_apps ENABLE ROW LEVEL SECURITY;
CREATE POLICY oauth_apps_read ON oauth_apps FOR SELECT TO hagane_app USING (
  enterprise_id = hagane_current_enterprise() AND deleted_at IS NULL AND CASE
    WHEN org_id IS NULL THEN 'enterprise.oauthapps.read' = ANY (hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id))
    ELSE 'org.oauthapps.read' = ANY (hagane_principal_org_perms(hagane_current_principal(), org_id)) END);
CREATE POLICY oauth_apps_insert ON oauth_apps FOR INSERT TO hagane_app WITH CHECK (
  enterprise_id = hagane_current_enterprise() AND deleted_at IS NULL AND CASE
    WHEN org_id IS NULL THEN 'enterprise.oauthapps.write' = ANY (hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id))
    ELSE 'org.oauthapps.write' = ANY (hagane_principal_org_perms(hagane_current_principal(), org_id))
      AND org_id IN (SELECT o.id FROM orgs o WHERE o.enterprise_id = oauth_apps.enterprise_id AND o.deleted_at IS NULL) END);
CREATE POLICY oauth_apps_update ON oauth_apps FOR UPDATE TO hagane_app USING (
  enterprise_id = hagane_current_enterprise() AND deleted_at IS NULL AND CASE
    WHEN org_id IS NULL THEN 'enterprise.oauthapps.write' = ANY (hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id))
    ELSE 'org.oauthapps.write' = ANY (hagane_principal_org_perms(hagane_current_principal(), org_id)) END);
GRANT SELECT, INSERT ON oauth_apps TO hagane_app;
GRANT UPDATE (name, redirect_uris, trusted, secret_hash, secret_created_at, updated_at) ON oauth_apps TO hagane_app;

ALTER TABLE oauth_grants ENABLE ROW LEVEL SECURITY;
CREATE POLICY oauth_grants_own ON oauth_grants FOR SELECT TO hagane_app USING (principal_id = hagane_current_principal());
GRANT SELECT ON oauth_grants TO hagane_app;
ALTER TABLE oauth_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE oauth_tokens ENABLE ROW LEVEL SECURITY;
CREATE POLICY oauth_tokens_own ON oauth_tokens FOR SELECT TO hagane_app USING (principal_id = hagane_current_principal());
GRANT SELECT ON oauth_tokens TO hagane_app;
ALTER TABLE oauth_codes ENABLE ROW LEVEL SECURITY;

-- The signed-in person and their session, when the request is a user's
-- session and nobody else's (not an impersonation: that runs as the
-- person, but its credential is the admin's session).
CREATE FUNCTION hagane_oauth_session() RETURNS TABLE(principal_id uuid, session_id uuid, enterprise_id uuid, auth_time timestamptz)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
  SELECT p.id, c.id, p.enterprise_id, coalesce(c.authenticated_at, c.created_at)
  FROM principals p JOIN credentials c ON c.principal_id = p.id
  WHERE p.id = hagane_current_principal() AND p.kind = 'user' AND p.deleted_at IS NULL AND p.frozen_at IS NULL
    AND c.id = hagane_current_credential() AND c.kind = 'session' AND c.revoked_at IS NULL
$$;

-- An app as its client_id names it, for the authorization and token
-- endpoints; secret_ok says whether secret is its client secret.
CREATE FUNCTION hagane_oauth_client(cid uuid, secret bytea) RETURNS TABLE(id uuid, enterprise_id uuid, org_id uuid, owner_login text,
    name text, redirect_uris text[], confidential boolean, trusted boolean, secret_ok boolean)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
  SELECT a.id, a.enterprise_id, a.org_id, coalesce(o.login, e.slug), a.name, a.redirect_uris, a.confidential, a.trusted,
    a.secret_hash IS NOT NULL AND secret IS NOT NULL AND a.secret_hash = secret
  FROM oauth_apps a JOIN enterprises e ON e.id = a.enterprise_id LEFT JOIN orgs o ON o.id = a.org_id
  WHERE a.id = cid AND a.deleted_at IS NULL AND (a.org_id IS NULL OR (o.deleted_at IS NULL AND o.enterprise_id = a.enterprise_id))
$$;

-- The person's grant to app, if it covers scopes.
CREATE FUNCTION hagane_oauth_granted(app uuid, scopes_ text[]) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
  SELECT EXISTS (SELECT 1 FROM oauth_grants g WHERE g.app_id = app AND g.principal_id = hagane_current_principal()
    AND scopes_ <@ g.scopes)
$$;

-- Lets app sign the signed-in person in with scopes (and those granted
-- before). False unless the request is a person's own session in the
-- app's enterprise.
CREATE FUNCTION hagane_oauth_grant(app uuid, scopes_ text[], at timestamptz) RETURNS boolean
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
DECLARE
  me record;
BEGIN
  SELECT * INTO me FROM hagane_oauth_session();
  IF NOT FOUND OR NOT EXISTS (SELECT 1 FROM oauth_apps a WHERE a.id = app AND a.deleted_at IS NULL AND a.enterprise_id = me.enterprise_id) THEN
    RETURN false;
  END IF;
  INSERT INTO oauth_grants (app_id, principal_id, scopes, granted_at, updated_at)
  VALUES (app, me.principal_id, ARRAY(SELECT DISTINCT s FROM unnest(scopes_) s ORDER BY s), at, at)
  ON CONFLICT (app_id, principal_id) DO UPDATE SET updated_at = at,
    scopes = ARRAY(SELECT DISTINCT s FROM unnest(oauth_grants.scopes || EXCLUDED.scopes) s ORDER BY s);
  RETURN true;
END $$;

-- A code for the signed-in person, who has granted app at least scopes_.
CREATE FUNCTION hagane_oauth_code(code bytea, app uuid, redirect text, scopes_ text[], perms text[], nonce_ text, challenge text,
    at timestamptz, expires timestamptz) RETURNS boolean
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
DECLARE
  me record;
BEGIN
  SELECT * INTO me FROM hagane_oauth_session();
  IF NOT FOUND OR NOT EXISTS (SELECT 1 FROM oauth_grants g JOIN oauth_apps a ON a.id = g.app_id
                              WHERE g.app_id = app AND g.principal_id = me.principal_id AND scopes_ <@ g.scopes
                                AND a.deleted_at IS NULL AND redirect = ANY (a.redirect_uris)) THEN
    RETURN false;
  END IF;
  DELETE FROM oauth_codes WHERE expires_at < at - interval '1 day';
  INSERT INTO oauth_codes (code_hash, app_id, principal_id, redirect_uri, scopes, permissions, nonce, code_challenge,
    auth_time, created_at, expires_at)
  VALUES (code, app, me.principal_id, redirect, scopes_, perms, nonce_, challenge, me.auth_time, at, expires);
  RETURN true;
END $$;

-- A request waiting on the consent page, for this session.
CREATE FUNCTION hagane_oauth_request_start(app uuid, redirect text, scopes_ text[], perms text[], state_ text, nonce_ text,
    challenge text, at timestamptz, expires timestamptz) RETURNS uuid
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
DECLARE
  me record;
  rid uuid;
BEGIN
  SELECT * INTO me FROM hagane_oauth_session();
  IF NOT FOUND THEN
    RETURN NULL;
  END IF;
  DELETE FROM oauth_requests WHERE expires_at < at;
  INSERT INTO oauth_requests (app_id, principal_id, session_id, redirect_uri, scopes, permissions, state, nonce, code_challenge,
    created_at, expires_at)
  VALUES (app, me.principal_id, me.session_id, redirect, scopes_, perms, state_, nonce_, challenge, at, expires)
  RETURNING id INTO rid;
  RETURN rid;
END $$;

-- The request rid, if it is this session's and still waiting.
CREATE FUNCTION hagane_oauth_request(rid uuid, at timestamptz) RETURNS TABLE(id uuid, app_id uuid, name text, owner_kind text,
    owner_login text, redirect_uri text, scopes text[], permissions text[], state text, nonce text, code_challenge text,
    expires_at timestamptz)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
  SELECT r.id, r.app_id, a.name, CASE WHEN a.org_id IS NULL THEN 'enterprise' ELSE 'org' END, coalesce(o.login, e.slug),
    r.redirect_uri, r.scopes, r.permissions, r.state, r.nonce, r.code_challenge, r.expires_at
  FROM oauth_requests r JOIN oauth_apps a ON a.id = r.app_id AND a.deleted_at IS NULL
    JOIN enterprises e ON e.id = a.enterprise_id LEFT JOIN orgs o ON o.id = a.org_id
    JOIN hagane_oauth_session() me ON me.principal_id = r.principal_id AND me.session_id = r.session_id
  WHERE r.id = rid AND r.expires_at > at
$$;

-- Ends the request rid, if it is this session's.
CREATE FUNCTION hagane_oauth_request_end(rid uuid) RETURNS boolean
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
BEGIN
  DELETE FROM oauth_requests r USING hagane_oauth_session() me
  WHERE r.id = rid AND r.principal_id = me.principal_id AND r.session_id = me.session_id;
  RETURN FOUND;
END $$;

-- Revokes the token chain tid and its access tokens.
CREATE FUNCTION hagane_oauth_token_end(tid uuid, reason text, at timestamptz) RETURNS void
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
BEGIN
  UPDATE oauth_tokens SET revoked_at = at, revoke_reason = reason, refresh_hash = NULL, prev_refresh_hash = NULL
  WHERE id = tid AND revoked_at IS NULL;
  UPDATE credentials SET revoked_at = at WHERE oauth_token_id = tid AND revoked_at IS NULL;
END $$;

CREATE FUNCTION hagane_oauth_credential_revoked() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
BEGIN
  PERFORM hagane_oauth_token_end(NEW.oauth_token_id, 'credential', NEW.revoked_at);
  RETURN NULL;
END $$;

CREATE TRIGGER credentials_oauth_revoked AFTER UPDATE OF revoked_at ON credentials FOR EACH ROW
  WHEN (NEW.oauth_token_id IS NOT NULL AND OLD.revoked_at IS NULL AND NEW.revoked_at IS NOT NULL)
  EXECUTE FUNCTION hagane_oauth_credential_revoked();

-- What the ID token and userinfo say of p: its login and name, its
-- address from its identity provider, and its groups, Gitea's way: each
-- org it is in, and <org>:<team> for each of its teams.
CREATE FUNCTION hagane_oauth_claims(p uuid) RETURNS TABLE(login text, name text, email text, groups text[])
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
  SELECT pr.login, pr.display_name, coalesce(hagane_email_address(pr.id, NULL), ''),
    ARRAY(SELECT g FROM (
      SELECT o.login AS g FROM org_members m JOIN orgs o ON o.id = m.org_id AND o.deleted_at IS NULL
        AND o.enterprise_id = pr.enterprise_id WHERE m.principal_id = pr.id
      UNION
      SELECT o.login FROM team_membership x JOIN orgs o ON o.id = x.org_id AND o.deleted_at IS NULL
        AND o.enterprise_id = pr.enterprise_id WHERE x.principal_id = pr.id
      UNION
      SELECT o.login || ':' || t.slug FROM team_membership x JOIN teams t ON t.id = x.team_id AND t.deleted_at IS NULL
        JOIN orgs o ON o.id = t.org_id AND o.deleted_at IS NULL AND o.enterprise_id = pr.enterprise_id
      WHERE x.principal_id = pr.id) gs ORDER BY g)
  FROM principals pr WHERE pr.id = p AND pr.deleted_at IS NULL
$$;

-- Trades a code for a token chain and its first access token. problem:
-- '' (issued), invalid, expired, reused (the code was presented before:
-- what it issued is revoked).
CREATE FUNCTION hagane_oauth_exchange(code bytea, app uuid, redirect text, challenge text, access_hash bytea, rt_hash bytea,
    access_expires timestamptz, refresh_life interval, max_life interval, at timestamptz)
    RETURNS TABLE(problem text, token_id uuid, principal_id uuid, credential_id uuid, scopes text[], nonce text, auth_time timestamptz,
      login text, name text, email text, groups text[])
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
DECLARE
  c oauth_codes;
  a oauth_apps;
  tid uuid;
  cid uuid;
BEGIN
  SELECT * INTO c FROM oauth_codes x WHERE x.code_hash = code FOR UPDATE;
  IF NOT FOUND THEN
    RETURN QUERY SELECT 'invalid'::text, NULL::uuid, NULL::uuid, NULL::uuid, NULL::text[], ''::text, NULL::timestamptz, ''::text, ''::text, ''::text, NULL::text[];
    RETURN;
  END IF;
  IF c.used_at IS NOT NULL THEN
    IF c.token_id IS NOT NULL THEN
      PERFORM hagane_oauth_token_end(c.token_id, 'code_reused', at);
    END IF;
    RETURN QUERY SELECT 'reused'::text, c.token_id, c.principal_id, NULL::uuid, NULL::text[], ''::text, NULL::timestamptz, ''::text, ''::text, ''::text, NULL::text[];
    RETURN;
  END IF;
  -- Once, whatever comes of it.
  UPDATE oauth_codes x SET used_at = at WHERE x.code_hash = code;
  SELECT * INTO a FROM oauth_apps x WHERE x.id = c.app_id AND x.deleted_at IS NULL;
  IF c.expires_at <= at THEN
    RETURN QUERY SELECT 'expired'::text, NULL::uuid, NULL::uuid, NULL::uuid, NULL::text[], ''::text, NULL::timestamptz, ''::text, ''::text, ''::text, NULL::text[];
    RETURN;
  END IF;
  -- Its app, its address (still the app's), its PKCE challenge (and
  -- none given where none was asked: a verifier for no challenge is
  -- refused, so a code can't be downgraded), its person still able to act,
  -- and their grant still there.
  IF a.id IS NULL OR c.app_id <> app OR c.redirect_uri <> redirect OR NOT (redirect = ANY (a.redirect_uris))
     OR c.code_challenge <> challenge
     OR NOT EXISTS (SELECT 1 FROM principals p WHERE p.id = c.principal_id AND p.deleted_at IS NULL AND p.frozen_at IS NULL)
     OR NOT EXISTS (SELECT 1 FROM oauth_grants g WHERE g.app_id = c.app_id AND g.principal_id = c.principal_id AND c.scopes <@ g.scopes) THEN
    RETURN QUERY SELECT 'invalid'::text, NULL::uuid, NULL::uuid, NULL::uuid, NULL::text[], ''::text, NULL::timestamptz, ''::text, ''::text, ''::text, NULL::text[];
    RETURN;
  END IF;
  INSERT INTO oauth_tokens (app_id, principal_id, scopes, permissions, auth_time, refresh_hash, created_at, refreshed_at, refresh_expires_at)
  VALUES (c.app_id, c.principal_id, c.scopes, c.permissions, c.auth_time, rt_hash, at, at, at + least(refresh_life, max_life))
  RETURNING id INTO tid;
  INSERT INTO credentials (principal_id, kind, secret_hash, permissions, created_at, expires_at, name, created_by, oauth_token_id)
  VALUES (c.principal_id, 'token', access_hash, c.permissions, at, access_expires, left('oauth: ' || a.name, 200), c.principal_id, tid)
  RETURNING id INTO cid;
  UPDATE oauth_tokens t SET credential_id = cid WHERE t.id = tid;
  UPDATE oauth_codes x SET token_id = tid WHERE x.code_hash = code;
  RETURN QUERY SELECT ''::text, tid, c.principal_id, cid, c.scopes, c.nonce, c.auth_time, cl.login, cl.name, cl.email, cl.groups
  FROM hagane_oauth_claims(c.principal_id) cl;
END $$;

-- Trades app's refresh token for a new one and a new access token. A
-- refresh token presented again (the one before the current) revokes the
-- chain: someone else had a copy.
CREATE FUNCTION hagane_oauth_refresh(old_rt bytea, app uuid, access_hash bytea, rt_hash bytea, access_expires timestamptz,
    refresh_life interval, max_life interval, at timestamptz)
    RETURNS TABLE(problem text, token_id uuid, principal_id uuid, credential_id uuid, scopes text[], nonce text, auth_time timestamptz,
      login text, name text, email text, groups text[])
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
DECLARE
  t oauth_tokens;
  a oauth_apps;
  cid uuid;
BEGIN
  SELECT * INTO t FROM oauth_tokens x WHERE x.refresh_hash = old_rt AND x.revoked_at IS NULL FOR UPDATE;
  IF NOT FOUND THEN
    SELECT * INTO t FROM oauth_tokens x WHERE x.prev_refresh_hash = old_rt AND x.revoked_at IS NULL FOR UPDATE;
    IF FOUND AND t.app_id = app THEN
      PERFORM hagane_oauth_token_end(t.id, 'reused', at);
      RETURN QUERY SELECT 'reused'::text, t.id, t.principal_id, NULL::uuid, NULL::text[], ''::text, NULL::timestamptz, ''::text, ''::text, ''::text, NULL::text[];
      RETURN;
    END IF;
    RETURN QUERY SELECT 'invalid'::text, NULL::uuid, NULL::uuid, NULL::uuid, NULL::text[], ''::text, NULL::timestamptz, ''::text, ''::text, ''::text, NULL::text[];
    RETURN;
  END IF;
  SELECT * INTO a FROM oauth_apps x WHERE x.id = t.app_id AND x.deleted_at IS NULL;
  IF t.app_id <> app OR a.id IS NULL
     OR NOT EXISTS (SELECT 1 FROM principals p WHERE p.id = t.principal_id AND p.deleted_at IS NULL AND p.frozen_at IS NULL)
     OR NOT EXISTS (SELECT 1 FROM oauth_grants g WHERE g.app_id = t.app_id AND g.principal_id = t.principal_id AND t.scopes <@ g.scopes) THEN
    RETURN QUERY SELECT 'invalid'::text, NULL::uuid, NULL::uuid, NULL::uuid, NULL::text[], ''::text, NULL::timestamptz, ''::text, ''::text, ''::text, NULL::text[];
    RETURN;
  END IF;
  IF t.refresh_expires_at <= at THEN
    RETURN QUERY SELECT 'expired'::text, NULL::uuid, NULL::uuid, NULL::uuid, NULL::text[], ''::text, NULL::timestamptz, ''::text, ''::text, ''::text, NULL::text[];
    RETURN;
  END IF;
  IF EXISTS (SELECT 1 FROM credentials c WHERE c.id = t.credential_id AND c.frozen_at IS NOT NULL) THEN
    RETURN QUERY SELECT 'frozen'::text, NULL::uuid, NULL::uuid, NULL::uuid, NULL::text[], ''::text, NULL::timestamptz, ''::text, ''::text, ''::text, NULL::text[];
    RETURN;
  END IF;
  INSERT INTO credentials (principal_id, kind, secret_hash, permissions, created_at, expires_at, name, created_by, oauth_token_id)
  VALUES (t.principal_id, 'token', access_hash, t.permissions, at, access_expires, left('oauth: ' || a.name, 200), t.principal_id, t.id)
  RETURNING id INTO cid;
  -- Orgs' approvals of the token carry over to its next one; the one it
  -- replaces stops a minute from now, for requests in flight.
  UPDATE token_approvals SET credential_id = cid WHERE token_approvals.credential_id = t.credential_id;
  UPDATE credentials c SET expires_at = least(c.expires_at, at + interval '1 minute')
  WHERE c.id = t.credential_id AND c.revoked_at IS NULL;
  UPDATE oauth_tokens x SET prev_refresh_hash = t.refresh_hash, refresh_hash = rt_hash, refreshed_at = at, credential_id = cid,
    refresh_expires_at = least(at + refresh_life, t.created_at + max_life)
  WHERE x.id = t.id;
  RETURN QUERY SELECT ''::text, t.id, t.principal_id, cid, t.scopes, ''::text, t.auth_time, cl.login, cl.name, cl.email, cl.groups
  FROM hagane_oauth_claims(t.principal_id) cl;
END $$;

-- userinfo: the claims of the person the request's access token is for,
-- and what it was granted; nothing for any other credential.
CREATE FUNCTION hagane_oauth_userinfo() RETURNS TABLE(principal_id uuid, scopes text[], login text, name text, email text, groups text[])
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
  SELECT t.principal_id, t.scopes, cl.login, cl.name, cl.email, cl.groups
  FROM credentials c JOIN oauth_tokens t ON t.id = c.oauth_token_id AND t.revoked_at IS NULL AND t.principal_id = c.principal_id
    CROSS JOIN LATERAL hagane_oauth_claims(t.principal_id) cl
  WHERE c.id = hagane_current_credential() AND c.principal_id = hagane_current_principal() AND c.revoked_at IS NULL
$$;

-- The apps the caller let in, with their last use.
CREATE FUNCTION hagane_oauth_my_grants() RETURNS TABLE(client_id uuid, name text, owner_kind text, owner_login text, scopes text[],
    granted_at timestamptz, last_used_at timestamptz)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
  SELECT a.id, a.name, CASE WHEN a.org_id IS NULL THEN 'enterprise' ELSE 'org' END, coalesce(o.login, e.slug), g.scopes, g.granted_at,
    (SELECT max(c.last_used_at) FROM oauth_tokens t JOIN credentials c ON c.oauth_token_id = t.id
     WHERE t.app_id = g.app_id AND t.principal_id = g.principal_id)
  FROM oauth_grants g JOIN oauth_apps a ON a.id = g.app_id AND a.deleted_at IS NULL
    JOIN enterprises e ON e.id = a.enterprise_id LEFT JOIN orgs o ON o.id = a.org_id
  WHERE g.principal_id = hagane_current_principal()
  ORDER BY g.granted_at DESC, a.id
$$;

-- Revokes the caller's grant to app and every token it holds of theirs.
CREATE FUNCTION hagane_oauth_revoke_grant(app uuid, at timestamptz) RETURNS boolean
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
DECLARE
  t uuid;
BEGIN
  DELETE FROM oauth_grants g WHERE g.app_id = app AND g.principal_id = hagane_current_principal();
  IF NOT FOUND THEN
    RETURN false;
  END IF;
  FOR t IN SELECT x.id FROM oauth_tokens x WHERE x.app_id = app AND x.principal_id = hagane_current_principal() AND x.revoked_at IS NULL LOOP
    PERFORM hagane_oauth_token_end(t, 'person', at);
  END LOOP;
  DELETE FROM oauth_codes c WHERE c.app_id = app AND c.principal_id = hagane_current_principal();
  RETURN true;
END $$;

-- Deletes app, as one who may write it: everyone's grants and tokens go.
CREATE FUNCTION hagane_oauth_app_delete(app uuid, at timestamptz) RETURNS boolean
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
DECLARE
  a oauth_apps;
  t uuid;
  may boolean;
BEGIN
  SELECT * INTO a FROM oauth_apps x WHERE x.id = app AND x.deleted_at IS NULL AND x.enterprise_id = hagane_current_enterprise() FOR UPDATE;
  IF NOT FOUND THEN
    RETURN false;
  END IF;
  -- (Not in the IF: PL/pgSQL would take the CASE's THEN for the IF's.)
  may := CASE
    WHEN a.org_id IS NULL THEN 'enterprise.oauthapps.write' = ANY (hagane_principal_enterprise_perms(hagane_current_principal(), a.enterprise_id))
    ELSE 'org.oauthapps.write' = ANY (hagane_principal_org_perms(hagane_current_principal(), a.org_id)) END;
  IF NOT coalesce(may, false) THEN
    RETURN false;
  END IF;
  FOR t IN SELECT x.id FROM oauth_tokens x WHERE x.app_id = app AND x.revoked_at IS NULL LOOP
    PERFORM hagane_oauth_token_end(t, 'app', at);
  END LOOP;
  DELETE FROM oauth_grants WHERE app_id = app;
  DELETE FROM oauth_codes WHERE app_id = app;
  DELETE FROM oauth_requests WHERE app_id = app;
  UPDATE oauth_apps SET deleted_at = at, secret_hash = NULL, secret_created_at = NULL, trusted = false WHERE id = app;
  RETURN true;
END $$;

-- Codes sent to an address the app no longer lists stop working
-- (hagane_oauth_exchange checks), and so do waiting requests for one.
CREATE FUNCTION hagane_oauth_app_changed() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    AS $$
BEGIN
  DELETE FROM oauth_requests r WHERE r.app_id = NEW.id AND NOT (r.redirect_uri = ANY (NEW.redirect_uris));
  DELETE FROM oauth_codes c WHERE c.app_id = NEW.id AND c.used_at IS NULL AND NOT (c.redirect_uri = ANY (NEW.redirect_uris));
  RETURN NULL;
END $$;

CREATE TRIGGER oauth_apps_changed AFTER UPDATE OF redirect_uris ON oauth_apps FOR EACH ROW
  EXECUTE FUNCTION hagane_oauth_app_changed();

REVOKE ALL ON FUNCTION hagane_oauth_session() FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_oauth_client(uuid, bytea) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_oauth_granted(uuid, text[]) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_oauth_grant(uuid, text[], timestamptz) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_oauth_code(bytea, uuid, text, text[], text[], text, text, timestamptz, timestamptz) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_oauth_request_start(uuid, text, text[], text[], text, text, text, timestamptz, timestamptz) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_oauth_request(uuid, timestamptz) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_oauth_request_end(uuid) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_oauth_token_end(uuid, text, timestamptz) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_oauth_credential_revoked() FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_oauth_claims(uuid) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_oauth_exchange(bytea, uuid, text, text, bytea, bytea, timestamptz, interval, interval, timestamptz) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_oauth_refresh(bytea, uuid, bytea, bytea, timestamptz, interval, interval, timestamptz) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_oauth_userinfo() FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_oauth_my_grants() FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_oauth_revoke_grant(uuid, timestamptz) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_oauth_app_delete(uuid, timestamptz) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_oauth_app_changed() FROM PUBLIC;
-- hagane_oauth_session, _token_end, _claims and the triggers' are for
-- these functions only.
GRANT EXECUTE ON FUNCTION hagane_oauth_client(uuid, bytea) TO hagane_app;
GRANT EXECUTE ON FUNCTION hagane_oauth_granted(uuid, text[]) TO hagane_app;
GRANT EXECUTE ON FUNCTION hagane_oauth_grant(uuid, text[], timestamptz) TO hagane_app;
GRANT EXECUTE ON FUNCTION hagane_oauth_code(bytea, uuid, text, text[], text[], text, text, timestamptz, timestamptz) TO hagane_app;
GRANT EXECUTE ON FUNCTION hagane_oauth_request_start(uuid, text, text[], text[], text, text, text, timestamptz, timestamptz) TO hagane_app;
GRANT EXECUTE ON FUNCTION hagane_oauth_request(uuid, timestamptz) TO hagane_app;
GRANT EXECUTE ON FUNCTION hagane_oauth_request_end(uuid) TO hagane_app;
GRANT EXECUTE ON FUNCTION hagane_oauth_exchange(bytea, uuid, text, text, bytea, bytea, timestamptz, interval, interval, timestamptz) TO hagane_app;
GRANT EXECUTE ON FUNCTION hagane_oauth_refresh(bytea, uuid, bytea, bytea, timestamptz, interval, interval, timestamptz) TO hagane_app;
GRANT EXECUTE ON FUNCTION hagane_oauth_userinfo() TO hagane_app;
GRANT EXECUTE ON FUNCTION hagane_oauth_my_grants() TO hagane_app;
GRANT EXECUTE ON FUNCTION hagane_oauth_revoke_grant(uuid, timestamptz) TO hagane_app;
GRANT EXECUTE ON FUNCTION hagane_oauth_app_delete(uuid, timestamptz) TO hagane_app;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TRIGGER IF EXISTS credentials_oauth_revoked ON credentials;
ALTER TABLE credentials DROP COLUMN IF EXISTS oauth_token_id;
DROP TABLE IF EXISTS oauth_codes, oauth_tokens, oauth_requests, oauth_grants, oauth_apps;
DROP FUNCTION IF EXISTS hagane_oauth_session(), hagane_oauth_client(uuid, bytea), hagane_oauth_granted(uuid, text[]),
  hagane_oauth_grant(uuid, text[], timestamptz), hagane_oauth_code(bytea, uuid, text, text[], text[], text, text, timestamptz, timestamptz),
  hagane_oauth_request_start(uuid, text, text[], text[], text, text, text, timestamptz, timestamptz), hagane_oauth_request(uuid, timestamptz),
  hagane_oauth_request_end(uuid), hagane_oauth_token_end(uuid, text, timestamptz), hagane_oauth_credential_revoked(),
  hagane_oauth_claims(uuid), hagane_oauth_exchange(bytea, uuid, text, text, bytea, bytea, timestamptz, interval, interval, timestamptz),
  hagane_oauth_refresh(bytea, uuid, bytea, bytea, timestamptz, interval, interval, timestamptz), hagane_oauth_userinfo(),
  hagane_oauth_my_grants(), hagane_oauth_revoke_grant(uuid, timestamptz), hagane_oauth_app_delete(uuid, timestamptz),
  hagane_oauth_app_changed();
-- +goose StatementEnd
