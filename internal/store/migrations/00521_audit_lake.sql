-- +goose Up
-- The audit log as an Apache Iceberg table in the enterprise's own bucket
-- (docs/design/audit-iceberg-and-shred.md, part 2).
--
-- audit_lakes is each enterprise's export: where (warehouse, s3://bucket/
-- prefix), with which credentials (static, the secret sealed outside the
-- database, or web identity: a token Hagane's Actions issuer signs,
-- exchanged at STS), and how far it has got. The worker appends records
-- after through_seq as one snapshot and moves metadata_location and
-- through_seq by compare-and-set (hagane_audit_lake_commit), so two
-- replicas never write a batch twice and a crash writes it again. Changing
-- warehouse starts a new table (generation).
--
-- A shred owes each export a rewrite (audit_lake_rewrites): the worker
-- rewrites the rows that name the person, and expires older snapshots.
-- Retention waits for an enabled export, as it waits for streams.

CREATE TABLE audit_lakes (
  enterprise_id     uuid PRIMARY KEY REFERENCES enterprises,
  enabled           boolean NOT NULL DEFAULT true,
  warehouse         text NOT NULL CHECK (warehouse ~ '^s3://[a-z0-9][a-z0-9.-]{1,61}[a-z0-9](/.*)?$'),
  region            text NOT NULL DEFAULT 'us-east-1',
  endpoint          text NOT NULL DEFAULT '',
  path_style        boolean NOT NULL DEFAULT false,
  auth              text NOT NULL CHECK (auth IN ('static', 'web_identity')),
  access_key_id     text NOT NULL DEFAULT '',
  secret            text NOT NULL DEFAULT '',
  role_arn          text NOT NULL DEFAULT '',
  audience          text NOT NULL DEFAULT 'sts.amazonaws.com',
  sts_endpoint      text NOT NULL DEFAULT '',
  interval_minutes  int NOT NULL DEFAULT 5 CHECK (interval_minutes BETWEEN 1 AND 1440),
  generation        int NOT NULL DEFAULT 1,
  metadata_location text,
  through_seq       bigint NOT NULL DEFAULT 0,
  last_error        text NOT NULL DEFAULT '',
  last_attempt_at   timestamptz,
  last_success_at   timestamptz,
  created_by        uuid REFERENCES principals,
  created_at        timestamptz NOT NULL,
  updated_at        timestamptz NOT NULL,
  CHECK (auth <> 'static' OR (access_key_id <> '' AND secret <> '')),
  CHECK (auth <> 'web_identity' OR role_arn <> '')
);

CREATE TABLE audit_lake_rewrites (
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  shred_id      uuid NOT NULL,
  subject_id    uuid NOT NULL,
  generation    int NOT NULL,
  at            timestamptz NOT NULL,
  done_at       timestamptz,
  PRIMARY KEY (enterprise_id, shred_id)
);

ALTER TABLE audit_lakes ENABLE ROW LEVEL SECURITY;
ALTER TABLE audit_lake_rewrites ENABLE ROW LEVEL SECURITY;
CREATE POLICY audit_lakes_read ON audit_lakes FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.audit.read' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)));
CREATE POLICY audit_lakes_insert ON audit_lakes FOR INSERT TO hagane_app
  WITH CHECK (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.audit.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)));
CREATE POLICY audit_lakes_update ON audit_lakes FOR UPDATE TO hagane_app
  USING (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.audit.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)));
GRANT SELECT, INSERT, UPDATE ON audit_lakes TO hagane_app;

-- A shred owes the enterprise's export, if it has a table, a rewrite.
-- +goose StatementBegin
CREATE FUNCTION hagane_audit_lake_owe() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  INSERT INTO audit_lake_rewrites (enterprise_id, shred_id, subject_id, generation, at)
  SELECT l.enterprise_id, NEW.id, NEW.subject_id, l.generation, NEW.at FROM audit_lakes l
  WHERE l.enterprise_id = NEW.enterprise_id AND l.metadata_location IS NOT NULL
  ON CONFLICT DO NOTHING;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER audit_shreds_lake AFTER INSERT ON audit_shreds FOR EACH ROW EXECUTE FUNCTION hagane_audit_lake_owe();

-- ---- The worker's ----

-- The enabled exports due a run: their interval has passed since the last
-- attempt, 10,000 records are waiting, or a rewrite is owed.
CREATE FUNCTION hagane_audit_lakes_due(now_ timestamptz)
RETURNS TABLE (enterprise_id uuid, slug text, warehouse text, region text, endpoint text, path_style boolean, auth text,
  access_key_id text, secret text, role_arn text, audience text, sts_endpoint text, generation int,
  metadata_location text, through_seq bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT l.enterprise_id, e.slug, l.warehouse, l.region, l.endpoint, l.path_style, l.auth, l.access_key_id, l.secret,
    l.role_arn, l.audience, l.sts_endpoint, l.generation, coalesce(l.metadata_location, ''), l.through_seq
  FROM audit_lakes l JOIN enterprises e ON e.id = l.enterprise_id
  WHERE hagane_current_principal() IS NULL AND l.enabled
    AND (l.last_attempt_at IS NULL OR l.last_attempt_at <= now_ - make_interval(mins => l.interval_minutes)
      OR EXISTS (SELECT 1 FROM audit_log a WHERE a.enterprise_id = l.enterprise_id AND a.seq = l.through_seq + 10000)
      OR EXISTS (SELECT 1 FROM audit_lake_rewrites w WHERE w.enterprise_id = l.enterprise_id AND w.done_at IS NULL
                 AND w.generation = l.generation))
$$;

-- The next records for enterprise eid's table, with what each row carries
-- beyond the API's AuditEvent.
CREATE FUNCTION hagane_audit_lake_batch(eid uuid, after_seq bigint, lim int)
RETURNS TABLE (seq bigint, at timestamptz, event text, operation text, actor_id uuid, actor_login text, actor_kind text,
  on_behalf_of uuid, on_behalf_login text, credential_id uuid, resource text, approval_id uuid, approved_by uuid,
  approved_by_login text, source_ip text, user_agent text, detail jsonb, org_id uuid, org_login text, run text,
  hash bytea, prev_hash bytea, pii_version smallint, pii_shredded smallint, pii_salts bytea[], pii_commits bytea[],
  pii_subjects uuid[], canonical text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT a.seq, a.at, a.event, a.operation, coalesce(a.actor_id, '00000000-0000-0000-0000-000000000000'), a.actor_login,
    a.actor_kind, coalesce(a.on_behalf_of, '00000000-0000-0000-0000-000000000000'), a.on_behalf_login,
    coalesce(a.credential_id, '00000000-0000-0000-0000-000000000000'), a.resource,
    coalesce(a.approval_id, '00000000-0000-0000-0000-000000000000'),
    coalesce(a.approved_by, '00000000-0000-0000-0000-000000000000'), a.approved_by_login, a.source_ip, a.user_agent, a.detail,
    coalesce(a.org_id, '00000000-0000-0000-0000-000000000000'), coalesce((SELECT o.login FROM orgs o WHERE o.id = a.org_id), ''), a.run, a.hash, a.prev_hash, a.pii_version,
    a.pii_shredded, a.pii_salts, a.pii_commits,
    ARRAY[coalesce(a.pii_subjects[1], '00000000-0000-0000-0000-000000000000'),
      coalesce(a.pii_subjects[2], '00000000-0000-0000-0000-000000000000'),
      coalesce(a.pii_subjects[3], '00000000-0000-0000-0000-000000000000')],
    convert_from(hagane_audit_canonical(a), 'UTF8')
  FROM audit_log a
  WHERE hagane_current_principal() IS NULL AND a.enterprise_id = eid AND a.seq > after_seq
  ORDER BY a.seq
  LIMIT lim
$$;

-- Moves the table's pointer from old to new, through seq, if it is still
-- at old (and the export is still that table): the commit.
-- +goose StatementBegin
CREATE FUNCTION hagane_audit_lake_commit(eid uuid, gen int, old text, new text, through bigint, at timestamptz)
RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE audit_lakes SET metadata_location = new, through_seq = greatest(through_seq, through), last_error = '',
    last_success_at = at, last_attempt_at = at
  WHERE enterprise_id = eid AND generation = gen AND coalesce(metadata_location, '') = old;
  RETURN FOUND;
END $$;
-- +goose StatementEnd

-- Records a run that failed (err) or had nothing to do ('').
-- +goose StatementBegin
CREATE FUNCTION hagane_audit_lake_result(eid uuid, gen int, err text, at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE audit_lakes SET last_error = left(err, 1000), last_attempt_at = at,
    last_success_at = CASE WHEN err = '' THEN at ELSE last_success_at END
  WHERE enterprise_id = eid AND generation = gen;
END $$;
-- +goose StatementEnd

CREATE FUNCTION hagane_audit_lake_rewrites(eid uuid, gen int)
RETURNS TABLE (shred_id uuid, subject_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT w.shred_id, w.subject_id FROM audit_lake_rewrites w
  WHERE hagane_current_principal() IS NULL AND w.enterprise_id = eid AND w.generation = gen AND w.done_at IS NULL
  ORDER BY w.at, w.shred_id
$$;

-- +goose StatementBegin
CREATE FUNCTION hagane_audit_lake_rewritten(eid uuid, sid uuid, at_ timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE audit_lake_rewrites SET done_at = at_ WHERE enterprise_id = eid AND shred_id = sid AND done_at IS NULL;
END $$;
-- +goose StatementEnd

-- 00023's, again: and an enabled lake export must have the records too.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_audit_prune(now_ timestamptz)
RETURNS TABLE (enterprise_id uuid, through bigint, removed bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE
  e enterprises;
  upto bigint;
  h bytea;
  n bigint;
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN;
  END IF;
  FOR e IN SELECT * FROM enterprises en WHERE en.audit_retention_days IS NOT NULL
    AND NOT EXISTS (SELECT 1 FROM legal_holds lh WHERE lh.enterprise_id = en.id AND lh.released_at IS NULL) LOOP
    SELECT an.seq, an.hash INTO upto, h
    FROM audit_anchors an JOIN audit_log a ON a.enterprise_id = an.enterprise_id AND a.seq = an.seq
    WHERE an.enterprise_id = e.id AND a.at < now_ - make_interval(days => e.audit_retention_days)
      AND an.seq <= coalesce((SELECT min(s.delivered_seq) FROM audit_streams s
                              WHERE s.enterprise_id = e.id AND s.enabled AND s.deleted_at IS NULL), an.seq)
      AND an.seq <= coalesce((SELECT l.through_seq FROM audit_lakes l WHERE l.enterprise_id = e.id AND l.enabled), an.seq)
    ORDER BY an.seq DESC LIMIT 1;
    IF upto IS NULL OR upto <= coalesce((SELECT c.seq FROM audit_chain_starts c WHERE c.enterprise_id = e.id), 0) THEN
      CONTINUE;
    END IF;
    PERFORM set_config('hagane.audit_maintenance', 'on', true);
    DELETE FROM audit_log a WHERE a.enterprise_id = e.id AND a.seq <= upto;
    GET DIAGNOSTICS n = ROW_COUNT;
    PERFORM set_config('hagane.audit_maintenance', 'off', true);
    INSERT INTO audit_chain_starts AS c (enterprise_id, seq, hash) VALUES (e.id, upto, h)
    ON CONFLICT ON CONSTRAINT audit_chain_starts_pkey DO UPDATE SET seq = EXCLUDED.seq, hash = EXCLUDED.hash;
    INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
    VALUES (e.id, now_, 'audit.pruned', 'retention', 'hagane', 'system', 'enterprise:' || e.id,
      jsonb_build_object('through_seq', upto, 'removed', n, 'retention_days', e.audit_retention_days));
    enterprise_id := e.id; through := upto; removed := n;
    RETURN NEXT;
  END LOOP;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
DO $$
DECLARE f text;
BEGIN
  FOREACH f IN ARRAY ARRAY['hagane_audit_lakes_due(timestamptz)', 'hagane_audit_lake_batch(uuid, bigint, int)',
    'hagane_audit_lake_commit(uuid, int, text, text, bigint, timestamptz)', 'hagane_audit_lake_result(uuid, int, text, timestamptz)',
    'hagane_audit_lake_rewrites(uuid, int)', 'hagane_audit_lake_rewritten(uuid, uuid, timestamptz)'] LOOP
    EXECUTE 'REVOKE ALL ON FUNCTION ' || f || ' FROM PUBLIC';
    EXECUTE 'GRANT EXECUTE ON FUNCTION ' || f || ' TO hagane_app';
  END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_audit_prune(now_ timestamptz)
RETURNS TABLE (enterprise_id uuid, through bigint, removed bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE
  e enterprises;
  upto bigint;
  h bytea;
  n bigint;
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN;
  END IF;
  FOR e IN SELECT * FROM enterprises en WHERE en.audit_retention_days IS NOT NULL
    AND NOT EXISTS (SELECT 1 FROM legal_holds lh WHERE lh.enterprise_id = en.id AND lh.released_at IS NULL) LOOP
    SELECT an.seq, an.hash INTO upto, h
    FROM audit_anchors an JOIN audit_log a ON a.enterprise_id = an.enterprise_id AND a.seq = an.seq
    WHERE an.enterprise_id = e.id AND a.at < now_ - make_interval(days => e.audit_retention_days)
      AND an.seq <= coalesce((SELECT min(s.delivered_seq) FROM audit_streams s
                              WHERE s.enterprise_id = e.id AND s.enabled AND s.deleted_at IS NULL), an.seq)
    ORDER BY an.seq DESC LIMIT 1;
    IF upto IS NULL OR upto <= coalesce((SELECT c.seq FROM audit_chain_starts c WHERE c.enterprise_id = e.id), 0) THEN
      CONTINUE;
    END IF;
    PERFORM set_config('hagane.audit_maintenance', 'on', true);
    DELETE FROM audit_log a WHERE a.enterprise_id = e.id AND a.seq <= upto;
    GET DIAGNOSTICS n = ROW_COUNT;
    PERFORM set_config('hagane.audit_maintenance', 'off', true);
    INSERT INTO audit_chain_starts AS c (enterprise_id, seq, hash) VALUES (e.id, upto, h)
    ON CONFLICT ON CONSTRAINT audit_chain_starts_pkey DO UPDATE SET seq = EXCLUDED.seq, hash = EXCLUDED.hash;
    INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
    VALUES (e.id, now_, 'audit.pruned', 'retention', 'hagane', 'system', 'enterprise:' || e.id,
      jsonb_build_object('through_seq', upto, 'removed', n, 'retention_days', e.audit_retention_days));
    enterprise_id := e.id; through := upto; removed := n;
    RETURN NEXT;
  END LOOP;
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_audit_lake_rewritten(uuid, uuid, timestamptz);
DROP FUNCTION hagane_audit_lake_rewrites(uuid, int);
DROP FUNCTION hagane_audit_lake_result(uuid, int, text, timestamptz);
DROP FUNCTION hagane_audit_lake_commit(uuid, int, text, text, bigint, timestamptz);
DROP FUNCTION hagane_audit_lake_batch(uuid, bigint, int);
DROP FUNCTION hagane_audit_lakes_due(timestamptz);
DROP TRIGGER audit_shreds_lake ON audit_shreds;
DROP FUNCTION hagane_audit_lake_owe();
DROP TABLE audit_lake_rewrites, audit_lakes;
