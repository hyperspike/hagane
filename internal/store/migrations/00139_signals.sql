-- +goose Up
-- Security signals, slice 1 (docs/design/security-signals.md §2). The
-- signals themselves live in their own database (internal/signals); here
-- is what Hagane's database keeps about them:
--   - each enterprise's signal retention, at least 30 days, 90 by default;
--   - what the signal workers need, through worker-only functions: which
--     Hagane repo and enterprise a gitdb repo is, each enterprise's
--     retention and legal holds, and the hourly digest that anchors an
--     hour of signals in the audit chain (signals.anchored, §2.5).
-- The git access consumer resumes from gitdb_cursors (00044), as the push
-- consumer does.

ALTER TABLE enterprises ADD COLUMN signals_retention_days int NOT NULL DEFAULT 90
  CHECK (signals_retention_days BETWEEN 30 AND 3650);

-- +goose StatementBegin
-- The Hagane repo behind a gitdb repo id: none when Hagane has no live
-- repo for it.
CREATE FUNCTION hagane_signal_repo(gid bigint)
RETURNS TABLE (id uuid, enterprise_id uuid, org_id uuid)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT r.id, r.enterprise_id, r.org_id FROM repos r WHERE r.gitdb_id = gid AND r.deleted_at IS NULL;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The Hagane principal behind a gitdb principal (the one acted for, when
-- a service acted for someone), with its enterprise.
CREATE FUNCTION hagane_signal_principal(principal_gid bigint, acting_gid bigint)
RETURNS TABLE (id uuid, kind text, on_behalf_of uuid, enterprise_id uuid)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT p.id, p.kind, p.on_behalf_of, p.enterprise_id FROM principals p
  WHERE p.gitdb_id = CASE WHEN acting_gid <> 0 THEN acting_gid ELSE principal_gid END AND p.deleted_at IS NULL;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Every enterprise's signal retention, and whether a legal hold of any
-- scope is active in it (a hold keeps all of its signals).
CREATE FUNCTION hagane_signals_retention()
RETURNS TABLE (enterprise_id uuid, days int, held boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT e.id, e.signals_retention_days,
    EXISTS (SELECT 1 FROM legal_holds h WHERE h.enterprise_id = e.id AND h.released_at IS NULL)
  FROM enterprises e;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Anchors an hour of an enterprise's signals: an audit record by Hagane,
-- whose detail gives the hour, the row count per class and the digest.
CREATE FUNCTION hagane_signals_anchor(eid uuid, detail_ jsonb, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  IF NOT EXISTS (SELECT 1 FROM enterprises WHERE id = eid) THEN
    RETURN; -- signals of an enterprise since removed
  END IF;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
  VALUES (eid, now_at, 'signals.anchored', 'signals', 'hagane', 'bot', 'signals:' || (detail_->>'from'), detail_);
END $$;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION hagane_signals_anchor(uuid, jsonb, timestamptz);
DROP FUNCTION hagane_signals_retention();
DROP FUNCTION hagane_signal_principal(bigint, bigint);
DROP FUNCTION hagane_signal_repo(bigint);
ALTER TABLE enterprises DROP COLUMN signals_retention_days;
