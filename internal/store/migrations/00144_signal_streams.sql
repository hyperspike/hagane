-- +goose Up
-- Security signals in audit streams (docs/design/security-signals.md §2.6).
-- A stream carries classes: 'audit' (the audit log, as before) and any of
-- the signal classes. Signals live in their own database (00139), so a
-- stream's place in them is kept here: the last signal delivered, by when
-- it was recorded and its id. A stream without 'audit' still moves its
-- delivered_seq along the chain (the worker does that without sending),
-- so audit retention never waits on it.

ALTER TABLE audit_streams
  ADD COLUMN classes text[] NOT NULL DEFAULT '{audit}'
    CHECK (cardinality(classes) > 0
      AND classes <@ ARRAY['audit', 'git.access', 'git.refused', 'lfs.download', 'registry.pull', 'archive.download']),
  ADD COLUMN signals_at timestamptz,
  ADD COLUMN signals_id bigint NOT NULL DEFAULT 0;

DROP FUNCTION hagane_audit_pending_streams();

-- +goose StatementBegin
-- The enabled streams with something to deliver: audit records past
-- delivered_seq, or signal classes to read.
CREATE FUNCTION hagane_audit_pending_streams()
RETURNS TABLE (id uuid, enterprise_id uuid, slug text, kind text, url text, secret text, delivered_seq bigint,
  classes text[], signals_at timestamptz, signals_id bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.enterprise_id, e.slug, s.kind, s.url, s.secret, s.delivered_seq, s.classes, coalesce(s.signals_at, now()),
    s.signals_id
  FROM audit_streams s JOIN enterprises e ON e.id = s.enterprise_id
  WHERE hagane_current_principal() IS NULL AND s.enabled AND s.deleted_at IS NULL
    AND (EXISTS (SELECT 1 FROM audit_log a WHERE a.enterprise_id = s.enterprise_id AND a.seq > s.delivered_seq)
      OR s.classes <> '{audit}')
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Records a delivery of signals: through (at, sid) on success (err ''),
-- or the error.
CREATE FUNCTION hagane_audit_stream_signals_result(stream uuid, at_ timestamptz, sid bigint, err text, now_ timestamptz)
RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN;
  END IF;
  IF err = '' THEN
    UPDATE audit_streams SET signals_at = at_, signals_id = sid, last_error = '', last_attempt_at = now_,
      last_success_at = now_
    WHERE id = stream AND (signals_at IS NULL OR (signals_at, signals_id) < (at_, sid));
  ELSE
    UPDATE audit_streams SET last_error = left(err, 1000), last_attempt_at = now_ WHERE id = stream;
  END IF;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Names for the ids a batch of signals holds, for a stream: logins of
-- principals, orgs' logins, repos' full names. kind is principal, org or
-- repo.
CREATE FUNCTION hagane_signal_names(principals_ uuid[], orgs_ uuid[], repos_ uuid[])
RETURNS TABLE (kind text, id uuid, name text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN;
  END IF;
  RETURN QUERY
    SELECT 'principal'::text, p.id, p.login::text FROM principals p WHERE p.id = ANY(principals_)
    UNION ALL
    SELECT 'org'::text, o.id, o.login::text FROM orgs o WHERE o.id = ANY(orgs_)
    UNION ALL
    SELECT 'repo'::text, r.id, (o.login || '/' || r.name)::text FROM repos r JOIN orgs o ON o.id = r.org_id
    WHERE r.id = ANY(repos_);
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_audit_pending_streams() FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_audit_stream_signals_result(uuid, timestamptz, bigint, text, timestamptz) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_signal_names(uuid[], uuid[], uuid[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_audit_pending_streams() TO hagane_app;
GRANT EXECUTE ON FUNCTION hagane_audit_stream_signals_result(uuid, timestamptz, bigint, text, timestamptz) TO hagane_app;
GRANT EXECUTE ON FUNCTION hagane_signal_names(uuid[], uuid[], uuid[]) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_signal_names(uuid[], uuid[], uuid[]);
DROP FUNCTION hagane_audit_stream_signals_result(uuid, timestamptz, bigint, text, timestamptz);
DROP FUNCTION hagane_audit_pending_streams();
-- +goose StatementBegin
CREATE FUNCTION hagane_audit_pending_streams()
RETURNS TABLE (id uuid, enterprise_id uuid, slug text, kind text, url text, secret text, delivered_seq bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.enterprise_id, e.slug, s.kind, s.url, s.secret, s.delivered_seq
  FROM audit_streams s JOIN enterprises e ON e.id = s.enterprise_id
  WHERE hagane_current_principal() IS NULL AND s.enabled AND s.deleted_at IS NULL
    AND EXISTS (SELECT 1 FROM audit_log a WHERE a.enterprise_id = s.enterprise_id AND a.seq > s.delivered_seq)
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_audit_pending_streams() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_audit_pending_streams() TO hagane_app;
ALTER TABLE audit_streams DROP COLUMN signals_id, DROP COLUMN signals_at, DROP COLUMN classes;
