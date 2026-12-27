-- +goose Up
-- Iterations of an org (docs/design/everyday.md, D10): a cadence, from a
-- start date in lengths of 1 to 8 weeks, numbered, made some ahead. A
-- project's iteration field may follow one, and then its iterations are
-- the cadence's: the same ids in every project that follows it, so the
-- org's projects share their sprints and time sums across them.

CREATE TABLE org_cadences (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id     uuid NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
  title      text NOT NULL CHECK (length(btrim(title)) BETWEEN 1 AND 100),
  start_date date NOT NULL,
  weeks      int NOT NULL CHECK (weeks BETWEEN 1 AND 8),
  ahead      int NOT NULL DEFAULT 3 CHECK (ahead BETWEEN 1 AND 12),
  created_at timestamptz NOT NULL,
  updated_at timestamptz NOT NULL,
  UNIQUE (org_id, title)
);
ALTER TABLE org_cadences ENABLE ROW LEVEL SECURITY;
CREATE POLICY org_cadences_read ON org_cadences FOR SELECT TO hagane_app USING (hagane_reads_org_planning(org_id));
CREATE POLICY org_cadences_write ON org_cadences FOR ALL TO hagane_app
  USING ('org.iterations.write' = ANY(hagane_request_planning_perms(org_id)))
  WITH CHECK ('org.iterations.write' = ANY(hagane_request_planning_perms(org_id)));
GRANT SELECT, INSERT, UPDATE, DELETE ON org_cadences TO hagane_app;

ALTER TABLE project_fields ADD COLUMN cadence_id uuid REFERENCES org_cadences(id) ON DELETE SET NULL;
CREATE INDEX project_fields_cadence ON project_fields (cadence_id) WHERE cadence_id IS NOT NULL;

-- +goose StatementBegin
-- An iteration's id: the same for a cadence's nth wherever it shows.
CREATE FUNCTION hagane_cadence_iteration_id(cid uuid, n int) RETURNS uuid
LANGUAGE sql IMMUTABLE AS $$
  SELECT md5('cadence:' || cid::text || ':' || n::text)::uuid
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- A cadence's iterations as project_fields.iteration keeps them: through
-- the current one and its ahead, the last 100.
CREATE FUNCTION hagane_cadence_config(c org_cadences, today date) RETURNS jsonb
LANGUAGE sql STABLE AS $$
  WITH cur AS (
    SELECT CASE WHEN today < c.start_date THEN 0 ELSE (today - c.start_date) / (c.weeks * 7) + 1 END AS k
  )
  SELECT jsonb_build_object('duration', c.weeks * 7, 'start_date', to_char(c.start_date, 'YYYY-MM-DD'), 'cadence', c.id,
    'iterations', coalesce((SELECT jsonb_agg(jsonb_build_object(
        'id', hagane_cadence_iteration_id(c.id, n),
        'title', c.title || ' ' || n,
        'start_date', to_char(c.start_date + (n - 1) * c.weeks * 7, 'YYYY-MM-DD'),
        'duration', c.weeks * 7) ORDER BY n)
      FROM cur, generate_series(greatest(1, cur.k + c.ahead - 99), cur.k + c.ahead) n), '[]'::jsonb))
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- A field that takes a cadence: an iteration field of a project of the
-- cadence's org. The server then gives it the cadence's iterations
-- (hagane_cadence_sync), as of its today.
CREATE FUNCTION hagane_project_field_cadence() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c org_cadences;
BEGIN
  IF NEW.cadence_id IS NULL THEN
    RETURN NEW;
  END IF;
  SELECT * INTO c FROM org_cadences WHERE id = NEW.cadence_id;
  IF NEW.kind <> 'iteration' OR NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = NEW.project_id AND p.org_id = c.org_id) THEN
    RAISE EXCEPTION 'an iteration field of a project of the cadence''s owner follows it' USING ERRCODE = 'check_violation',
      CONSTRAINT = 'project_fields_cadence';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_project_field_cadence() FROM PUBLIC;
CREATE TRIGGER project_fields_cadence BEFORE INSERT OR UPDATE OF cadence_id ON project_fields FOR EACH ROW
  EXECUTE FUNCTION hagane_project_field_cadence();

-- +goose StatementBegin
-- The fields that follow a cadence take its iterations again: when one
-- follows it, when it changes, and each hour (hagane_cadences_advance),
-- as new ones come due. today is the server's, as every time it passes.
-- An iteration that falls out of the last 100 takes its values with it.
CREATE FUNCTION hagane_cadence_sync(cid uuid, today date) RETURNS int
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c org_cadences; cfg jsonb; changed int;
BEGIN
  SELECT * INTO c FROM org_cadences WHERE id = cid;
  IF NOT FOUND THEN
    RETURN 0;
  END IF;
  cfg := hagane_cadence_config(c, today);
  UPDATE project_fields SET iteration = cfg, updated_at = now()
  WHERE cadence_id = cid AND iteration IS DISTINCT FROM cfg;
  GET DIAGNOSTICS changed = ROW_COUNT;
  RETURN changed;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_cadence_sync(uuid, date) FROM PUBLIC;

GRANT EXECUTE ON FUNCTION hagane_cadence_sync(uuid, date) TO hagane_app;

-- +goose StatementBegin
-- Run hourly by the server: the fields of every cadence, brought up to
-- today.
CREATE FUNCTION hagane_cadences_advance(today date) RETURNS int
LANGUAGE sql SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(sum(hagane_cadence_sync(c.id, today)), 0)::int FROM org_cadences c
  WHERE EXISTS (SELECT 1 FROM project_fields f WHERE f.cadence_id = c.id)
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_cadences_advance(date) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_cadences_advance(date) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_cadences_advance(date);
DROP FUNCTION hagane_cadence_sync(uuid, date);
DROP TRIGGER project_fields_cadence ON project_fields;
DROP FUNCTION hagane_project_field_cadence();
DROP FUNCTION hagane_cadence_config(org_cadences, date);
DROP FUNCTION hagane_cadence_iteration_id(uuid, int);
ALTER TABLE project_fields DROP COLUMN cadence_id;
DROP TABLE org_cadences;
