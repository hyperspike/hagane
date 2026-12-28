-- +goose Up
-- Step-up at the IdP (docs/design/step-up-ssf-dbsc.md §1).
--
-- A session keeps when its IdP last authenticated the person
-- (authenticated_at: auth_time or AuthnInstant at sign-in, and each
-- step-up's); before this, its created_at stands in. step_up_after marks
-- a session, or a person, as needing a sign-in after that time before
-- any write: a rule's step_up response, or a shared signal. A person's
-- stepped_up_at is their last step-up in any session, which clears the
-- mark for their tokens.
ALTER TABLE credentials ADD COLUMN authenticated_at timestamptz, ADD COLUMN step_up_after timestamptz;
ALTER TABLE principals ADD COLUMN step_up_after timestamptz, ADD COLUMN stepped_up_at timestamptz;
-- A sign-in begun to step a session up, rather than to make one.
ALTER TABLE login_states ADD COLUMN step_up_credential uuid REFERENCES credentials ON DELETE CASCADE;
-- How recent a sign-in a risky operation (x-step-up) needs, in seconds.
ALTER TABLE enterprises ADD COLUMN step_up_max_age integer NOT NULL DEFAULT 900
  CHECK (step_up_max_age BETWEEN 60 AND 86400);

-- Answers depend on the max age now: a change drops them all.
CREATE TRIGGER enterprises_step_up_auth AFTER UPDATE OF step_up_max_age ON enterprises
  FOR EACH STATEMENT EXECUTE FUNCTION hagane_auth_changed('*');

-- 00190's, with what step-up reads: when the session last signed in at
-- its IdP, whether it (or its person, or an agent's person) is marked,
-- its provider's slug and the enterprise's max age.
DROP FUNCTION hagane_authenticate(bytea, timestamptz);
-- +goose StatementBegin
CREATE FUNCTION hagane_authenticate(secret bytea, at timestamptz)
RETURNS TABLE (credential_id uuid, credential_kind text, permissions text[], repo_ids uuid[],
               principal_id uuid, login text, kind text, enterprise_id uuid,
               on_behalf_of uuid, on_behalf_login text, last_used_at timestamptz, gitdb_user text,
               frozen text, frozen_reason text, valid_until timestamptz,
               authenticated_at timestamptz, step_up_pending boolean, provider_slug text, step_up_max_age integer)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.id, c.kind, c.permissions, c.repo_ids, p.id, p.login, p.kind, p.enterprise_id,
         p.on_behalf_of, coalesce(h.login, ''), c.last_used_at,
         CASE WHEN p.kind = 'agent' THEN CASE WHEN h.gitdb_id IS NOT NULL THEN lower(h.login) ELSE '' END
              WHEN p.gitdb_id IS NOT NULL THEN lower(p.login) ELSE '' END,
         CASE WHEN c.frozen_at IS NOT NULL THEN 'credential' WHEN p.frozen_at IS NOT NULL THEN 'principal'
              WHEN h.frozen_at IS NOT NULL THEN 'human' ELSE '' END,
         CASE WHEN c.frozen_at IS NOT NULL THEN c.frozen_reason WHEN p.frozen_at IS NOT NULL THEN p.frozen_reason
              WHEN h.frozen_at IS NOT NULL THEN h.frozen_reason ELSE '' END,
         least(c.expires_at, coalesce(c.last_used_at, c.created_at) + c.idle_timeout),
         coalesce(c.authenticated_at, c.created_at),
         CASE WHEN c.kind = 'session'
              THEN coalesce(greatest(c.step_up_after, p.step_up_after) > coalesce(c.authenticated_at, c.created_at), false)
              ELSE coalesce(p.step_up_after > coalesce(p.stepped_up_at, '-infinity'), false)
                OR coalesce(h.step_up_after > coalesce(h.stepped_up_at, '-infinity'), false) END,
         CASE WHEN c.kind = 'session' THEN coalesce(ip.slug, '') ELSE '' END,
         e.step_up_max_age
  FROM credentials c
  JOIN principals p ON p.id = c.principal_id AND p.deleted_at IS NULL
  JOIN enterprises e ON e.id = p.enterprise_id
  LEFT JOIN principals h ON h.id = p.on_behalf_of
  LEFT JOIN identity_providers ip ON ip.id = c.provider_id
  WHERE c.secret_hash = secret AND c.revoked_at IS NULL AND (c.expires_at IS NULL OR c.expires_at > at)
    AND (c.idle_timeout IS NULL OR coalesce(c.last_used_at, c.created_at) + c.idle_timeout > at)
    AND (c.provider_id IS NULL OR ip.disabled_at IS NULL)
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_authenticate(bytea, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_authenticate(bytea, timestamptz) TO hagane_app;

-- Taking a sign-in begun also says which session it steps up, if any,
-- and when it expires (so when it began).
DROP FUNCTION hagane_login_take(bytea, timestamptz);
CREATE FUNCTION hagane_login_take(hash bytea, at timestamptz)
RETURNS TABLE (provider_id uuid, nonce text, verifier text, return_to text, step_up_credential uuid, expires_at timestamptz)
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  DELETE FROM login_states s WHERE s.state_hash = hash AND s.expires_at > at
  RETURNING s.provider_id, s.nonce, s.verifier, s.return_to, s.step_up_credential, s.expires_at
$$;
REVOKE ALL ON FUNCTION hagane_login_take(bytea, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_login_take(bytea, timestamptz) TO hagane_app;

-- +goose StatementBegin
-- Begins stepping up the live session the secret names, of provider:
-- its id, or null when the browser has none of that provider (it then
-- signs in afresh).
CREATE FUNCTION hagane_login_begin_step_up(state_hash bytea, provider uuid, nonce text, verifier text,
  return_to text, expires timestamptz, secret bytea, at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  cid uuid;
BEGIN
  SELECT c.id INTO cid FROM credentials c JOIN principals p ON p.id = c.principal_id AND p.deleted_at IS NULL
  WHERE c.secret_hash = secret AND c.kind = 'session' AND c.provider_id = provider AND c.revoked_at IS NULL
    AND (c.expires_at IS NULL OR c.expires_at > at)
    AND (c.idle_timeout IS NULL OR coalesce(c.last_used_at, c.created_at) + c.idle_timeout > at);
  IF cid IS NULL THEN
    RETURN NULL;
  END IF;
  DELETE FROM login_states WHERE login_states.expires_at < now() - interval '1 hour';
  INSERT INTO login_states (state_hash, provider_id, nonce, verifier, return_to, expires_at, step_up_credential)
  VALUES (state_hash, provider, nonce, verifier, return_to, expires, cid);
  RETURN cid;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_login_begin_step_up(bytea, uuid, text, text, text, timestamptz, bytea, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_login_begin_step_up(bytea, uuid, text, text, text, timestamptz, bytea, timestamptz) TO hagane_app;

-- +goose StatementBegin
-- Finishes a step-up: the IdP authenticated sub at auth_at, and the
-- session must be a live one of provider whose person sub is linked to.
-- stepped_up; wrong_person when sub is someone else (or no one); gone
-- when the session ended meanwhile.
CREATE FUNCTION hagane_step_up(credential uuid, provider uuid, sub text, amr_ text[], acr_ text,
  auth_at timestamptz, at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  c credentials;
BEGIN
  SELECT * INTO c FROM credentials x WHERE x.id = credential AND x.kind = 'session' AND x.provider_id = provider
    AND x.revoked_at IS NULL AND (x.expires_at IS NULL OR x.expires_at > at) FOR UPDATE;
  IF NOT FOUND THEN
    RETURN 'gone';
  END IF;
  IF NOT EXISTS (SELECT 1 FROM external_identities x WHERE x.provider_id = provider AND x.subject = sub
                 AND x.principal_id = c.principal_id) THEN
    RETURN 'wrong_person';
  END IF;
  UPDATE credentials SET authenticated_at = auth_at, amr = amr_, acr = acr_, last_used_at = at WHERE id = c.id;
  UPDATE principals SET stepped_up_at = auth_at WHERE id = c.principal_id;
  RETURN 'stepped_up';
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_step_up(uuid, uuid, text, text[], text, timestamptz, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_step_up(uuid, uuid, text, text[], text, timestamptz, timestamptz) TO hagane_app;

-- +goose StatementBegin
-- A new session's authenticated_at: when the IdP says the person
-- authenticated, never after the session began.
CREATE FUNCTION hagane_session_authenticated(credential uuid, auth_at timestamptz) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE credentials SET authenticated_at = least(auth_at, created_at)
  WHERE id = credential AND kind = 'session' AND authenticated_at IS NULL
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_session_authenticated(uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_session_authenticated(uuid, timestamptz) TO hagane_app;

-- +goose StatementBegin
-- A rule's step_up response (the detector's): the finding's session must
-- sign in again before its next write, or, when its credential isn't a
-- session, every session and token of its person. Returns what it marked.
CREATE FUNCTION hagane_finding_step_up(fid uuid, at_ timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  f security_findings;
  what text := '';
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO f FROM security_findings x WHERE x.id = fid FOR UPDATE;
  IF NOT FOUND OR f.state NOT IN ('open', 'confirmed') THEN
    RETURN '';
  END IF;
  IF f.credential_id IS NOT NULL THEN
    UPDATE credentials c SET step_up_after = at_ FROM principals p
    WHERE c.id = f.credential_id AND c.kind = 'session' AND c.revoked_at IS NULL
      AND p.id = c.principal_id AND p.enterprise_id = f.enterprise_id;
    IF FOUND THEN
      what := 'credential:' || f.credential_id;
    END IF;
  END IF;
  IF what = '' AND f.principal_id IS NOT NULL THEN
    UPDATE principals p SET step_up_after = at_
    WHERE p.id = f.principal_id AND p.kind = 'user' AND p.deleted_at IS NULL AND p.enterprise_id = f.enterprise_id;
    IF FOUND THEN
      what := 'principal:' || f.principal_id;
    END IF;
  END IF;
  IF what <> '' THEN
    UPDATE security_findings x SET response = 'stepped_up' WHERE x.id = fid;
    INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
    VALUES (f.enterprise_id, at_, 'security.step_up_required', 'detect', 'hagane', 'bot', what,
      jsonb_build_object('finding', fid, 'rule', f.rule_id, 'principal', (SELECT p.login FROM principals p WHERE p.id = f.principal_id)));
  END IF;
  RETURN what;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_finding_step_up(uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_finding_step_up(uuid, timestamptz) TO hagane_app;

-- +goose StatementBegin
-- An enterprise's session settings, for a holder of enterprise.idps.write
-- in it. Null leaves a setting as it is. False when the caller may not.
CREATE FUNCTION hagane_set_session_settings(eid uuid, max_age int) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF eid IS DISTINCT FROM hagane_current_enterprise()
     OR NOT 'enterprise.idps.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid)) THEN
    RETURN false;
  END IF;
  UPDATE enterprises SET step_up_max_age = coalesce(max_age, step_up_max_age) WHERE id = eid;
  RETURN true;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_set_session_settings(uuid, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_set_session_settings(uuid, int) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_set_session_settings(uuid, int);
DROP FUNCTION hagane_finding_step_up(uuid, timestamptz);
DROP FUNCTION hagane_session_authenticated(uuid, timestamptz);
DROP FUNCTION hagane_step_up(uuid, uuid, text, text[], text, timestamptz, timestamptz);
DROP FUNCTION hagane_login_begin_step_up(bytea, uuid, text, text, text, timestamptz, bytea, timestamptz);

DROP FUNCTION hagane_login_take(bytea, timestamptz);
CREATE FUNCTION hagane_login_take(hash bytea, at timestamptz)
RETURNS TABLE (provider_id uuid, nonce text, verifier text, return_to text)
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  DELETE FROM login_states s WHERE s.state_hash = hash AND s.expires_at > at
  RETURNING s.provider_id, s.nonce, s.verifier, s.return_to
$$;
REVOKE ALL ON FUNCTION hagane_login_take(bytea, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_login_take(bytea, timestamptz) TO hagane_app;

DROP FUNCTION hagane_authenticate(bytea, timestamptz);
-- +goose StatementBegin
CREATE FUNCTION hagane_authenticate(secret bytea, at timestamptz)
RETURNS TABLE (credential_id uuid, credential_kind text, permissions text[], repo_ids uuid[],
               principal_id uuid, login text, kind text, enterprise_id uuid,
               on_behalf_of uuid, on_behalf_login text, last_used_at timestamptz, gitdb_user text,
               frozen text, frozen_reason text, valid_until timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.id, c.kind, c.permissions, c.repo_ids, p.id, p.login, p.kind, p.enterprise_id,
         p.on_behalf_of, coalesce(h.login, ''), c.last_used_at,
         CASE WHEN p.kind = 'agent' THEN CASE WHEN h.gitdb_id IS NOT NULL THEN lower(h.login) ELSE '' END
              WHEN p.gitdb_id IS NOT NULL THEN lower(p.login) ELSE '' END,
         CASE WHEN c.frozen_at IS NOT NULL THEN 'credential' WHEN p.frozen_at IS NOT NULL THEN 'principal'
              WHEN h.frozen_at IS NOT NULL THEN 'human' ELSE '' END,
         CASE WHEN c.frozen_at IS NOT NULL THEN c.frozen_reason WHEN p.frozen_at IS NOT NULL THEN p.frozen_reason
              WHEN h.frozen_at IS NOT NULL THEN h.frozen_reason ELSE '' END,
         least(c.expires_at, coalesce(c.last_used_at, c.created_at) + c.idle_timeout)
  FROM credentials c
  JOIN principals p ON p.id = c.principal_id AND p.deleted_at IS NULL
  LEFT JOIN principals h ON h.id = p.on_behalf_of
  LEFT JOIN identity_providers ip ON ip.id = c.provider_id
  WHERE c.secret_hash = secret AND c.revoked_at IS NULL AND (c.expires_at IS NULL OR c.expires_at > at)
    AND (c.idle_timeout IS NULL OR coalesce(c.last_used_at, c.created_at) + c.idle_timeout > at)
    AND (c.provider_id IS NULL OR ip.disabled_at IS NULL)
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_authenticate(bytea, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_authenticate(bytea, timestamptz) TO hagane_app;

DROP TRIGGER enterprises_step_up_auth ON enterprises;
ALTER TABLE enterprises DROP COLUMN step_up_max_age;
ALTER TABLE login_states DROP COLUMN step_up_credential;
ALTER TABLE principals DROP COLUMN stepped_up_at, DROP COLUMN step_up_after;
ALTER TABLE credentials DROP COLUMN authenticated_at, DROP COLUMN step_up_after;
