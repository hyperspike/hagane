-- +goose Up
-- Restore (docs/design/backup-restore.md §6; #11 slice 2): save-tail reads
-- the damaged database's signals after the cut, and reconcile writes back
-- those the restored one lacks, with their ids, so the signals that
-- describe what happened after the point aren't lost. Only the signals
-- worker's connection (hagane.signals_worker), never a request's.

-- +goose StatementBegin
CREATE FUNCTION signals_restore_tail(since timestamptz) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF current_setting('hagane.signals_worker', true) IS DISTINCT FROM 'on' THEN
    RAISE EXCEPTION 'the signals worker''s' USING ERRCODE = 'insufficient_privilege';
  END IF;
  RETURN QUERY SELECT to_jsonb(s) FROM signals s WHERE s.recorded_at >= since ORDER BY s.id;
END $$;
-- +goose StatementEnd

-- Writes back the rows (a JSON array of signals_restore_tail's) whose ids
-- this database doesn't have, and moves the id sequence past them.
-- Returns how many it wrote.
-- +goose StatementBegin
CREATE FUNCTION signals_restore_insert(rows_ jsonb) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n bigint; top bigint; seq text := pg_get_serial_sequence('signals', 'id'); cur bigint;
BEGIN
  IF current_setting('hagane.signals_worker', true) IS DISTINCT FROM 'on' THEN
    RAISE EXCEPTION 'the signals worker''s' USING ERRCODE = 'insufficient_privilege';
  END IF;
  INSERT INTO signals OVERRIDING SYSTEM VALUE
  SELECT r.* FROM jsonb_populate_recordset(NULL::signals, rows_) r
  WHERE NOT EXISTS (SELECT 1 FROM signals s WHERE s.id = r.id);
  GET DIAGNOSTICS n = ROW_COUNT;
  SELECT max(id) INTO top FROM signals;
  IF top IS NOT NULL THEN
    SELECT coalesce(q.last_value, 0) INTO cur FROM pg_sequences q
      WHERE format('%I.%I', q.schemaname, q.sequencename)::regclass = seq::regclass;
    IF top > coalesce(cur, 0) THEN
      PERFORM setval(seq, top);
    END IF;
  END IF;
  RETURN n;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION signals_restore_tail(timestamptz) FROM PUBLIC;
REVOKE ALL ON FUNCTION signals_restore_insert(jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION signals_restore_tail(timestamptz) TO hagane_app;
GRANT EXECUTE ON FUNCTION signals_restore_insert(jsonb) TO hagane_app;

-- +goose Down
DROP FUNCTION signals_restore_insert(jsonb);
DROP FUNCTION signals_restore_tail(timestamptz);
