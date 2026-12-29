-- +goose Up
-- Evidence, A3 (docs/design/evidence.md decision 14): versions signed with
-- the attestations key (00331), as a DSSE envelope over an in-toto v1
-- statement in a Sigstore bundle, kept in evidence_versions.signature. A
-- version written by a job, an agent task or an agent is signed always; a
-- person's when they ask. The write never waits on it: the server signs
-- once the write has committed, and the attestations worker tries again
-- after a failure (sign_tries, sign_error), a minute, then two, up to an
-- hour between tries.

-- When the version is next due to be signed; null when it isn't to be, or
-- is signed.
ALTER TABLE evidence_versions ADD COLUMN sign_next_at timestamptz;
ALTER TABLE evidence_versions ADD COLUMN signed_at timestamptz;
ALTER TABLE evidence_versions ADD CONSTRAINT evidence_versions_sign_error CHECK (char_length(sign_error) <= 2048);
CREATE INDEX evidence_versions_sign_due ON evidence_versions (sign_next_at) WHERE sign_next_at IS NOT NULL AND signature IS NULL;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_evidence_provenance() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal();
BEGIN
  NEW.signature := NULL;
  NEW.sign_tries := 0;
  NEW.sign_error := NULL;
  NEW.signed_at := NULL;
  IF me IS NULL THEN
    NEW.sign_next_at := NULL; -- an import's come signed or not, as they were
    RETURN NEW;
  END IF;
  NEW.writer_id := me;
  SELECT t.job_id, j.name INTO NEW.job_id, NEW.job_name FROM credentials c JOIN job_tasks t ON t.id = c.task_id
    JOIN workflow_jobs j ON j.id = t.job_id WHERE c.id = hagane_current_credential();
  NEW.run_id := hagane_caller_run();
  NEW.run_number := (SELECT w.number FROM workflow_runs w WHERE w.id = NEW.run_id);
  SELECT a.id, a.number INTO NEW.agent_task_id, NEW.agent_task_number FROM agent_tasks a
  WHERE a.credential_id = hagane_current_credential();
  NEW.by_agent := hagane_agent_caller();
  -- Signed (A3) when the writer asked (sign_next_at set), and always for a
  -- job's, an agent task's or an agent's version: due at once.
  NEW.sign_next_at := CASE WHEN NEW.sign_next_at IS NOT NULL OR NEW.job_id IS NOT NULL OR NEW.run_id IS NOT NULL
    OR NEW.agent_task_id IS NOT NULL OR NEW.by_agent THEN NEW.created_at END;
  RETURN NEW;
END $$;
-- +goose StatementEnd

-- What a signature says of a principal.
-- +goose StatementBegin
CREATE FUNCTION hagane_evidence_who(p uuid) RETURNS jsonb
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT jsonb_build_object('id', x.id, 'login', x.login, 'kind', x.kind) FROM principals x WHERE x.id = p
$$;
-- +goose StatementEnd

-- Versions to sign, claimed for five minutes: those due, or the one vid.
-- Each with its subject (the body's SHA-256, or a link's URL's) and the
-- predicate's facts, from Hagane's records as they are now: a repo renamed
-- since is named as it is, by id too.
-- +goose StatementBegin
CREATE FUNCTION hagane_evidence_sign_claim(vid uuid, lim int, now_at timestamptz)
RETURNS TABLE (id uuid, repo_id uuid, tries int, digest text, facts jsonb)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  WITH due AS (
    SELECT v.id FROM evidence_versions v
    WHERE v.signature IS NULL AND v.sign_next_at IS NOT NULL AND (CASE WHEN vid IS NOT NULL THEN v.id = vid ELSE v.sign_next_at <= now_at END)
    ORDER BY v.sign_next_at, v.id LIMIT lim FOR UPDATE SKIP LOCKED),
  claimed AS (
    UPDATE evidence_versions v SET sign_next_at = now_at + interval '5 minutes' FROM due WHERE v.id = due.id RETURNING v.*)
  SELECT c.id, c.repo_id, c.sign_tries,
    'sha256:' || coalesce(b.sha256, encode(sha256(convert_to(c.url, 'UTF8')), 'hex')),
    jsonb_strip_nulls(jsonb_build_object(
      'repository', jsonb_build_object('id', r.id, 'owner', coalesce(o.login, ''), 'name', r.name),
      'issue', jsonb_build_object('id', i.id, 'number', i.number, 'kind', i.kind),
      'artifact', jsonb_build_object('id', e.id, 'number', e.number, 'name', e.name, 'type', e.type),
      'version', jsonb_build_object('id', c.id, 'number', c.version, 'created_at', c.created_at, 'restored_from', c.restored_from,
        'size', coalesce(b.size, 0), 'url', c.url),
      'commit', c.commit_sha,
      'writer', hagane_evidence_who(c.writer_id),
      'on_behalf_of', hagane_evidence_who(c.on_behalf_of),
      'run', CASE WHEN c.run_id IS NOT NULL OR c.run_number IS NOT NULL THEN
        jsonb_build_object('id', c.run_id, 'number', coalesce(w.number, c.run_number), 'workflow', w.workflow) END,
      'job', CASE WHEN c.job_id IS NOT NULL OR c.job_name IS NOT NULL THEN jsonb_build_object('id', c.job_id, 'name', c.job_name) END,
      'agent_task', CASE WHEN c.agent_task_id IS NOT NULL OR c.agent_task_number IS NOT NULL THEN
        jsonb_build_object('id', c.agent_task_id, 'number', c.agent_task_number) END,
      'by_agent', c.by_agent))
  FROM claimed c JOIN evidence e ON e.id = c.artifact_id JOIN issues i ON i.id = c.issue_id JOIN repos r ON r.id = c.repo_id
  LEFT JOIN orgs o ON o.id = r.org_id
  LEFT JOIN evidence_bodies b ON b.id = c.body_id
  LEFT JOIN workflow_runs w ON w.id = c.run_id
  ORDER BY c.id;
END $$;
-- +goose StatementEnd

-- Signed: the bundle, audited by Hagane (system) with the key and how many
-- tries failed first. Never a second time.
-- +goose StatementBegin
CREATE FUNCTION hagane_evidence_signed(vid uuid, bundle_ bytea, key text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE v evidence_versions;
BEGIN
  PERFORM hagane_worker_only();
  UPDATE evidence_versions x SET signature = bundle_, signed_at = now_at, sign_next_at = NULL, sign_error = NULL
  WHERE x.id = vid AND x.signature IS NULL RETURNING x.* INTO v;
  IF v.id IS NULL THEN
    RETURN;
  END IF;
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_login, actor_kind, resource, detail)
  SELECT r.enterprise_id, r.org_id, now_at, 'evidence.signed', 'signing', 'hagane', 'system',
    CASE i.kind WHEN 'pull' THEN 'pull:' ELSE 'issue:' END || i.id,
    jsonb_build_object('repo_id', r.id, 'number', i.number, 'evidence_number', e.number, 'version', v.version, 'key_id', key,
      'tries', v.sign_tries)
  FROM repos r, issues i, evidence e WHERE r.id = v.repo_id AND i.id = v.issue_id AND e.id = v.artifact_id;
END $$;
-- +goose StatementEnd

-- Not signed this time: tried again after a minute, then two, up to an hour.
-- +goose StatementBegin
CREATE FUNCTION hagane_evidence_sign_failed(vid uuid, why text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE evidence_versions x SET sign_tries = x.sign_tries + 1, sign_error = left(why, 2048),
    sign_next_at = now_at + least(interval '1 hour', interval '1 minute' * power(2, least(x.sign_tries, 10)))
  WHERE x.id = vid AND x.signature IS NULL AND x.sign_next_at IS NOT NULL;
END $$;
-- +goose StatementEnd

-- 00710's, with when each version was signed, and a signature's base64 on
-- one line (encode breaks it every 76 characters).
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_evidence(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('issue', i.number, 'number', e.number, 'name', e.name, 'type', e.type,
      'description', nullif(e.description, ''), 'creator', hagane_export_who(e.creator_id), 'on_behalf_of', hagane_export_who(e.on_behalf_of),
      'created_at', e.created_at, 'updated_at', e.updated_at, 'latest_version', e.latest_version,
      'versions', (SELECT coalesce(jsonb_agg(jsonb_strip_nulls(jsonb_build_object('version', v.version, 'body', b.content, 'url', v.url,
          'commit_sha', v.commit_sha, 'restored_from', v.restored_from, 'writer', hagane_export_who(v.writer_id),
          'on_behalf_of', hagane_export_who(v.on_behalf_of), 'run', v.run_number, 'job', v.job_name, 'agent_task', v.agent_task_number,
          'by_agent', CASE WHEN v.by_agent THEN true END, 'signature', translate(encode(v.signature, 'base64'), E'\n', ''), 'signed_at', v.signed_at, 'created_at', v.created_at,
          'attachments', (SELECT jsonb_agg(l.attachment_id ORDER BY l.attachment_id) FROM attachment_links l WHERE l.evidence_version_id = v.id)))
          ORDER BY v.version), '[]'::jsonb)
        FROM evidence_versions v LEFT JOIN evidence_bodies b ON b.id = v.body_id WHERE v.artifact_id = e.id)))
  FROM evidence e JOIN issues i ON i.id = e.issue_id
  WHERE e.repo_id = rid AND e.deleted_at IS NULL AND i.deleted_at IS NULL
  ORDER BY i.number, e.number;
END $$;
-- +goose StatementEnd

-- 00710's, with when a signature was made.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_org_import_evidence(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x jsonb; v jsonb; s uuid; aid uuid; bid uuid; vid uuid; body text; sum_ text;
BEGIN
  PERFORM hagane_worker_only();
  FOR x IN SELECT t.v FROM jsonb_array_elements(hagane_org_import_arr(recs)) WITH ORDINALITY AS t(v, o) ORDER BY t.o LOOP
    s := hagane_org_import_issue(rid, (x->>'issue')::bigint);
    CONTINUE WHEN s IS NULL OR EXISTS (SELECT 1 FROM evidence e WHERE e.issue_id = s AND e.number = (x->>'number')::int);
    INSERT INTO evidence (repo_id, issue_id, number, name, type, description, creator_id, on_behalf_of, created_at, updated_at, latest_version)
    VALUES (rid, s, (x->>'number')::int, x->>'name', x->>'type', coalesce(x->>'description', ''), hagane_org_import_who(iid, x->>'creator'),
      hagane_org_import_who(iid, x->>'on_behalf_of'), (x->>'created_at')::timestamptz,
      coalesce((x->>'updated_at')::timestamptz, (x->>'created_at')::timestamptz), coalesce((x->>'latest_version')::int, 0))
    RETURNING id INTO aid;
    FOR v IN SELECT y FROM jsonb_array_elements(hagane_org_import_arr(x->'versions')) y LOOP
      bid := NULL;
      body := v->>'body';
      IF body IS NOT NULL THEN
        sum_ := encode(sha256(convert_to(body, 'UTF8')), 'hex');
        INSERT INTO evidence_bodies (artifact_id, repo_id, issue_id, sha256, size, content)
        VALUES (aid, rid, s, sum_, octet_length(body), body) ON CONFLICT (artifact_id, sha256) DO NOTHING;
        SELECT b.id INTO bid FROM evidence_bodies b WHERE b.artifact_id = aid AND b.sha256 = sum_;
      END IF;
      INSERT INTO evidence_versions (artifact_id, repo_id, issue_id, version, body_id, url, commit_sha, restored_from, writer_id, on_behalf_of,
        run_number, job_name, agent_task_number, by_agent, created_at)
      VALUES (aid, rid, s, (v->>'version')::int, bid, CASE WHEN bid IS NULL THEN coalesce(v->>'url', '') END, v->>'commit_sha',
        (v->>'restored_from')::int, hagane_org_import_who(iid, v->>'writer'), hagane_org_import_who(iid, v->>'on_behalf_of'),
        (v->>'run')::bigint, v->>'job', (v->>'agent_task')::bigint, coalesce((v->>'by_agent')::boolean, false), (v->>'created_at')::timestamptz)
      RETURNING id INTO vid;
      -- A signature comes as it was, signed by the exporting Hagane's key;
      -- what is unsigned isn't signed here, as this Hagane didn't see it
      -- written (00712).
      UPDATE evidence_versions SET signature = decode(v->>'signature', 'base64'),
        signed_at = coalesce((v->>'signed_at')::timestamptz, (v->>'created_at')::timestamptz)
      WHERE id = vid AND v ? 'signature';
      INSERT INTO attachment_links (attachment_id, issue_id, evidence_version_id)
      SELECT a, s, vid FROM jsonb_array_elements_text(hagane_org_import_arr(v->'attachments')) t,
        hagane_org_import_id(iid, 'attachment', t) a WHERE a IS NOT NULL
      ON CONFLICT DO NOTHING;
    END LOOP;
  END LOOP;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_evidence_who(uuid), hagane_evidence_sign_claim(uuid, int, timestamptz),
  hagane_evidence_signed(uuid, bytea, text, timestamptz), hagane_evidence_sign_failed(uuid, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_evidence_sign_claim(uuid, int, timestamptz), hagane_evidence_signed(uuid, bytea, text, timestamptz),
  hagane_evidence_sign_failed(uuid, text, timestamptz) TO hagane_app;

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_org_import_evidence(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x jsonb; v jsonb; s uuid; aid uuid; bid uuid; vid uuid; body text; sum_ text;
BEGIN
  PERFORM hagane_worker_only();
  FOR x IN SELECT t.v FROM jsonb_array_elements(hagane_org_import_arr(recs)) WITH ORDINALITY AS t(v, o) ORDER BY t.o LOOP
    s := hagane_org_import_issue(rid, (x->>'issue')::bigint);
    CONTINUE WHEN s IS NULL OR EXISTS (SELECT 1 FROM evidence e WHERE e.issue_id = s AND e.number = (x->>'number')::int);
    INSERT INTO evidence (repo_id, issue_id, number, name, type, description, creator_id, on_behalf_of, created_at, updated_at, latest_version)
    VALUES (rid, s, (x->>'number')::int, x->>'name', x->>'type', coalesce(x->>'description', ''), hagane_org_import_who(iid, x->>'creator'),
      hagane_org_import_who(iid, x->>'on_behalf_of'), (x->>'created_at')::timestamptz,
      coalesce((x->>'updated_at')::timestamptz, (x->>'created_at')::timestamptz), coalesce((x->>'latest_version')::int, 0))
    RETURNING id INTO aid;
    FOR v IN SELECT y FROM jsonb_array_elements(hagane_org_import_arr(x->'versions')) y LOOP
      bid := NULL;
      body := v->>'body';
      IF body IS NOT NULL THEN
        sum_ := encode(sha256(convert_to(body, 'UTF8')), 'hex');
        INSERT INTO evidence_bodies (artifact_id, repo_id, issue_id, sha256, size, content)
        VALUES (aid, rid, s, sum_, octet_length(body), body) ON CONFLICT (artifact_id, sha256) DO NOTHING;
        SELECT b.id INTO bid FROM evidence_bodies b WHERE b.artifact_id = aid AND b.sha256 = sum_;
      END IF;
      INSERT INTO evidence_versions (artifact_id, repo_id, issue_id, version, body_id, url, commit_sha, restored_from, writer_id, on_behalf_of,
        run_number, job_name, agent_task_number, by_agent, created_at)
      VALUES (aid, rid, s, (v->>'version')::int, bid, CASE WHEN bid IS NULL THEN coalesce(v->>'url', '') END, v->>'commit_sha',
        (v->>'restored_from')::int, hagane_org_import_who(iid, v->>'writer'), hagane_org_import_who(iid, v->>'on_behalf_of'),
        (v->>'run')::bigint, v->>'job', (v->>'agent_task')::bigint, coalesce((v->>'by_agent')::boolean, false), (v->>'created_at')::timestamptz)
      RETURNING id INTO vid;
      -- A3 checks a signature against what it signed; it comes as it was.
      UPDATE evidence_versions SET signature = decode(v->>'signature', 'base64') WHERE id = vid AND v ? 'signature';
      INSERT INTO attachment_links (attachment_id, issue_id, evidence_version_id)
      SELECT a, s, vid FROM jsonb_array_elements_text(hagane_org_import_arr(v->'attachments')) t,
        hagane_org_import_id(iid, 'attachment', t) a WHERE a IS NOT NULL
      ON CONFLICT DO NOTHING;
    END LOOP;
  END LOOP;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_evidence(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('issue', i.number, 'number', e.number, 'name', e.name, 'type', e.type,
      'description', nullif(e.description, ''), 'creator', hagane_export_who(e.creator_id), 'on_behalf_of', hagane_export_who(e.on_behalf_of),
      'created_at', e.created_at, 'updated_at', e.updated_at, 'latest_version', e.latest_version,
      'versions', (SELECT coalesce(jsonb_agg(jsonb_strip_nulls(jsonb_build_object('version', v.version, 'body', b.content, 'url', v.url,
          'commit_sha', v.commit_sha, 'restored_from', v.restored_from, 'writer', hagane_export_who(v.writer_id),
          'on_behalf_of', hagane_export_who(v.on_behalf_of), 'run', v.run_number, 'job', v.job_name, 'agent_task', v.agent_task_number,
          'by_agent', CASE WHEN v.by_agent THEN true END, 'signature', encode(v.signature, 'base64'), 'created_at', v.created_at,
          'attachments', (SELECT jsonb_agg(l.attachment_id ORDER BY l.attachment_id) FROM attachment_links l WHERE l.evidence_version_id = v.id)))
          ORDER BY v.version), '[]'::jsonb)
        FROM evidence_versions v LEFT JOIN evidence_bodies b ON b.id = v.body_id WHERE v.artifact_id = e.id)))
  FROM evidence e JOIN issues i ON i.id = e.issue_id
  WHERE e.repo_id = rid AND e.deleted_at IS NULL AND i.deleted_at IS NULL
  ORDER BY i.number, e.number;
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_evidence_sign_failed(uuid, text, timestamptz);
DROP FUNCTION hagane_evidence_signed(uuid, bytea, text, timestamptz);
DROP FUNCTION hagane_evidence_sign_claim(uuid, int, timestamptz);
DROP FUNCTION hagane_evidence_who(uuid);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_evidence_provenance() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal();
BEGIN
  NEW.signature := NULL;
  NEW.sign_tries := 0;
  NEW.sign_error := NULL;
  IF me IS NULL THEN
    RETURN NEW;
  END IF;
  NEW.writer_id := me;
  SELECT t.job_id, j.name INTO NEW.job_id, NEW.job_name FROM credentials c JOIN job_tasks t ON t.id = c.task_id
    JOIN workflow_jobs j ON j.id = t.job_id WHERE c.id = hagane_current_credential();
  NEW.run_id := hagane_caller_run();
  NEW.run_number := (SELECT w.number FROM workflow_runs w WHERE w.id = NEW.run_id);
  SELECT a.id, a.number INTO NEW.agent_task_id, NEW.agent_task_number FROM agent_tasks a
  WHERE a.credential_id = hagane_current_credential();
  NEW.by_agent := hagane_agent_caller();
  RETURN NEW;
END $$;
-- +goose StatementEnd
DROP INDEX evidence_versions_sign_due;
ALTER TABLE evidence_versions DROP CONSTRAINT evidence_versions_sign_error;
ALTER TABLE evidence_versions DROP COLUMN signed_at;
ALTER TABLE evidence_versions DROP COLUMN sign_next_at;
