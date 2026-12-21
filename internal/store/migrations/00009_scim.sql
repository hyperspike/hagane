-- +goose Up
-- SCIM 2.0 provisioning (RFC 7643, 7644). An identity provider pushes its
-- users and groups to Hagane with a bearer token of its own (scim_tokens).
--
-- A SCIM user is a principal plus its scim_users row. It signs in through
-- external_identities, whose subject is the user's externalId (or its
-- userName when the IdP sends none): that must be what the IdP's ID tokens
-- carry in identity_providers.subject_claim. A user already linked to the
-- subject (one who signed in before SCIM, or one SCIM deleted) is adopted.
--
-- Deactivating (active false, or a DELETE) soft-deletes the principal and
-- its agents and revokes every credential they hold, in the same
-- transaction: sign-in, tokens, sessions and gitdb's AuthzProvider all stop
-- at once. Reactivating brings the principal back, not its credentials.
--
-- SCIM groups are the enterprise's IdP groups (idp_groups); teams and org
-- memberships will link to them.
--
-- The server reaches these tables only through the SECURITY DEFINER
-- functions below, each scoped to one provider, as sign-in does.

ALTER TABLE identity_providers ADD COLUMN subject_claim text NOT NULL DEFAULT 'sub';

CREATE TABLE scim_tokens (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  provider_id uuid NOT NULL REFERENCES identity_providers,
  secret_hash bytea NOT NULL UNIQUE,
  created_at  timestamptz NOT NULL,
  -- Set when a newer token replaces this one, which then works a day more.
  expires_at  timestamptz
);

CREATE TABLE scim_users (
  principal_id uuid PRIMARY KEY REFERENCES principals,
  provider_id  uuid NOT NULL REFERENCES identity_providers,
  user_name    text NOT NULL,
  external_id  text,
  name         jsonb NOT NULL DEFAULT '{}',
  emails       jsonb NOT NULL DEFAULT '[]',
  version      bigint NOT NULL DEFAULT 1,
  created_at   timestamptz NOT NULL,
  updated_at   timestamptz NOT NULL
);
CREATE UNIQUE INDEX scim_users_user_name ON scim_users (provider_id, lower(user_name));
CREATE UNIQUE INDEX scim_users_external_id ON scim_users (provider_id, external_id);

CREATE TABLE idp_groups (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  provider_id   uuid NOT NULL REFERENCES identity_providers,
  display_name  text NOT NULL,
  external_id   text,
  version       bigint NOT NULL DEFAULT 1,
  created_at    timestamptz NOT NULL,
  updated_at    timestamptz NOT NULL,
  deleted_at    timestamptz
);
CREATE UNIQUE INDEX idp_groups_name ON idp_groups (provider_id, lower(display_name)) WHERE deleted_at IS NULL;

CREATE TABLE idp_group_members (
  group_id     uuid NOT NULL REFERENCES idp_groups,
  principal_id uuid NOT NULL REFERENCES principals,
  PRIMARY KEY (group_id, principal_id)
);
CREATE INDEX idp_group_members_principal ON idp_group_members (principal_id);

ALTER TABLE scim_tokens ENABLE ROW LEVEL SECURITY;
ALTER TABLE scim_users ENABLE ROW LEVEL SECURITY;
ALTER TABLE idp_groups ENABLE ROW LEVEL SECURITY;
ALTER TABLE idp_group_members ENABLE ROW LEVEL SECURITY;

-- Sign-in needs the subject claim.
DROP FUNCTION hagane_identity_provider(text);
CREATE FUNCTION hagane_identity_provider(provider_slug text)
RETURNS TABLE (id uuid, enterprise_id uuid, issuer text, client_id text, client_secret text, scopes text[],
               subject_claim text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT id, enterprise_id, issuer, client_id, client_secret, scopes, subject_claim
  FROM identity_providers WHERE slug = provider_slug AND disabled_at IS NULL
$$;

-- The provider a SCIM token is for.
CREATE FUNCTION hagane_scim_authenticate(secret bytea, at timestamptz)
RETURNS TABLE (provider_id uuid, enterprise_id uuid, slug text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT ip.id, ip.enterprise_id, ip.slug
  FROM scim_tokens t JOIN identity_providers ip ON ip.id = t.provider_id AND ip.disabled_at IS NULL
  WHERE t.secret_hash = secret AND (t.expires_at IS NULL OR t.expires_at > at)
$$;

-- An audit record by the provider.
-- +goose StatementBegin
CREATE FUNCTION hagane_scim_audit(provider uuid, ev text, res text, detail jsonb, at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ip identity_providers;
BEGIN
  SELECT * INTO STRICT ip FROM identity_providers WHERE id = provider;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
  VALUES (ip.enterprise_id, at, ev, ev, ip.slug, 'idp', res, coalesce(detail, '{}'));
END $$;
-- +goose StatementEnd

-- Turns a principal on or off: '' when it already was, else 'deactivated'
-- or 'reactivated'. Off takes its agents and every credential with it, and
-- forgets its gitdb link so the next sync makes it again.
-- +goose StatementBegin
CREATE FUNCTION hagane_scim_set_active(p uuid, on_ boolean, at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF on_ THEN
    UPDATE principals SET deleted_at = NULL WHERE id = p AND deleted_at IS NOT NULL;
    IF FOUND THEN RETURN 'reactivated'; END IF;
    RETURN '';
  END IF;
  UPDATE principals SET deleted_at = at, gitdb_issuer = NULL WHERE id = p AND deleted_at IS NULL;
  IF NOT FOUND THEN RETURN ''; END IF;
  UPDATE principals SET deleted_at = at WHERE on_behalf_of = p AND deleted_at IS NULL;
  UPDATE credentials SET revoked_at = at
  WHERE revoked_at IS NULL AND principal_id IN (SELECT id FROM principals WHERE id = p OR on_behalf_of = p);
  RETURN 'deactivated';
END $$;
-- +goose StatementEnd

-- ---- Users ----

-- The provider's users, by one attribute (attr '' for all): id, username
-- (case-insensitive) or externalid. gitdb_id and gitdb_issuer are for the
-- server's gitdb provisioning, not the resource.
CREATE FUNCTION hagane_scim_users(provider uuid, attr text, val text, off int, lim int)
RETURNS TABLE (id uuid, user_name text, external_id text, display_name text, name jsonb, emails jsonb,
               active boolean, login text, version bigint, created_at timestamptz, updated_at timestamptz,
               gitdb_id bigint, gitdb_issuer text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT u.principal_id, u.user_name, coalesce(u.external_id, ''), p.display_name, u.name, u.emails,
         p.deleted_at IS NULL, p.login, u.version, u.created_at, u.updated_at,
         coalesce(p.gitdb_id, 0), coalesce(p.gitdb_issuer, '')
  FROM scim_users u JOIN principals p ON p.id = u.principal_id
  WHERE u.provider_id = provider AND CASE attr
    WHEN '' THEN true
    WHEN 'id' THEN u.principal_id::text = val
    WHEN 'username' THEN lower(u.user_name) = lower(val)
    WHEN 'externalid' THEN u.external_id = val
    ELSE false END
  ORDER BY u.created_at, u.principal_id
  OFFSET off LIMIT lim
$$;

CREATE FUNCTION hagane_scim_users_count(provider uuid, attr text, val text) RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT count(*) FROM scim_users u
  WHERE u.provider_id = provider AND CASE attr
    WHEN '' THEN true
    WHEN 'id' THEN u.principal_id::text = val
    WHEN 'username' THEN lower(u.user_name) = lower(val)
    WHEN 'externalid' THEN u.external_id = val
    ELSE false END
$$;

-- Creates a user, or adopts the principal already linked to its subject.
-- outcome: created, adopted, exists (the provider has a user with this
-- userName or externalId, or the subject is someone else's), taken_login,
-- invalid_login.
-- +goose StatementBegin
CREATE FUNCTION hagane_scim_create_user(provider uuid, p_login text, p_user_name text, p_external_id text,
  p_display_name text, p_name jsonb, p_emails jsonb, p_active boolean, at timestamptz,
  OUT outcome text, OUT principal_id uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ip identity_providers;
  ext text := nullif(p_external_id, '');
  subj text := coalesce(nullif(p_external_id, ''), p_user_name);
  v_id uuid;
  v_kind text;
  change text;
BEGIN
  SELECT * INTO STRICT ip FROM identity_providers WHERE id = provider;
  IF EXISTS (SELECT 1 FROM scim_users u WHERE u.provider_id = provider
             AND (lower(u.user_name) = lower(p_user_name) OR u.external_id = ext)) THEN
    outcome := 'exists';
    RETURN;
  END IF;
  SELECT x.principal_id, pr.kind INTO v_id, v_kind
  FROM external_identities x JOIN principals pr ON pr.id = x.principal_id
  WHERE x.provider_id = provider AND x.subject = subj;
  IF FOUND THEN
    IF v_kind <> 'user' OR EXISTS (SELECT 1 FROM scim_users u WHERE u.principal_id = v_id) THEN
      outcome := 'exists';
      RETURN;
    END IF;
    UPDATE principals SET display_name = coalesce(p_display_name, '') WHERE id = v_id;
    outcome := 'adopted';
  ELSE
    BEGIN
      INSERT INTO principals (id, enterprise_id, login, kind, display_name)
      VALUES (gen_random_uuid(), ip.enterprise_id, p_login, 'user', coalesce(p_display_name, ''))
      RETURNING id INTO v_id;
    EXCEPTION
      WHEN unique_violation THEN
        outcome := 'taken_login';
        RETURN;
      WHEN check_violation THEN
        outcome := 'invalid_login';
        RETURN;
    END;
    -- A principal has one subject per provider.
    INSERT INTO external_identities (provider_id, subject, principal_id) VALUES (provider, subj, v_id);
    outcome := 'created';
  END IF;
  INSERT INTO scim_users (principal_id, provider_id, user_name, external_id, name, emails, created_at, updated_at)
  VALUES (v_id, provider, p_user_name, ext, coalesce(p_name, '{}'), coalesce(p_emails, '[]'), at, at);
  change := hagane_scim_set_active(v_id, p_active, at);
  PERFORM hagane_scim_audit(provider, 'scim.user.created', 'principal:' || v_id,
    jsonb_build_object('outcome', outcome, 'user_name', p_user_name, 'external_id', ext, 'active', p_active), at);
  principal_id := v_id;
END $$;
-- +goose StatementEnd

-- Replaces a user's attributes (PUT, and PATCH once the server has applied
-- its operations). p_version 0 is any version. outcome: updated,
-- not_found, stale, exists. change: '', deactivated or reactivated.
-- +goose StatementBegin
CREATE FUNCTION hagane_scim_replace_user(provider uuid, p uuid, p_version bigint, p_user_name text,
  p_external_id text, p_display_name text, p_name jsonb, p_emails jsonb, p_active boolean, at timestamptz,
  OUT outcome text, OUT change text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  u scim_users;
  ext text := nullif(p_external_id, '');
BEGIN
  change := '';
  SELECT * INTO u FROM scim_users WHERE principal_id = p AND provider_id = provider FOR UPDATE;
  IF NOT FOUND THEN
    outcome := 'not_found';
    RETURN;
  END IF;
  IF p_version <> 0 AND p_version <> u.version THEN
    outcome := 'stale';
    RETURN;
  END IF;
  IF EXISTS (SELECT 1 FROM scim_users o WHERE o.provider_id = provider AND o.principal_id <> p
             AND (lower(o.user_name) = lower(p_user_name) OR o.external_id = ext))
     OR EXISTS (SELECT 1 FROM external_identities x WHERE x.provider_id = provider AND x.principal_id <> p
                AND x.subject = coalesce(ext, p_user_name)) THEN
    outcome := 'exists';
    RETURN;
  END IF;
  UPDATE scim_users SET user_name = p_user_name, external_id = ext, name = coalesce(p_name, '{}'),
    emails = coalesce(p_emails, '[]'), version = version + 1, updated_at = at
  WHERE principal_id = p;
  UPDATE principals SET display_name = coalesce(p_display_name, '') WHERE id = p;
  UPDATE external_identities SET subject = coalesce(ext, p_user_name) WHERE provider_id = provider AND principal_id = p;
  change := hagane_scim_set_active(p, p_active, at);
  PERFORM hagane_scim_audit(provider, 'scim.user.updated', 'principal:' || p,
    jsonb_build_object('user_name', p_user_name, 'external_id', ext, 'active', p_active, 'change', change), at);
  outcome := 'updated';
END $$;
-- +goose StatementEnd

-- Deletes a user: deactivated, out of the provider's groups and no longer a
-- SCIM resource. Its sign-in link stays, so the provider creating it again
-- adopts the same account. False when the provider has no such user.
-- +goose StatementBegin
CREATE FUNCTION hagane_scim_delete_user(provider uuid, p uuid, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  change text;
BEGIN
  DELETE FROM scim_users WHERE principal_id = p AND provider_id = provider;
  IF NOT FOUND THEN RETURN false; END IF;
  change := hagane_scim_set_active(p, false, at);
  DELETE FROM idp_group_members m USING idp_groups g
  WHERE m.group_id = g.id AND g.provider_id = provider AND m.principal_id = p;
  PERFORM hagane_scim_audit(provider, 'scim.user.deleted', 'principal:' || p, jsonb_build_object('change', change), at);
  RETURN true;
END $$;
-- +goose StatementEnd

-- Records the gitdb user the server made for a live SCIM user (gid 0
-- keeps the id) and the issuer it linked it under ('' keeps it).
CREATE FUNCTION hagane_scim_set_gitdb(provider uuid, p uuid, gid bigint, issuer text) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE principals SET gitdb_id = coalesce(gitdb_id, nullif(gid, 0)),
    gitdb_issuer = coalesce(nullif(issuer, ''), gitdb_issuer)
  WHERE id = p AND deleted_at IS NULL
    AND EXISTS (SELECT 1 FROM scim_users u WHERE u.principal_id = p AND u.provider_id = provider)
$$;

-- ---- Groups ----

-- The provider's live groups, by one attribute (attr '' for all): id,
-- displayname (case-insensitive) or externalid. members is
-- [{"value": id, "display": login}], and [] when with_members is false.
CREATE FUNCTION hagane_scim_groups(provider uuid, attr text, val text, with_members boolean, off int, lim int)
RETURNS TABLE (id uuid, display_name text, external_id text, members jsonb, version bigint,
               created_at timestamptz, updated_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT g.id, g.display_name, coalesce(g.external_id, ''),
         CASE WHEN with_members THEN coalesce((
           SELECT jsonb_agg(jsonb_build_object('value', p.id, 'display', p.login) ORDER BY p.login)
           FROM idp_group_members m JOIN principals p ON p.id = m.principal_id WHERE m.group_id = g.id), '[]')
         ELSE '[]' END,
         g.version, g.created_at, g.updated_at
  FROM idp_groups g
  WHERE g.provider_id = provider AND g.deleted_at IS NULL AND CASE attr
    WHEN '' THEN true
    WHEN 'id' THEN g.id::text = val
    WHEN 'displayname' THEN lower(g.display_name) = lower(val)
    WHEN 'externalid' THEN g.external_id = val
    ELSE false END
  ORDER BY g.created_at, g.id
  OFFSET off LIMIT lim
$$;

CREATE FUNCTION hagane_scim_groups_count(provider uuid, attr text, val text) RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT count(*) FROM idp_groups g
  WHERE g.provider_id = provider AND g.deleted_at IS NULL AND CASE attr
    WHEN '' THEN true
    WHEN 'id' THEN g.id::text = val
    WHEN 'displayname' THEN lower(g.display_name) = lower(val)
    WHEN 'externalid' THEN g.external_id = val
    ELSE false END
$$;

-- Creates a group. outcome: created, exists (the name is taken),
-- bad_member (a member isn't one of the provider's users).
-- +goose StatementBegin
CREATE FUNCTION hagane_scim_create_group(provider uuid, p_display_name text, p_external_id text,
  p_members uuid[], at timestamptz, OUT outcome text, OUT group_id uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ip identity_providers;
BEGIN
  SELECT * INTO STRICT ip FROM identity_providers WHERE id = provider;
  IF EXISTS (SELECT 1 FROM unnest(p_members) AS m(id)
             WHERE NOT EXISTS (SELECT 1 FROM scim_users u WHERE u.principal_id = m.id AND u.provider_id = provider)) THEN
    outcome := 'bad_member';
    RETURN;
  END IF;
  BEGIN
    INSERT INTO idp_groups (enterprise_id, provider_id, display_name, external_id, created_at, updated_at)
    VALUES (ip.enterprise_id, provider, p_display_name, nullif(p_external_id, ''), at, at)
    RETURNING id INTO group_id;
  EXCEPTION WHEN unique_violation THEN
    outcome := 'exists';
    RETURN;
  END;
  INSERT INTO idp_group_members (group_id, principal_id) SELECT DISTINCT group_id, m FROM unnest(p_members) AS m;
  PERFORM hagane_scim_audit(provider, 'scim.group.created', 'idp_group:' || group_id,
    jsonb_build_object('display_name', p_display_name, 'members', cardinality(p_members)), at);
  outcome := 'created';
END $$;
-- +goose StatementEnd

-- Changes a group: the name and externalId (NULL keeps them), then its
-- members: replaced by set_to when set_members, then add and remove
-- applied. outcome: updated, not_found, stale, exists, bad_member.
-- +goose StatementBegin
CREATE FUNCTION hagane_scim_update_group(provider uuid, g uuid, p_version bigint, p_display_name text,
  p_external_id text, set_members boolean, set_to uuid[], add_ uuid[], remove_ uuid[], at timestamptz,
  OUT outcome text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  cur idp_groups;
BEGIN
  SELECT * INTO cur FROM idp_groups WHERE id = g AND provider_id = provider AND deleted_at IS NULL FOR UPDATE;
  IF NOT FOUND THEN
    outcome := 'not_found';
    RETURN;
  END IF;
  IF p_version <> 0 AND p_version <> cur.version THEN
    outcome := 'stale';
    RETURN;
  END IF;
  IF EXISTS (SELECT 1 FROM unnest(coalesce(set_to, '{}') || add_) AS m(id)
             WHERE NOT EXISTS (SELECT 1 FROM scim_users u WHERE u.principal_id = m.id AND u.provider_id = provider)) THEN
    outcome := 'bad_member';
    RETURN;
  END IF;
  BEGIN
    UPDATE idp_groups SET display_name = coalesce(p_display_name, display_name),
      external_id = CASE WHEN p_external_id IS NULL THEN external_id ELSE nullif(p_external_id, '') END,
      version = version + 1, updated_at = at
    WHERE id = g;
  EXCEPTION WHEN unique_violation THEN
    outcome := 'exists';
    RETURN;
  END;
  IF set_members THEN
    DELETE FROM idp_group_members WHERE group_id = g AND NOT principal_id = ANY(coalesce(set_to, '{}'));
    INSERT INTO idp_group_members (group_id, principal_id)
    SELECT DISTINCT g, m FROM unnest(set_to) AS m ON CONFLICT DO NOTHING;
  END IF;
  INSERT INTO idp_group_members (group_id, principal_id)
  SELECT DISTINCT g, m FROM unnest(add_) AS m ON CONFLICT DO NOTHING;
  DELETE FROM idp_group_members WHERE group_id = g AND principal_id = ANY(remove_);
  PERFORM hagane_scim_audit(provider, 'scim.group.updated', 'idp_group:' || g,
    jsonb_build_object('display_name', coalesce(p_display_name, cur.display_name), 'set_members', set_members,
      'added', cardinality(add_), 'removed', cardinality(remove_)), at);
  outcome := 'updated';
END $$;
-- +goose StatementEnd

-- Soft-deletes a group. False when the provider has no such live group.
-- +goose StatementBegin
CREATE FUNCTION hagane_scim_delete_group(provider uuid, g uuid, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  UPDATE idp_groups SET deleted_at = at WHERE id = g AND provider_id = provider AND deleted_at IS NULL;
  IF NOT FOUND THEN RETURN false; END IF;
  PERFORM hagane_scim_audit(provider, 'scim.group.deleted', 'idp_group:' || g, '{}', at);
  RETURN true;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_identity_provider(text), hagane_scim_authenticate(bytea, timestamptz),
  hagane_scim_audit(uuid, text, text, jsonb, timestamptz), hagane_scim_set_active(uuid, boolean, timestamptz),
  hagane_scim_users(uuid, text, text, int, int), hagane_scim_users_count(uuid, text, text),
  hagane_scim_create_user(uuid, text, text, text, text, jsonb, jsonb, boolean, timestamptz),
  hagane_scim_replace_user(uuid, uuid, bigint, text, text, text, jsonb, jsonb, boolean, timestamptz),
  hagane_scim_delete_user(uuid, uuid, timestamptz), hagane_scim_set_gitdb(uuid, uuid, bigint, text),
  hagane_scim_groups(uuid, text, text, boolean, int, int), hagane_scim_groups_count(uuid, text, text),
  hagane_scim_create_group(uuid, text, text, uuid[], timestamptz),
  hagane_scim_update_group(uuid, uuid, bigint, text, text, boolean, uuid[], uuid[], uuid[], timestamptz),
  hagane_scim_delete_group(uuid, uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_identity_provider(text), hagane_scim_authenticate(bytea, timestamptz),
  hagane_scim_users(uuid, text, text, int, int), hagane_scim_users_count(uuid, text, text),
  hagane_scim_create_user(uuid, text, text, text, text, jsonb, jsonb, boolean, timestamptz),
  hagane_scim_replace_user(uuid, uuid, bigint, text, text, text, jsonb, jsonb, boolean, timestamptz),
  hagane_scim_delete_user(uuid, uuid, timestamptz), hagane_scim_set_gitdb(uuid, uuid, bigint, text),
  hagane_scim_groups(uuid, text, text, boolean, int, int), hagane_scim_groups_count(uuid, text, text),
  hagane_scim_create_group(uuid, text, text, uuid[], timestamptz),
  hagane_scim_update_group(uuid, uuid, bigint, text, text, boolean, uuid[], uuid[], uuid[], timestamptz),
  hagane_scim_delete_group(uuid, uuid, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_scim_delete_group(uuid, uuid, timestamptz);
DROP FUNCTION hagane_scim_update_group(uuid, uuid, bigint, text, text, boolean, uuid[], uuid[], uuid[], timestamptz);
DROP FUNCTION hagane_scim_create_group(uuid, text, text, uuid[], timestamptz);
DROP FUNCTION hagane_scim_groups_count(uuid, text, text);
DROP FUNCTION hagane_scim_groups(uuid, text, text, boolean, int, int);
DROP FUNCTION hagane_scim_set_gitdb(uuid, uuid, bigint, text);
DROP FUNCTION hagane_scim_delete_user(uuid, uuid, timestamptz);
DROP FUNCTION hagane_scim_replace_user(uuid, uuid, bigint, text, text, text, jsonb, jsonb, boolean, timestamptz);
DROP FUNCTION hagane_scim_create_user(uuid, text, text, text, text, jsonb, jsonb, boolean, timestamptz);
DROP FUNCTION hagane_scim_users_count(uuid, text, text);
DROP FUNCTION hagane_scim_users(uuid, text, text, int, int);
DROP FUNCTION hagane_scim_set_active(uuid, boolean, timestamptz);
DROP FUNCTION hagane_scim_audit(uuid, text, text, jsonb, timestamptz);
DROP FUNCTION hagane_scim_authenticate(bytea, timestamptz);
DROP FUNCTION hagane_identity_provider(text);
CREATE FUNCTION hagane_identity_provider(provider_slug text)
RETURNS TABLE (id uuid, enterprise_id uuid, issuer text, client_id text, client_secret text, scopes text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT id, enterprise_id, issuer, client_id, client_secret, scopes
  FROM identity_providers WHERE slug = provider_slug AND disabled_at IS NULL
$$;
REVOKE ALL ON FUNCTION hagane_identity_provider(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_identity_provider(text) TO hagane_app;
DROP TABLE idp_group_members;
DROP TABLE idp_groups;
DROP TABLE scim_users;
DROP TABLE scim_tokens;
ALTER TABLE identity_providers DROP COLUMN subject_claim;
