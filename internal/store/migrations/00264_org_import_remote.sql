-- +goose Up
-- An export brought in from where it is (docs/design/org-export.md, E3):
-- another Hagane's API, with a token there, or the bucket its parts are
-- in, with credentials for it. The worker fetches the parts into this
-- Hagane's storage, as if uploaded, then imports them. The token or secret
-- key is sealed, and forgotten when the import ends.

CREATE TABLE org_import_sources (
  import_id   uuid PRIMARY KEY REFERENCES org_imports ON DELETE CASCADE,
  kind        text NOT NULL CHECK (kind IN ('hagane', 'bucket')),
  -- hagane: the other Hagane's address; bucket: s3://bucket/prefix, the
  -- export's own folder.
  url         text NOT NULL CHECK (length(url) BETWEEN 1 AND 2048),
  -- hagane: the org there, and its export's id.
  org         text NOT NULL DEFAULT '' CHECK (length(org) <= 255),
  export_id   text NOT NULL DEFAULT '' CHECK (length(export_id) <= 64),
  -- bucket: where S3 is, if not AWS, and how to reach it.
  endpoint    text NOT NULL DEFAULT '' CHECK (length(endpoint) <= 2048),
  region      text NOT NULL DEFAULT '' CHECK (length(region) <= 64),
  path_style  boolean NOT NULL DEFAULT false,
  access_key  text NOT NULL DEFAULT '' CHECK (length(access_key) <= 256),
  -- The token, or the secret key: sealed, with AAD
  -- org_import_sources.secret:<import_id>. '' once the import ends.
  secret      text NOT NULL DEFAULT '' CHECK (length(secret) <= 16384),
  -- The parts as the source listed them: [{n, ref, size, sha256}], ref
  -- the object's key under url for a bucket; sha256 '' where unknown (the
  -- manifest checks every file anyway).
  parts       jsonb NOT NULL
);
ALTER TABLE org_import_sources ENABLE ROW LEVEL SECURITY;

-- +goose StatementBegin
CREATE FUNCTION hagane_org_import_create_from(iid uuid, oid uuid, kind_ text, url_ text, org_ text, export_ text, endpoint_ text,
  region_ text, path_style_ boolean, access_key_ text, secret_ text, parts_ jsonb, now_at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE o orgs; id_ uuid; n int := jsonb_array_length(parts_);
BEGIN
  IF NOT hagane_export_may(oid) THEN
    RAISE EXCEPTION 'not allowed' USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT * INTO o FROM orgs WHERE id = oid AND deleted_at IS NULL;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such org' USING ERRCODE = 'no_data_found';
  END IF;
  IF EXISTS (SELECT 1 FROM repos WHERE org_id = oid AND deleted_at IS NULL) THEN
    RAISE EXCEPTION 'the org has repositories already' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  -- Its people are never this enterprise's by login: same stays false.
  INSERT INTO org_imports (id, enterprise_id, org_id, requested_by, state, parts, created_at, not_before)
  VALUES (iid, o.enterprise_id, oid, hagane_current_principal(), 'queued', n, now_at, now_at)
  ON CONFLICT (org_id) WHERE state IN ('uploading', 'queued', 'running') DO NOTHING
  RETURNING id INTO id_;
  IF id_ IS NOT NULL THEN
    INSERT INTO org_import_sources (import_id, kind, url, org, export_id, endpoint, region, path_style, access_key, secret, parts)
    VALUES (id_, kind_, url_, org_, export_, endpoint_, region_, path_style_, access_key_, secret_, parts_);
  END IF;
  RETURN id_;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_org_import_create_from(uuid, uuid, text, text, text, text, text, text, boolean, text, text, jsonb, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_create_from(uuid, uuid, text, text, text, text, text, text, boolean, text, text, jsonb, timestamptz) TO hagane_app;

-- Where an org's imports came from, for the API: never the credentials.
-- +goose StatementBegin
CREATE FUNCTION hagane_org_import_origins(oid uuid) RETURNS TABLE (import_id uuid, kind text, url text, org text, export_id text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_export_may(oid) THEN RETURN; END IF;
  RETURN QUERY SELECT s.import_id, s.kind, s.url, s.org, s.export_id
  FROM org_import_sources s JOIN org_imports i ON i.id = s.import_id WHERE i.org_id = oid;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_org_import_origins(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_origins(uuid) TO hagane_app;

-- The worker's: the source, credentials and all.
-- +goose StatementBegin
CREATE FUNCTION hagane_org_import_source(iid uuid) RETURNS TABLE (kind text, url text, org text, export_id text, endpoint text,
  region text, path_style boolean, access_key text, secret text, parts jsonb)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT s.kind, s.url, s.org, s.export_id, s.endpoint, s.region, s.path_style, s.access_key, s.secret, s.parts
  FROM org_import_sources s WHERE s.import_id = iid;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_org_import_source(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_source(uuid) TO hagane_app;

-- A part fetched, by the worker holding the lease.
-- +goose StatementBegin
CREATE FUNCTION hagane_org_import_fetched(iid uuid, held uuid, n_ int, key_ text, size_ bigint, sum_ text, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  PERFORM 1 FROM org_imports WHERE id = iid AND lease = held AND state = 'running' AND n_ BETWEEN 1 AND parts;
  IF NOT FOUND THEN RETURN false; END IF;
  INSERT INTO org_import_parts (import_id, n, key, size, sha256, created_at) VALUES (iid, n_, key_, size_, sum_, now_at)
  ON CONFLICT (import_id, n) DO NOTHING;
  RETURN FOUND;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_org_import_fetched(uuid, uuid, int, text, bigint, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_fetched(uuid, uuid, int, text, bigint, text, timestamptz) TO hagane_app;

-- An import that has ended needs no credentials: they're forgotten, however
-- it ended.
-- +goose StatementBegin
CREATE FUNCTION hagane_org_import_forget() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  UPDATE org_import_sources SET secret = '', access_key = '' WHERE import_id = NEW.id AND (secret <> '' OR access_key <> '');
  RETURN NULL;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_org_import_forget() FROM PUBLIC;
CREATE TRIGGER org_imports_forget AFTER UPDATE OF state ON org_imports
  FOR EACH ROW WHEN (NEW.state IN ('finished', 'failed')) EXECUTE FUNCTION hagane_org_import_forget();

-- +goose Down
DROP TRIGGER org_imports_forget ON org_imports;
DROP FUNCTION hagane_org_import_forget();
DROP FUNCTION hagane_org_import_fetched(uuid, uuid, int, text, bigint, text, timestamptz);
DROP FUNCTION hagane_org_import_source(uuid);
DROP FUNCTION hagane_org_import_origins(uuid);
DROP FUNCTION hagane_org_import_create_from(uuid, uuid, text, text, text, text, text, text, boolean, text, text, jsonb, timestamptz);
DROP TABLE org_import_sources;
