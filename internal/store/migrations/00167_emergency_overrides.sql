-- +goose Up
-- Emergency overrides (docs/design/emergency-override.md): a person with
-- enterprise.overrides.write counts, for a while, as a bypass actor of
-- every ruleset on one repo, for a reason written on an issue or pull
-- request of it. Times are the database's: what's active is what now()
-- says, the same clock the bypass reads.
CREATE TABLE emergency_overrides (
  id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id  uuid NOT NULL REFERENCES enterprises(id) ON DELETE CASCADE,
  repo_id        uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  issue_id       uuid NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
  -- Where it was, as it was named at the start: listed so to those who
  -- may see overrides and can't read the repo or the issue.
  repo_full_name text NOT NULL,
  issue_number   bigint NOT NULL,
  principal_id   uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
  reason         text NOT NULL CHECK (length(btrim(reason)) BETWEEN 20 AND 2000),
  started_at     timestamptz NOT NULL,
  ends_at        timestamptz NOT NULL,
  ended_at       timestamptz,
  ended_by       uuid REFERENCES principals(id) ON DELETE SET NULL,
  CHECK (ends_at > started_at AND ends_at <= started_at + interval '240 minutes'),
  CHECK (ended_at IS NULL OR ended_at >= started_at)
);
CREATE INDEX emergency_overrides_active ON emergency_overrides (repo_id, principal_id, ends_at) WHERE ended_at IS NULL;
CREATE INDEX emergency_overrides_enterprise ON emergency_overrides (enterprise_id, started_at DESC);

-- The request's enterprise permissions: the principal's, as far as its
-- credential's permissions allow (a token for repos reads no overrides).
-- A task's credential has none.
-- +goose StatementBegin
CREATE FUNCTION hagane_request_enterprise_perms(eid uuid) RETURNS text[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c uuid := hagane_current_credential(); cred credentials; perms text[];
BEGIN
  perms := coalesce(hagane_principal_enterprise_perms(hagane_current_principal(), eid), '{}');
  IF c IS NULL THEN
    RETURN perms;
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND OR cred.task_id IS NOT NULL THEN
    RETURN '{}';
  END IF;
  IF cred.permissions IS NOT NULL THEN
    perms := hagane_intersect(perms, cred.permissions);
  END IF;
  RETURN perms;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_request_enterprise_perms(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_request_enterprise_perms(uuid) TO hagane_app;

-- Read by those who may see the enterprise's overrides, by its holder,
-- and by those who read the repo's issues and see the issue it names (the
-- timeline shows it anyway): the reason of one for a confidential issue
-- may say what that issue does.
-- Written only through the functions below.
ALTER TABLE emergency_overrides ENABLE ROW LEVEL SECURITY;
CREATE POLICY emergency_overrides_read ON emergency_overrides FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise() AND (principal_id = hagane_current_principal()
    OR 'enterprise.overrides.read' = ANY(hagane_request_enterprise_perms(enterprise_id))
    OR ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) AND hagane_sees_issue(issue_id))));
GRANT SELECT ON emergency_overrides TO hagane_app;

-- +goose StatementBegin
-- The override p holds on repo rid at at (now, by default), if any.
CREATE FUNCTION hagane_active_override(p uuid, rid uuid, at timestamptz DEFAULT NULL) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT o.id FROM emergency_overrides o JOIN principals pr ON pr.id = o.principal_id AND pr.kind = 'user' AND pr.deleted_at IS NULL
  WHERE o.principal_id = p AND o.repo_id = rid AND o.started_at <= coalesce(at, now())
    AND coalesce(at, now()) < coalesce(o.ended_at, o.ends_at)
  ORDER BY o.started_at DESC LIMIT 1
$$;

-- 00017's, and whoever holds an override on the repo bypasses every
-- ruleset on it while it lasts.
CREATE OR REPLACE FUNCTION hagane_ruleset_bypassed(p uuid, rid uuid, bypass jsonb) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT hagane_active_override(p, rid) IS NOT NULL OR coalesce((SELECT bool_or(
    (a->>'kind' = 'user' AND lower(a->>'name') = lower(pr.login))
    OR (a->>'kind' = 'team' AND EXISTS (
      SELECT 1 FROM team_membership x JOIN teams t ON t.id = x.team_id JOIN repos r ON r.id = rid AND r.org_id = t.org_id
      WHERE x.principal_id = p AND t.slug = a->>'name'))
    OR (a->>'kind' = 'role' AND EXISTS (
      SELECT 1 FROM roles rl JOIN repos r ON r.id = rid
      WHERE rl.level = 'repo' AND rl.name = a->>'name' AND (rl.enterprise_id IS NULL OR rl.enterprise_id = r.enterprise_id)
        AND hagane_role_perms(ARRAY[rl.id]) <@ hagane_principal_repo_perms(p, rid))))
  FROM principals pr, jsonb_array_elements(bypass) a
  WHERE pr.id = p AND pr.deleted_at IS NULL AND pr.kind <> 'agent'), false)
$$;

-- Start an override as the request's principal: a person of the repo's
-- enterprise, which is the request's, with enterprise.overrides.write, on
-- an issue or pull request of the repo, holding none there already. The
-- thread's timeline says so.
CREATE FUNCTION hagane_override_start(rid uuid, num bigint, why text, minutes int) RETURNS emergency_overrides
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); r repos; i issues; o emergency_overrides;
BEGIN
  SELECT x.* INTO r FROM repos x WHERE x.id = rid AND x.enterprise_id = hagane_current_enterprise() AND x.deleted_at IS NULL;
  IF NOT FOUND OR NOT EXISTS (SELECT 1 FROM principals p WHERE p.id = me AND p.kind = 'user' AND p.deleted_at IS NULL)
     OR NOT 'enterprise.overrides.write' = ANY(hagane_request_enterprise_perms(r.enterprise_id)) THEN
    RAISE EXCEPTION 'only a person with enterprise.overrides.write starts an override' USING ERRCODE = 'insufficient_privilege';
  END IF;
  IF minutes IS NULL OR minutes < 1 OR minutes > 240 THEN
    RAISE EXCEPTION 'an override lasts 1 to 240 minutes' USING ERRCODE = 'check_violation';
  END IF;
  -- One the caller can't read, a confidential one included, is as one
  -- that doesn't exist.
  SELECT x.* INTO i FROM issues x WHERE x.repo_id = rid AND x.number = num AND x.deleted_at IS NULL;
  IF NOT FOUND OR NOT hagane_reads_kind(hagane_request_repo_perms(rid), i.kind) OR NOT hagane_sees_issue(i.id) THEN
    RAISE EXCEPTION 'no such issue or pull request' USING ERRCODE = 'no_data_found';
  END IF;
  PERFORM pg_advisory_xact_lock(hashtextextended('override:' || rid::text || ':' || me::text, 0));
  IF hagane_active_override(me, rid) IS NOT NULL THEN
    RAISE EXCEPTION 'an override of yours is active on the repo' USING ERRCODE = 'unique_violation',
      CONSTRAINT = 'emergency_overrides_one_active';
  END IF;
  INSERT INTO emergency_overrides (enterprise_id, repo_id, issue_id, repo_full_name, issue_number, principal_id, reason, started_at, ends_at)
  VALUES (r.enterprise_id, rid, i.id, (SELECT g.login FROM orgs g WHERE g.id = r.org_id) || '/' || r.name, i.number, me, btrim(why),
    now(), now() + make_interval(mins => minutes))
  RETURNING * INTO o;
  INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, data, at)
  VALUES (i.id, rid, 'override_started', me,
    jsonb_build_object('override', o.id, 'reason', o.reason, 'ends_at', o.ends_at), now());
  RETURN o;
END $$;

-- End an override early: its holder, or another with
-- enterprise.overrides.write. Ending one that has ended is no change.
CREATE FUNCTION hagane_override_end(oid uuid) RETURNS emergency_overrides
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); o emergency_overrides;
BEGIN
  SELECT x.* INTO o FROM emergency_overrides x WHERE x.id = oid AND x.enterprise_id = hagane_current_enterprise() FOR UPDATE;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such override' USING ERRCODE = 'no_data_found';
  END IF;
  IF o.principal_id <> me AND NOT 'enterprise.overrides.write' = ANY(hagane_request_enterprise_perms(o.enterprise_id)) THEN
    RAISE EXCEPTION 'only its holder, or another with enterprise.overrides.write, ends an override'
      USING ERRCODE = 'insufficient_privilege';
  END IF;
  IF o.ended_at IS NOT NULL OR o.ends_at <= now() THEN
    RETURN o;
  END IF;
  UPDATE emergency_overrides SET ended_at = now(), ended_by = me WHERE id = oid RETURNING * INTO o;
  INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, data, at)
  VALUES (o.issue_id, o.repo_id, 'override_ended', me, jsonb_build_object('override', o.id), now());
  RETURN o;
END $$;

-- The audit record of a push over git under an override, which has no
-- request of its own: the pushes worker calls it, for pusher p at at.
CREATE FUNCTION hagane_override_used(p uuid, rid uuid, at timestamptz, detail jsonb) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE oid uuid := hagane_active_override(p, rid, at); r repos; pr principals;
BEGIN
  IF oid IS NULL THEN RETURN NULL; END IF;
  SELECT x.* INTO r FROM repos x WHERE x.id = rid;
  SELECT x.* INTO pr FROM principals x WHERE x.id = p;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_id, actor_login, actor_kind, resource, detail, org_id)
  VALUES (r.enterprise_id, coalesce(at, now()), 'override.used', 'gitPush', p, pr.login, pr.kind, 'repo:' || rid::text,
    detail || jsonb_build_object('override', oid), r.org_id);
  RETURN oid;
END $$;
-- The people who own repo rid's org, for the notifier to tell of an
-- override on it.
CREATE FUNCTION hagane_repo_org_owners(rid uuid) RETURNS SETOF text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.login FROM repos r JOIN org_members m ON m.org_id = r.org_id
  JOIN roles rl ON rl.id = m.role_id AND rl.level = 'org' AND rl.name = 'owner'
  JOIN principals p ON p.id = m.principal_id AND p.kind = 'user' AND p.deleted_at IS NULL
  WHERE r.id = rid ORDER BY lower(p.login)
$$;

-- The override the request's principal holds on rid now, if any.
CREATE FUNCTION hagane_my_override(rid uuid) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT hagane_active_override(hagane_current_principal(), rid)
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_active_override(uuid, uuid, timestamptz), hagane_my_override(uuid), hagane_repo_org_owners(uuid),
  hagane_override_start(uuid, bigint, text, int), hagane_override_end(uuid), hagane_override_used(uuid, uuid, timestamptz, jsonb)
  FROM PUBLIC;
-- The pushes worker, like the request, is hagane_app.
GRANT EXECUTE ON FUNCTION hagane_my_override(uuid), hagane_repo_org_owners(uuid), hagane_override_start(uuid, bigint, text, int), hagane_override_end(uuid),
  hagane_override_used(uuid, uuid, timestamptz, jsonb) TO hagane_app;

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_ruleset_bypassed(p uuid, rid uuid, bypass jsonb) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(bool_or(
    (a->>'kind' = 'user' AND lower(a->>'name') = lower(pr.login))
    OR (a->>'kind' = 'team' AND EXISTS (
      SELECT 1 FROM team_membership x JOIN teams t ON t.id = x.team_id JOIN repos r ON r.id = rid AND r.org_id = t.org_id
      WHERE x.principal_id = p AND t.slug = a->>'name'))
    OR (a->>'kind' = 'role' AND EXISTS (
      SELECT 1 FROM roles rl JOIN repos r ON r.id = rid
      WHERE rl.level = 'repo' AND rl.name = a->>'name' AND (rl.enterprise_id IS NULL OR rl.enterprise_id = r.enterprise_id)
        AND hagane_role_perms(ARRAY[rl.id]) <@ hagane_principal_repo_perms(p, rid)))), false)
  FROM principals pr, jsonb_array_elements(bypass) a
  WHERE pr.id = p AND pr.deleted_at IS NULL AND pr.kind <> 'agent'
$$;
-- +goose StatementEnd
DROP FUNCTION hagane_my_override(uuid);
DROP FUNCTION hagane_repo_org_owners(uuid);
DROP FUNCTION hagane_override_used(uuid, uuid, timestamptz, jsonb);
DROP FUNCTION hagane_override_end(uuid);
DROP FUNCTION hagane_override_start(uuid, bigint, text, int);
DROP FUNCTION hagane_active_override(uuid, uuid, timestamptz);
DROP TABLE emergency_overrides;
DROP FUNCTION hagane_request_enterprise_perms(uuid);
