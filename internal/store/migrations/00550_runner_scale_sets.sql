-- +goose Up
-- Scale sets registered with Hagane (docs/design/runner-autoscaling.md,
-- decision 9), as GitHub's Actions Runner Controller registers its runner
-- scale sets. 00473 split demand between the peers a scaler named, so a
-- scale set run by another operator or cluster wasn't split from, and both
-- scaled up for the same jobs. Now the scaler registers its scale set and
-- holds it with a lease it renews, and demand is split across every live
-- registered scale set of the org, whoever runs it.
--
--   - A scale set belongs to an org or a repo (as runners do), by name,
--     unique in its scope. It has a class and label names, and the
--     credential that manages it: the one that registered it, or a token
--     rotated from that one (credentials.rotated_from, 00472).
--   - Its lease runs out lease_seconds after its last heartbeat. Then it
--     isn't counted, by others or itself: its jobs go to the others. Its
--     runners are left alone. Another credential may then take the name
--     over by registering it. A week after, housekeeping removes it.
--   - While the cell is read-only, heartbeats can't be written. The server
--     passes frozen_, when writes stopped, and resumed_, when they came
--     back: a lease live at frozen_ stays live until a full lease after
--     resumed_ (hagane_scale_set_live).

CREATE TABLE runner_scale_sets (
  id               bigserial PRIMARY KEY,
  enterprise_id    uuid NOT NULL REFERENCES enterprises,
  org_id           uuid REFERENCES orgs ON DELETE CASCADE,
  repo_id          uuid REFERENCES repos ON DELETE CASCADE,
  name             text NOT NULL CHECK (length(name) BETWEEN 1 AND 253),
  class            text NOT NULL CHECK (class IN ('standard', 'agent')),
  labels           text[] NOT NULL CHECK (cardinality(labels) BETWEEN 1 AND 64),
  credential_id    uuid REFERENCES credentials ON DELETE SET NULL,
  principal_id     uuid REFERENCES principals ON DELETE SET NULL,
  lease_seconds    int NOT NULL CHECK (lease_seconds BETWEEN 30 AND 3600),
  lease_expires_at timestamptz NOT NULL,
  heartbeat_at     timestamptz NOT NULL,
  created_at       timestamptz NOT NULL,
  updated_at       timestamptz NOT NULL,
  CHECK (num_nonnulls(org_id, repo_id) = 1)
);
CREATE UNIQUE INDEX runner_scale_sets_org_name ON runner_scale_sets (org_id, name) WHERE org_id IS NOT NULL;
CREATE UNIQUE INDEX runner_scale_sets_repo_name ON runner_scale_sets (repo_id, name) WHERE repo_id IS NOT NULL;
CREATE INDEX runner_scale_sets_lease ON runner_scale_sets (enterprise_id, class, lease_expires_at);

ALTER TABLE runner_scale_sets ENABLE ROW LEVEL SECURITY;
CREATE POLICY runner_scale_sets_scope ON runner_scale_sets FOR SELECT TO hagane_app
  USING (hagane_runners_scope_ok(hagane_current_principal(), enterprise_id, org_id, repo_id));
GRANT SELECT ON runner_scale_sets TO hagane_app;

-- +goose StatementBegin
-- Whether a scale set's lease holds at at: not run out, or held through a
-- read-only window that began at frozen_ and, if it has ended, ended at
-- resumed_ less than a lease ago.
CREATE FUNCTION hagane_scale_set_live(s runner_scale_sets, at_ timestamptz, frozen_ timestamptz, resumed_ timestamptz)
RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT s.lease_expires_at > at_
      OR (frozen_ IS NOT NULL AND s.lease_expires_at > frozen_
          AND (resumed_ IS NULL OR at_ < resumed_ + make_interval(secs => s.lease_seconds)))
$$;

-- Whether the caller's credential manages s: it is s's credential, or was
-- rotated from it (at any remove), or s's credential is gone and the
-- caller is the principal that held it.
CREATE FUNCTION hagane_scale_set_manages(s runner_scale_sets) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH RECURSIVE chain(id, depth) AS (
    SELECT c.rotated_from, 1 FROM credentials c WHERE c.id = hagane_current_credential() AND c.rotated_from IS NOT NULL
    UNION ALL
    SELECT c.rotated_from, ch.depth + 1 FROM credentials c JOIN chain ch ON c.id = ch.id
    WHERE c.rotated_from IS NOT NULL AND ch.depth < 1000)
  SELECT hagane_current_credential() IS NOT NULL AND (
    s.credential_id = hagane_current_credential()
    OR (s.credential_id IS NULL AND s.principal_id = hagane_current_principal())
    OR (s.credential_id IS NOT NULL AND EXISTS (SELECT 1 FROM chain WHERE chain.id = s.credential_id)))
$$;

-- The scope's enterprise if the caller holds its runners permission (org
-- oid, or repo rid), else null; org_ is the org (a repo's).
CREATE FUNCTION hagane_scale_set_scope(oid uuid, rid uuid, OUT eid uuid, OUT org_ uuid)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF rid IS NOT NULL THEN
    SELECT p.enterprise_id, p.org_id INTO eid, org_ FROM repos p WHERE p.id = rid AND p.deleted_at IS NULL;
  ELSE
    SELECT o.enterprise_id, o.id INTO eid, org_ FROM orgs o WHERE o.id = oid AND o.deleted_at IS NULL;
  END IF;
  IF eid IS NULL OR NOT hagane_runners_scope_ok(hagane_current_principal(), eid, CASE WHEN rid IS NULL THEN oid END, rid) THEN
    eid := NULL;
    org_ := NULL;
  END IF;
END $$;

-- A scope's scale sets, with their lease's state and who manages them.
CREATE FUNCTION hagane_runner_scale_sets(oid uuid, rid uuid, at_ timestamptz, frozen_ timestamptz, resumed_ timestamptz)
RETURNS TABLE (id bigint, name text, class text, labels text[], lease_seconds int, lease_expires_at timestamptz,
               heartbeat_at timestamptz, created_at timestamptz, updated_at timestamptz, live boolean, manager text,
               credential_name text, managed_by_caller boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE sc record;
BEGIN
  SELECT * INTO sc FROM hagane_scale_set_scope(oid, rid);
  IF sc.eid IS NULL THEN
    RETURN;
  END IF;
  RETURN QUERY
  SELECT s.id, s.name, s.class, s.labels, s.lease_seconds, s.lease_expires_at, s.heartbeat_at, s.created_at, s.updated_at,
         hagane_scale_set_live(s, at_, frozen_, resumed_), coalesce(p.login, ''), coalesce(c.name, ''),
         hagane_scale_set_manages(s)
  FROM runner_scale_sets s
  LEFT JOIN principals p ON p.id = s.principal_id
  LEFT JOIN credentials c ON c.id = s.credential_id
  WHERE CASE WHEN rid IS NOT NULL THEN s.repo_id = rid ELSE s.org_id = oid END
  ORDER BY s.name COLLATE "C", s.id;
END $$;

-- Registers the scale set name_ of the scope, or updates it: its class,
-- labels (sorted names) and lease, renewed now. outcome:
--   created, updated (class or labels changed), renewed (nothing did);
--   taken_over: its lease had run out, and another credential held it
--   (previous is that one's principal);
--   taken: another credential holds it and its lease is live (no change);
--   too_many: the scope has 500 scale sets already;
--   missing: not the scope's runners permission.
CREATE FUNCTION hagane_register_scale_set(oid uuid, rid uuid, name_ text, cls text, labels_ text[], lease int,
                                          at_ timestamptz, frozen_ timestamptz, resumed_ timestamptz)
RETURNS TABLE (outcome text, id bigint, previous uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE sc record; x runner_scale_sets; me uuid := hagane_current_principal(); cred uuid := hagane_current_credential();
  nid bigint; mine boolean; changed boolean;
BEGIN
  SELECT * INTO sc FROM hagane_scale_set_scope(oid, rid);
  IF sc.eid IS NULL OR cred IS NULL THEN
    RETURN QUERY SELECT 'missing'::text, NULL::bigint, NULL::uuid;
    RETURN;
  END IF;
  -- One registration of a name at a time, so two first registrations
  -- don't both insert.
  PERFORM pg_advisory_xact_lock(hashtext('hagane_scale_set:' || coalesce(rid, oid)::text || ':' || name_));
  SELECT * INTO x FROM runner_scale_sets s
  WHERE CASE WHEN rid IS NOT NULL THEN s.repo_id = rid ELSE s.org_id = oid END AND s.name = name_ FOR UPDATE;
  IF NOT FOUND THEN
    -- A runaway scaler registering name after name stops here.
    IF (SELECT count(*) FROM runner_scale_sets s
        WHERE CASE WHEN rid IS NOT NULL THEN s.repo_id = rid ELSE s.org_id = oid END) >= 500 THEN
      RETURN QUERY SELECT 'too_many'::text, NULL::bigint, NULL::uuid;
      RETURN;
    END IF;
    INSERT INTO runner_scale_sets (enterprise_id, org_id, repo_id, name, class, labels, credential_id, principal_id,
                                   lease_seconds, lease_expires_at, heartbeat_at, created_at, updated_at)
    VALUES (sc.eid, CASE WHEN rid IS NULL THEN oid END, rid, name_, cls, labels_, cred, me, lease,
            at_ + make_interval(secs => lease), at_, at_, at_)
    RETURNING runner_scale_sets.id INTO nid;
    RETURN QUERY SELECT 'created'::text, nid, NULL::uuid;
    RETURN;
  END IF;
  mine := hagane_scale_set_manages(x);
  IF NOT mine AND hagane_scale_set_live(x, at_, frozen_, resumed_) THEN
    RETURN QUERY SELECT 'taken'::text, x.id, x.principal_id;
    RETURN;
  END IF;
  changed := x.class <> cls OR x.labels <> labels_;
  UPDATE runner_scale_sets s SET class = cls, labels = labels_, credential_id = cred, principal_id = me,
    lease_seconds = lease, lease_expires_at = at_ + make_interval(secs => lease), heartbeat_at = at_,
    updated_at = CASE WHEN changed OR NOT mine THEN at_ ELSE s.updated_at END
  WHERE s.id = x.id;
  RETURN QUERY SELECT CASE WHEN NOT mine THEN 'taken_over' WHEN changed THEN 'updated' ELSE 'renewed' END,
                      x.id, CASE WHEN NOT mine THEN x.principal_id END;
END $$;

-- Whether the caller may heartbeat scale set sid of the scope: ok,
-- not_manager (another credential manages it), or missing.
CREATE FUNCTION hagane_scale_set_check(oid uuid, rid uuid, sid bigint) RETURNS text
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE sc record; x runner_scale_sets;
BEGIN
  SELECT * INTO sc FROM hagane_scale_set_scope(oid, rid);
  IF sc.eid IS NULL THEN
    RETURN 'missing';
  END IF;
  SELECT * INTO x FROM runner_scale_sets s
  WHERE s.id = sid AND CASE WHEN rid IS NOT NULL THEN s.repo_id = rid ELSE s.org_id = oid END;
  IF NOT FOUND THEN
    RETURN 'missing';
  END IF;
  RETURN CASE WHEN hagane_scale_set_manages(x) THEN 'ok' ELSE 'not_manager' END;
END $$;

-- Renews scale set sid's lease, for lease seconds (null: as before), by
-- the credential that manages it, which becomes the one it names (a
-- rotated token takes over from its predecessor). outcome: renewed;
-- resumed (its lease had run out); not_manager; missing.
CREATE FUNCTION hagane_scale_set_heartbeat(oid uuid, rid uuid, sid bigint, lease int, at_ timestamptz,
                                           frozen_ timestamptz, resumed_ timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x runner_scale_sets; ok text; live boolean;
BEGIN
  ok := hagane_scale_set_check(oid, rid, sid);
  IF ok <> 'ok' THEN
    RETURN ok;
  END IF;
  SELECT * INTO x FROM runner_scale_sets s WHERE s.id = sid FOR UPDATE;
  live := hagane_scale_set_live(x, at_, frozen_, resumed_);
  UPDATE runner_scale_sets s SET lease_seconds = coalesce(lease, s.lease_seconds),
    lease_expires_at = at_ + make_interval(secs => coalesce(lease, s.lease_seconds)), heartbeat_at = at_,
    credential_id = hagane_current_credential(), principal_id = hagane_current_principal()
  WHERE s.id = sid;
  RETURN CASE WHEN live THEN 'renewed' ELSE 'resumed' END;
END $$;

-- Removes scale set sid of the scope, by its runners permission: its
-- scaler deregistering it, or an admin. Its runners are left alone.
-- Returns its name and whether the caller managed it; no row if missing.
CREATE FUNCTION hagane_delete_scale_set(oid uuid, rid uuid, sid bigint)
RETURNS TABLE (name text, managed boolean)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE sc record; x runner_scale_sets;
BEGIN
  SELECT * INTO sc FROM hagane_scale_set_scope(oid, rid);
  IF sc.eid IS NULL THEN
    RETURN;
  END IF;
  DELETE FROM runner_scale_sets s
  WHERE s.id = sid AND CASE WHEN rid IS NOT NULL THEN s.repo_id = rid ELSE s.org_id = oid END
  RETURNING * INTO x;
  IF x.id IS NULL THEN
    RETURN;
  END IF;
  RETURN QUERY SELECT x.name, hagane_scale_set_manages(x);
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_scale_set_live(runner_scale_sets, timestamptz, timestamptz, timestamptz),
  hagane_scale_set_manages(runner_scale_sets), hagane_scale_set_scope(uuid, uuid),
  hagane_runner_scale_sets(uuid, uuid, timestamptz, timestamptz, timestamptz),
  hagane_register_scale_set(uuid, uuid, text, text, text[], int, timestamptz, timestamptz, timestamptz),
  hagane_scale_set_check(uuid, uuid, bigint),
  hagane_scale_set_heartbeat(uuid, uuid, bigint, int, timestamptz, timestamptz, timestamptz),
  hagane_delete_scale_set(uuid, uuid, bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_scale_set_live(runner_scale_sets, timestamptz, timestamptz, timestamptz),
  hagane_runner_scale_sets(uuid, uuid, timestamptz, timestamptz, timestamptz),
  hagane_register_scale_set(uuid, uuid, text, text, text[], int, timestamptz, timestamptz, timestamptz),
  hagane_scale_set_check(uuid, uuid, bigint),
  hagane_scale_set_heartbeat(uuid, uuid, bigint, int, timestamptz, timestamptz, timestamptz),
  hagane_delete_scale_set(uuid, uuid, bigint) TO hagane_app;

-- Demand split across the registered scale sets. 00473's, with the
-- asking scale set by id (self_id, its own scope's) in place of a name
-- and the peers its scaler named: the others are every live registered
-- scale set of the org and class, the org's own and its repos'. A job is
-- ceded when one of them ranks before the asking one for it (a repo's
-- before an org's, then the fewest labels, then the lowest name, byte by
-- byte), or when the asking one's own lease has run out. Without self_id,
-- nothing is ceded.
DROP FUNCTION hagane_runner_demand(uuid, uuid, text, text[], text, text[], text[], text[]);
-- +goose StatementBegin
CREATE FUNCTION hagane_runner_demand(oid uuid, rid uuid, cls text, labels_ text[], self_id bigint, at_ timestamptz,
                                     frozen_ timestamptz, resumed_ timestamptz)
RETURNS TABLE (runs_on text[], queued bigint, held bigint, running bigint, oldest_queued_at timestamptz, ceded bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE sc record; self runner_scale_sets; self_live boolean := true;
  self_scope int := CASE WHEN rid IS NULL THEN 1 ELSE 0 END;
  self_card int := 2147483647; self_name text := '';
BEGIN
  SELECT * INTO sc FROM hagane_scale_set_scope(oid, rid);
  IF sc.eid IS NULL THEN
    RETURN;
  END IF;
  IF self_id IS NOT NULL THEN
    SELECT * INTO self FROM runner_scale_sets s
    WHERE s.id = self_id AND CASE WHEN rid IS NOT NULL THEN s.repo_id = rid ELSE s.org_id = oid END;
    IF NOT FOUND THEN
      RETURN;
    END IF;
    self_live := hagane_scale_set_live(self, at_, frozen_, resumed_);
    self_card := cardinality(self.labels);
    self_name := self.name;
  END IF;
  RETURN QUERY
  WITH peers AS (
    SELECT CASE WHEN s.repo_id IS NULL THEN 1 ELSE 0 END AS scope, s.labels, s.repo_id, s.name
    FROM runner_scale_sets s
    LEFT JOIN repos p ON p.id = s.repo_id AND p.deleted_at IS NULL
    WHERE self_id IS NOT NULL AND s.id <> self_id AND s.enterprise_id = sc.eid AND s.class = cls
      AND (s.org_id = sc.org_ OR p.org_id = sc.org_)
      AND hagane_scale_set_live(s, at_, frozen_, resumed_)
  ), jobs AS (
    SELECT (SELECT array_agg(DISTINCT l ORDER BY l) FROM unnest(j.runs_on) l) AS runs_on, j.status, j.queued_at,
           j.status = 'queued' AND hagane_job_takeable(j) AS ok,
           NOT self_live OR EXISTS (SELECT 1 FROM peers pr
                   WHERE pr.labels @> j.runs_on AND (pr.repo_id IS NULL OR pr.repo_id = j.repo_id)
                     AND (pr.scope, cardinality(pr.labels), pr.name COLLATE "C") < (self_scope, self_card, self_name COLLATE "C")) AS ceded
    FROM workflow_jobs j
    WHERE j.status IN ('queued', 'running') AND j.enterprise_id = sc.eid AND j.class = cls AND cardinality(j.runs_on) > 0
      AND (labels_ IS NULL OR j.runs_on <@ labels_)
      AND (CASE WHEN rid IS NOT NULL THEN j.repo_id = rid
                ELSE j.repo_id IN (SELECT p.id FROM repos p WHERE p.org_id = oid) END)
  )
  SELECT s.runs_on, count(*) FILTER (WHERE s.status = 'queued' AND s.ok AND NOT s.ceded),
         count(*) FILTER (WHERE s.status = 'queued' AND NOT s.ok AND NOT s.ceded),
         count(*) FILTER (WHERE s.status = 'running' AND NOT s.ceded),
         min(s.queued_at) FILTER (WHERE s.status = 'queued' AND s.ok AND NOT s.ceded),
         count(*) FILTER (WHERE s.status = 'queued' AND s.ok AND s.ceded)
  FROM jobs s
  GROUP BY s.runs_on
  ORDER BY count(*) FILTER (WHERE s.status = 'queued' AND NOT s.ceded) DESC, s.runs_on
  LIMIT 100;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_runner_demand(uuid, uuid, text, text[], bigint, timestamptz, timestamptz, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_runner_demand(uuid, uuid, text, text[], bigint, timestamptz, timestamptz, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_runner_demand(uuid, uuid, text, text[], bigint, timestamptz, timestamptz, timestamptz);
-- +goose StatementBegin
-- 00473's.
CREATE FUNCTION hagane_runner_demand(oid uuid, rid uuid, cls text, labels_ text[], self_name text,
                                     peer_names text[], peer_repos text[], peer_labels text[])
RETURNS TABLE (runs_on text[], queued bigint, held bigint, running bigint, oldest_queued_at timestamptz, ceded bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); eid uuid; org_ uuid := oid;
  self_scope int := CASE WHEN rid IS NULL THEN 1 ELSE 0 END;
  self_card int := coalesce(cardinality(labels_), 2147483647);
BEGIN
  IF rid IS NOT NULL THEN
    SELECT p.enterprise_id, p.org_id INTO eid, org_ FROM repos p WHERE p.id = rid AND p.deleted_at IS NULL;
  ELSE
    SELECT o.enterprise_id INTO eid FROM orgs o WHERE o.id = oid AND o.deleted_at IS NULL;
  END IF;
  IF eid IS NULL OR NOT hagane_runners_scope_ok(me, eid, CASE WHEN rid IS NULL THEN oid END, rid) THEN
    RETURN;
  END IF;
  RETURN QUERY
  WITH peers AS (
    SELECT n.name, n.scope, n.labels, p.id AS repo_id
    FROM (SELECT x.name, CASE WHEN x.repo = '' THEN 1 ELSE 0 END AS scope, x.repo,
                 string_to_array(x.labels, ',') AS labels
          FROM unnest(coalesce(peer_names, '{}'), coalesce(peer_repos, '{}'), coalesce(peer_labels, '{}')) AS x(name, repo, labels)
          WHERE x.name IS NOT NULL AND x.labels IS NOT NULL) n
    LEFT JOIN repos p ON n.repo <> '' AND p.org_id = org_ AND lower(p.name) = lower(n.repo) AND p.deleted_at IS NULL
    WHERE n.repo = '' OR p.id IS NOT NULL
  ), jobs AS (
    SELECT (SELECT array_agg(DISTINCT l ORDER BY l) FROM unnest(j.runs_on) l) AS runs_on, j.status, j.queued_at,
           j.status = 'queued' AND hagane_job_takeable(j) AS ok,
           EXISTS (SELECT 1 FROM peers pr
                   WHERE pr.labels @> j.runs_on AND (pr.repo_id IS NULL OR pr.repo_id = j.repo_id)
                     AND (pr.scope, cardinality(pr.labels), pr.name COLLATE "C") < (self_scope, self_card, coalesce(self_name, '') COLLATE "C")) AS ceded
    FROM workflow_jobs j
    WHERE j.status IN ('queued', 'running') AND j.enterprise_id = eid AND j.class = cls AND cardinality(j.runs_on) > 0
      AND (labels_ IS NULL OR j.runs_on <@ labels_)
      AND (CASE WHEN rid IS NOT NULL THEN j.repo_id = rid
                ELSE j.repo_id IN (SELECT p.id FROM repos p WHERE p.org_id = oid) END)
  )
  SELECT s.runs_on, count(*) FILTER (WHERE s.status = 'queued' AND s.ok AND NOT s.ceded),
         count(*) FILTER (WHERE s.status = 'queued' AND NOT s.ok AND NOT s.ceded),
         count(*) FILTER (WHERE s.status = 'running' AND NOT s.ceded),
         min(s.queued_at) FILTER (WHERE s.status = 'queued' AND s.ok AND NOT s.ceded),
         count(*) FILTER (WHERE s.status = 'queued' AND s.ok AND s.ceded)
  FROM jobs s
  GROUP BY s.runs_on
  ORDER BY count(*) FILTER (WHERE s.status = 'queued' AND NOT s.ceded) DESC, s.runs_on
  LIMIT 100;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_runner_demand(uuid, uuid, text, text[], text, text[], text[], text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_runner_demand(uuid, uuid, text, text[], text, text[], text[], text[]) TO hagane_app;

DROP FUNCTION hagane_delete_scale_set(uuid, uuid, bigint);
DROP FUNCTION hagane_scale_set_heartbeat(uuid, uuid, bigint, int, timestamptz, timestamptz, timestamptz);
DROP FUNCTION hagane_scale_set_check(uuid, uuid, bigint);
DROP FUNCTION hagane_register_scale_set(uuid, uuid, text, text, text[], int, timestamptz, timestamptz, timestamptz);
DROP FUNCTION hagane_runner_scale_sets(uuid, uuid, timestamptz, timestamptz, timestamptz);
DROP FUNCTION hagane_scale_set_scope(uuid, uuid);
DROP FUNCTION hagane_scale_set_manages(runner_scale_sets);
DROP FUNCTION hagane_scale_set_live(runner_scale_sets, timestamptz, timestamptz, timestamptz);
DROP TABLE runner_scale_sets;
