-- +goose Up
-- The agents' trust boundary (security-signals.md §6). A refused call
-- rolls its request back, so what it leaves is written apart from it, by
-- the worker: the approval its person can give for that one call, and the
-- audit record of the refusal (security.refused.trust_boundary or
-- security.refused.fan_out). The finding goes through hagane_raise_finding,
-- and a refusal's is marked refused (hagane_finding_response).

-- +goose StatementBegin
-- Records agent pid's refused call: an approval (pending, for the agent's
-- person, until expires) when approve_ is set, and the audit record.
-- Returns the approval's id, or NULL for none (or no such agent).
CREATE FUNCTION hagane_agent_refused(pid uuid, cid uuid, org_ uuid, event_ text, op text, method_ text, path_ text,
  body_ jsonb, digest text, approve_ boolean, detail_ jsonb, ip text, ua text, at_ timestamptz, expires timestamptz)
RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  p principals;
  aid uuid;
BEGIN
  PERFORM hagane_worker_only();
  IF event_ NOT IN ('security.refused.trust_boundary', 'security.refused.fan_out') THEN
    RAISE EXCEPTION 'hagane_agent_refused: event %', event_;
  END IF;
  SELECT * INTO p FROM principals WHERE id = pid AND kind = 'agent' AND deleted_at IS NULL;
  IF p.id IS NULL OR p.on_behalf_of IS NULL THEN
    RETURN NULL;
  END IF;
  IF approve_ THEN
    aid := gen_random_uuid();
    INSERT INTO approvals (id, enterprise_id, agent_id, on_behalf_of, operation, method, path, body, request_digest, state,
                           requested_at, expires_at)
    VALUES (aid, p.enterprise_id, p.id, p.on_behalf_of, op, method_, path_, body_, digest, 'pending', at_, expires);
  END IF;
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, on_behalf_of,
                         on_behalf_login, credential_id, resource, approval_id, source_ip, user_agent, detail)
  SELECT p.enterprise_id, (SELECT o.id FROM orgs o WHERE o.id = org_ AND o.enterprise_id = p.enterprise_id), at_,
         event_, op, p.id, p.login, p.kind, h.id, h.login,
         (SELECT c.id FROM credentials c WHERE c.id = cid AND c.principal_id = p.id), 'principal:' || p.id, aid,
         coalesce(ip, ''), coalesce(ua, ''), coalesce(detail_, '{}')
  FROM principals h WHERE h.id = p.on_behalf_of;
  RETURN aid;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The run credential cid was minted for ('' for none). The trust boundary
-- keeps a run's state by it, so a run whose credential is renewed (an
-- outside agent's, every 15 minutes) stays the same run.
CREATE FUNCTION hagane_credential_run(cid uuid) RETURNS text
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN coalesce((SELECT c.run FROM credentials c WHERE c.id = cid), '');
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_credential_run(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_credential_run(uuid) TO hagane_app;

REVOKE ALL ON FUNCTION hagane_agent_refused(uuid, uuid, uuid, text, text, text, text, jsonb, text, boolean, jsonb, text, text,
  timestamptz, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_agent_refused(uuid, uuid, uuid, text, text, text, text, jsonb, text, boolean, jsonb, text, text,
  timestamptz, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_credential_run(uuid);
DROP FUNCTION hagane_agent_refused(uuid, uuid, uuid, text, text, text, text, jsonb, text, boolean, jsonb, text, text,
  timestamptz, timestamptz);
