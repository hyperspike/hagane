-- +goose Up
-- More of security in audit streams (docs/design/security-signals.md §2.6):
-- the signal classes api.refused and credential.use (sign-ins, as OCSF
-- Authentication), and security.finding, each finding once as it's
-- raised, as an OCSF Detection Finding. Findings are read in the order
-- they were raised, a minute behind now, and a stream keeps its place in
-- them as it does in signals, from when it first carries the class.

ALTER TABLE security_findings ADD COLUMN raised_at timestamptz NOT NULL DEFAULT now();
UPDATE security_findings SET raised_at = first_at;
CREATE INDEX security_findings_raised ON security_findings (enterprise_id, raised_at, id);

ALTER TABLE audit_streams DROP CONSTRAINT audit_streams_classes_check;
ALTER TABLE audit_streams
  ADD CONSTRAINT audit_streams_classes_check CHECK (cardinality(classes) > 0
    AND classes <@ ARRAY['audit', 'git.access', 'git.refused', 'lfs.download', 'registry.pull', 'archive.download', 'api.refused',
      'credential.use', 'security.finding']),
  ADD COLUMN findings_at timestamptz,
  ADD COLUMN findings_id uuid;

-- +goose StatementBegin
-- A stream starts on findings when it first carries the class: a trigger,
-- so the API's create and update need no change.
CREATE FUNCTION hagane_audit_stream_findings_start() RETURNS trigger
LANGUAGE plpgsql SET search_path = public, pg_temp AS $$
BEGIN
  IF 'security.finding' = ANY(NEW.classes) AND NEW.findings_at IS NULL THEN
    NEW.findings_at := now();
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd

CREATE TRIGGER audit_streams_findings_start BEFORE INSERT OR UPDATE OF classes ON audit_streams
  FOR EACH ROW EXECUTE FUNCTION hagane_audit_stream_findings_start();

DROP FUNCTION hagane_audit_pending_streams();

-- +goose StatementBegin
-- The enabled streams with something to deliver: audit records past
-- delivered_seq, or signal or finding classes to read; and when a failing
-- one may be tried again (NULL: now).
CREATE FUNCTION hagane_audit_pending_streams()
RETURNS TABLE (id uuid, enterprise_id uuid, slug text, kind text, url text, secret text, delivered_seq bigint,
  classes text[], signals_at timestamptz, signals_id bigint, retry_after timestamptz, findings_at timestamptz,
  findings_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.enterprise_id, e.slug, s.kind, s.url, s.secret, s.delivered_seq, s.classes, coalesce(s.signals_at, now()),
    s.signals_id, s.retry_after, coalesce(s.findings_at, now()), coalesce(s.findings_id, '00000000-0000-0000-0000-000000000000')
  FROM audit_streams s JOIN enterprises e ON e.id = s.enterprise_id
  WHERE hagane_current_principal() IS NULL AND s.enabled AND s.deleted_at IS NULL
    AND (EXISTS (SELECT 1 FROM audit_log a WHERE a.enterprise_id = s.enterprise_id AND a.seq > s.delivered_seq)
      OR s.classes <> '{audit}')
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- A stream's next findings: raised after its place and before until, in
-- the order raised, with the names a stream shows.
CREATE FUNCTION hagane_audit_stream_findings(stream uuid, until timestamptz, lim int)
RETURNS TABLE (id uuid, raised_at timestamptz, rule_id text, severity text, mode text, state text, response text,
  group_key text, principal_id uuid, principal_login text, principal_kind text, on_behalf_login text, credential_id uuid,
  org_login text, run text, source_ip text, first_at timestamptz, last_at timestamptz, count bigint, evidence jsonb)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN;
  END IF;
  RETURN QUERY
    SELECT f.id, f.raised_at, f.rule_id, f.severity, f.mode, f.state, f.response, f.group_key, f.principal_id,
      coalesce(p.login::text, ''), coalesce(p.kind::text, ''), coalesce(h.login::text, ''), f.credential_id,
      coalesce(o.login::text, ''), f.run, f.source_ip, f.first_at, f.last_at, f.count, f.evidence
    FROM audit_streams s
    JOIN security_findings f ON f.enterprise_id = s.enterprise_id
    LEFT JOIN principals p ON p.id = f.principal_id
    LEFT JOIN principals h ON h.id = p.on_behalf_of
    LEFT JOIN orgs o ON o.id = f.org_id
    WHERE s.id = stream AND f.raised_at < until
      AND (f.raised_at, f.id) > (coalesce(s.findings_at, now()), coalesce(s.findings_id, '00000000-0000-0000-0000-000000000000'))
    ORDER BY f.raised_at, f.id
    LIMIT lim;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Records a delivery of findings: through (at, fid) on success (err ''),
-- or the error.
CREATE FUNCTION hagane_audit_stream_findings_result(stream uuid, at_ timestamptz, fid uuid, err text, now_ timestamptz)
RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN;
  END IF;
  IF err = '' THEN
    UPDATE audit_streams SET findings_at = at_, findings_id = fid, last_error = '', last_attempt_at = now_,
      last_success_at = now_
    WHERE id = stream;
  ELSE
    UPDATE audit_streams SET last_error = left(err, 1000), last_attempt_at = now_ WHERE id = stream;
  END IF;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_audit_pending_streams(), hagane_audit_stream_findings(uuid, timestamptz, int),
  hagane_audit_stream_findings_result(uuid, timestamptz, uuid, text, timestamptz), hagane_audit_stream_findings_start()
  FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_audit_pending_streams(), hagane_audit_stream_findings(uuid, timestamptz, int),
  hagane_audit_stream_findings_result(uuid, timestamptz, uuid, text, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_audit_stream_findings_result(uuid, timestamptz, uuid, text, timestamptz);
DROP FUNCTION hagane_audit_stream_findings(uuid, timestamptz, int);
DROP FUNCTION hagane_audit_pending_streams();

-- +goose StatementBegin
CREATE FUNCTION hagane_audit_pending_streams()
RETURNS TABLE (id uuid, enterprise_id uuid, slug text, kind text, url text, secret text, delivered_seq bigint,
  classes text[], signals_at timestamptz, signals_id bigint, retry_after timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.enterprise_id, e.slug, s.kind, s.url, s.secret, s.delivered_seq, s.classes, coalesce(s.signals_at, now()),
    s.signals_id, s.retry_after
  FROM audit_streams s JOIN enterprises e ON e.id = s.enterprise_id
  WHERE hagane_current_principal() IS NULL AND s.enabled AND s.deleted_at IS NULL
    AND (EXISTS (SELECT 1 FROM audit_log a WHERE a.enterprise_id = s.enterprise_id AND a.seq > s.delivered_seq)
      OR s.classes <> '{audit}')
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_audit_pending_streams() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_audit_pending_streams() TO hagane_app;

DROP TRIGGER audit_streams_findings_start ON audit_streams;
DROP FUNCTION hagane_audit_stream_findings_start();
UPDATE audit_streams SET classes = array_remove(array_remove(array_remove(classes, 'api.refused'), 'credential.use'),
  'security.finding');
UPDATE audit_streams SET classes = '{audit}' WHERE cardinality(classes) = 0;
ALTER TABLE audit_streams DROP CONSTRAINT audit_streams_classes_check;
ALTER TABLE audit_streams DROP COLUMN findings_at, DROP COLUMN findings_id,
  ADD CONSTRAINT audit_streams_classes_check CHECK (cardinality(classes) > 0
    AND classes <@ ARRAY['audit', 'git.access', 'git.refused', 'lfs.download', 'registry.pull', 'archive.download']);
DROP INDEX security_findings_raised;
ALTER TABLE security_findings DROP COLUMN raised_at;
