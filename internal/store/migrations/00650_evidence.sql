-- +goose Up
-- Evidence, A1 (docs/design/evidence.md): artifacts on issues and pull
-- requests, GitHub's issue and pull request artifacts by another name. A
-- piece of evidence belongs to an issue (a pull request is one, 00620), has
-- a number on it and a name unique on it, and a version for every change.
-- Versions are never edited. Who wrote one, and from which job, run or
-- agent task, is taken from the request's credential by a trigger, never
-- from what the request says. Bodies are kept once per piece of evidence
-- and count towards the org's storage under attachments (00510). Versions
-- are kept for the audit window: the enterprise's audit retention, else 13
-- months, lengthened by evidence_retention_days on the enterprise or the
-- org; a legal hold keeps everything. The signature columns are A3's.

-- How long evidence is kept beyond the audit window (null: the window).
ALTER TABLE enterprises ADD COLUMN evidence_retention_days int CHECK (evidence_retention_days BETWEEN 1 AND 36500);
ALTER TABLE orgs ADD COLUMN evidence_retention_days int CHECK (evidence_retention_days BETWEEN 1 AND 36500);

CREATE TABLE evidence (
  id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  repo_id        uuid NOT NULL REFERENCES repos ON DELETE CASCADE,
  issue_id       uuid NOT NULL REFERENCES issues ON DELETE CASCADE,
  number         int NOT NULL CHECK (number > 0),
  name           text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 231),
  type           text NOT NULL CHECK (type IN ('generic', 'plan', 'link', 'embedded_html')),
  description    text NOT NULL DEFAULT '' CHECK (char_length(description) <= 1000),
  creator_id     uuid REFERENCES principals ON DELETE SET NULL,
  on_behalf_of   uuid REFERENCES principals ON DELETE SET NULL,
  created_at     timestamptz NOT NULL,
  updated_at     timestamptz NOT NULL,
  deleted_at     timestamptz,
  deleted_by     uuid REFERENCES principals ON DELETE SET NULL,
  latest_version int NOT NULL DEFAULT 0,
  UNIQUE (issue_id, number)
);
CREATE UNIQUE INDEX evidence_name ON evidence (issue_id, lower(name)) WHERE deleted_at IS NULL;
CREATE INDEX evidence_repo ON evidence (repo_id);
CREATE INDEX evidence_deleted ON evidence (deleted_at) WHERE deleted_at IS NOT NULL;

-- A body, kept once per piece of evidence however many versions have it.
-- Postgres compresses it (TOAST) when it is large.
CREATE TABLE evidence_bodies (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  artifact_id uuid NOT NULL REFERENCES evidence ON DELETE CASCADE,
  repo_id     uuid NOT NULL REFERENCES repos ON DELETE CASCADE,
  issue_id    uuid NOT NULL REFERENCES issues ON DELETE CASCADE,
  sha256      text NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
  size        bigint NOT NULL CHECK (size >= 0 AND size <= 2097152),
  content     text NOT NULL,
  UNIQUE (artifact_id, sha256)
);
CREATE INDEX evidence_bodies_repo ON evidence_bodies (repo_id);

CREATE TABLE evidence_versions (
  id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  artifact_id       uuid NOT NULL REFERENCES evidence ON DELETE CASCADE,
  repo_id           uuid NOT NULL REFERENCES repos ON DELETE CASCADE,
  issue_id          uuid NOT NULL REFERENCES issues ON DELETE CASCADE,
  version           int NOT NULL CHECK (version > 0),
  body_id           uuid REFERENCES evidence_bodies,
  url               text CHECK (char_length(url) <= 2000),
  commit_sha        text CHECK (commit_sha ~ '^[0-9a-f]{40}([0-9a-f]{24})?$'),
  -- The version written again, for a restore.
  restored_from     int,
  -- Provenance, from the credential (hagane_evidence_provenance).
  writer_id         uuid REFERENCES principals ON DELETE SET NULL,
  on_behalf_of      uuid REFERENCES principals ON DELETE SET NULL,
  job_id            bigint REFERENCES workflow_jobs ON DELETE SET NULL,
  run_id            bigint REFERENCES workflow_runs ON DELETE SET NULL,
  agent_task_id     uuid REFERENCES agent_tasks ON DELETE SET NULL,
  -- What they were, kept when the run or the task is gone.
  run_number        bigint,
  job_name          text,
  agent_task_number bigint,
  -- Whether an agent wrote it (hagane_agent_caller): its own token, a WAG
  -- grant, or a job of an agent's run.
  by_agent          boolean NOT NULL DEFAULT false,
  -- A3: a DSSE envelope, signed by the attestations worker.
  signature         bytea,
  sign_tries        int NOT NULL DEFAULT 0,
  sign_error        text,
  created_at        timestamptz NOT NULL,
  UNIQUE (artifact_id, version),
  CHECK (num_nonnulls(body_id, url) = 1)
);
CREATE INDEX evidence_versions_repo ON evidence_versions (repo_id, created_at);
CREATE INDEX evidence_versions_body ON evidence_versions (body_id);

-- --- Provenance ---

-- Who wrote a version, and from what: the request's principal, the job
-- whose token it holds, the run of that job or of the agent task whose
-- token it is, and that task. A worker (an import) writes its own.
-- +goose StatementBegin
CREATE FUNCTION hagane_evidence_provenance() RETURNS trigger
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
CREATE TRIGGER evidence_versions_provenance BEFORE INSERT ON evidence_versions
  FOR EACH ROW EXECUTE FUNCTION hagane_evidence_provenance();

-- --- Row security: the issue's ---

ALTER TABLE evidence ENABLE ROW LEVEL SECURITY;
CREATE POLICY evidence_read ON evidence FOR SELECT TO hagane_app
  USING (('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) OR hagane_request_on_issue(issue_id, 'read'))
    AND hagane_sees_issue(issue_id));
CREATE POLICY evidence_insert ON evidence FOR INSERT TO hagane_app
  WITH CHECK (('repo.issues.create' = ANY(hagane_request_repo_perms(repo_id)) OR hagane_request_on_issue(issue_id, 'create'))
    AND creator_id = hagane_current_principal()
    AND EXISTS (SELECT 1 FROM issues i WHERE i.id = evidence.issue_id AND i.repo_id = evidence.repo_id));
-- Who may change which is the server's to say (its creator, or triage).
CREATE POLICY evidence_update ON evidence FOR UPDATE TO hagane_app
  USING (('repo.issues.create' = ANY(hagane_request_repo_perms(repo_id)) OR hagane_request_on_issue(issue_id, 'create'))
    AND hagane_sees_issue(issue_id));
GRANT SELECT, INSERT, UPDATE ON evidence TO hagane_app;

ALTER TABLE evidence_bodies ENABLE ROW LEVEL SECURITY;
CREATE POLICY evidence_bodies_read ON evidence_bodies FOR SELECT TO hagane_app
  USING (('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) OR hagane_request_on_issue(issue_id, 'read'))
    AND hagane_sees_issue(issue_id));
CREATE POLICY evidence_bodies_insert ON evidence_bodies FOR INSERT TO hagane_app
  WITH CHECK (('repo.issues.create' = ANY(hagane_request_repo_perms(repo_id)) OR hagane_request_on_issue(issue_id, 'create'))
    AND EXISTS (SELECT 1 FROM evidence e WHERE e.id = artifact_id AND e.issue_id = evidence_bodies.issue_id
      AND e.repo_id = evidence_bodies.repo_id)
    AND sha256 = encode(sha256(convert_to(content, 'UTF8')), 'hex') AND size = octet_length(content));
GRANT SELECT, INSERT ON evidence_bodies TO hagane_app;

ALTER TABLE evidence_versions ENABLE ROW LEVEL SECURITY;
CREATE POLICY evidence_versions_read ON evidence_versions FOR SELECT TO hagane_app
  USING (('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) OR hagane_request_on_issue(issue_id, 'read'))
    AND hagane_sees_issue(issue_id));
CREATE POLICY evidence_versions_insert ON evidence_versions FOR INSERT TO hagane_app
  WITH CHECK (('repo.issues.create' = ANY(hagane_request_repo_perms(repo_id)) OR hagane_request_on_issue(issue_id, 'create'))
    AND writer_id = hagane_current_principal()
    AND EXISTS (SELECT 1 FROM evidence e WHERE e.id = artifact_id AND e.issue_id = evidence_versions.issue_id
      AND e.repo_id = evidence_versions.repo_id AND e.deleted_at IS NULL)
    AND (body_id IS NULL OR EXISTS (SELECT 1 FROM evidence_bodies b WHERE b.id = body_id AND b.artifact_id = evidence_versions.artifact_id)));
GRANT SELECT, INSERT ON evidence_versions TO hagane_app;

-- --- Hidden from agents (agent-hidden-files.md) ---

-- Of versions ids in repo rid, those the request's caller, an agent, may
-- not read: rid hides files from agents, and the version wasn't written by
-- a person directly, by this agent itself (outside any run), or by one of
-- its own runs (hagane_agent_ci_hidden says which those are). A person's
-- job, or another agent, can put a hidden file into its evidence, as into
-- its step summary. A version from a run that has since gone is hidden.
-- +goose StatementBegin
CREATE FUNCTION hagane_agent_evidence_hidden(rid uuid, ids uuid[]) RETURNS uuid[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  x record;
  out uuid[] := '{}';
  v record;
  me uuid := hagane_current_principal();
BEGIN
  IF NOT hagane_agent_caller() THEN
    RETURN out;
  END IF;
  SELECT h.org_patterns, h.repo_patterns INTO x FROM hagane_agent_hidden_of(rid) h;
  IF cardinality(x.org_patterns) + cardinality(x.repo_patterns) = 0 THEN
    RETURN out;
  END IF;
  FOR v IN SELECT ev.id, ev.writer_id, ev.run_id, ev.run_number, ev.by_agent, p.kind AS writer_kind
           FROM evidence_versions ev LEFT JOIN principals p ON p.id = ev.writer_id
           WHERE ev.repo_id = rid AND ev.id = ANY(ids) LOOP
    CONTINUE WHEN v.run_number IS NULL AND v.run_id IS NULL AND NOT v.by_agent AND v.writer_kind = 'user';
    CONTINUE WHEN v.run_number IS NULL AND v.run_id IS NULL AND v.writer_id = me;
    CONTINUE WHEN v.run_id IS NOT NULL AND NOT hagane_agent_ci_hidden(rid, v.run_id, NULL, NULL);
    out := out || v.id;
  END LOOP;
  RETURN out;
END $$;
-- +goose StatementEnd

-- --- Storage (00510): bodies count under attachments ---

-- +goose StatementBegin
CREATE FUNCTION hagane_storage_evidence_bodies() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    PERFORM hagane_storage_add(hagane_repo_org(NEW.repo_id), 'attachments', NEW.size);
  ELSE
    PERFORM hagane_storage_add(hagane_repo_org(OLD.repo_id), 'attachments', -OLD.size);
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER evidence_bodies_storage AFTER INSERT OR DELETE ON evidence_bodies
  FOR EACH ROW EXECUTE FUNCTION hagane_storage_evidence_bodies();

-- 00510's, with evidence's bodies under attachments.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_repo_storage(rid uuid) RETURNS TABLE (category text, bytes bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT 'lfs', coalesce(sum(o.size), 0)::bigint FROM lfs_links l JOIN lfs_objects o ON o.id = l.object_id
  WHERE l.repo_id = rid AND NOT l.inherited
  UNION ALL
  SELECT 'packages', (SELECT coalesce(sum(b.size), 0) FROM package_blobs b WHERE b.repo_id = rid AND b.freed_at IS NULL)::bigint
    + (SELECT coalesce(sum(m.size), 0) FROM packages p JOIN package_manifests m ON m.package_id = p.id WHERE p.repo_id = rid)::bigint
  UNION ALL
  SELECT 'attachments', (SELECT coalesce(sum(a.size), 0) FROM attachments a WHERE a.repo_id = rid)::bigint
    + (SELECT coalesce(sum(b.size), 0) FROM evidence_bodies b WHERE b.repo_id = rid)::bigint
  UNION ALL
  SELECT 'releases', coalesce(sum(a.size), 0)::bigint FROM release_assets a WHERE a.repo_id = rid
$$;
-- +goose StatementEnd

-- --- Attachments (C4): a Markdown version's images ---

ALTER TABLE attachment_links ADD COLUMN evidence_version_id uuid REFERENCES evidence_versions ON DELETE CASCADE;
ALTER TABLE attachment_links DROP CONSTRAINT attachment_links_check,
  ADD CONSTRAINT attachment_links_check CHECK (num_nonnulls(comment_id, review_id, line_id, chat_message_id, evidence_version_id) <= 1);
DROP INDEX attachment_links_one;
CREATE UNIQUE INDEX attachment_links_one ON attachment_links
  (attachment_id, coalesce(issue_id, '00000000-0000-0000-0000-000000000000'),
   coalesce(comment_id, review_id, line_id, chat_message_id, evidence_version_id, '00000000-0000-0000-0000-000000000000'));
CREATE INDEX attachment_links_evidence ON attachment_links (evidence_version_id) WHERE evidence_version_id IS NOT NULL;

-- 00201's, and a version's links are read as the version is.
DROP POLICY attachment_links_read ON attachment_links;
CREATE POLICY attachment_links_read ON attachment_links FOR SELECT TO hagane_app
  USING ((issue_id IS NULL OR EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.deleted_at IS NULL
      AND hagane_reads_kind(hagane_request_repo_perms(i.repo_id), i.kind)))
    AND (comment_id IS NULL OR EXISTS (SELECT 1 FROM issue_comments c WHERE c.id = comment_id AND c.deleted_at IS NULL))
    AND (review_id IS NULL OR EXISTS (SELECT 1 FROM pull_reviews v WHERE v.id = review_id))
    AND (line_id IS NULL OR EXISTS (SELECT 1 FROM pull_review_comments l WHERE l.id = line_id AND l.deleted_at IS NULL))
    AND (chat_message_id IS NULL OR EXISTS (SELECT 1 FROM chat_messages m WHERE m.id = chat_message_id AND m.deleted_at IS NULL
      AND (issue_id IS NOT NULL OR hagane_chat_reads(m.conversation_id))))
    AND (evidence_version_id IS NULL OR EXISTS (SELECT 1 FROM evidence_versions ev JOIN evidence e ON e.id = ev.artifact_id
      WHERE ev.id = evidence_version_id AND e.deleted_at IS NULL)));

-- 00106's: an issue's own text, a comment, a review or a line comment
-- replaces only its own links, not a thread message's or a version's.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_set_attachments(src uuid, comment_ uuid, review_ uuid, line_ uuid, named uuid[], seen uuid[]) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE sr uuid; perms text[]; part uuid := coalesce(comment_, review_, line_); me uuid := hagane_current_principal();
BEGIN
  SELECT i.repo_id INTO sr FROM issues i WHERE i.id = src;
  perms := hagane_request_repo_perms(sr);
  IF sr IS NULL OR me IS NULL OR NOT hagane_sees_issue(src)
     OR NOT ('repo.issues.create' = ANY(perms) OR 'repo.pulls.create' = ANY(perms))
     OR (comment_ IS NOT NULL AND NOT EXISTS (SELECT 1 FROM issue_comments c WHERE c.id = comment_ AND c.issue_id = src))
     OR (review_ IS NOT NULL AND NOT EXISTS (SELECT 1 FROM pull_reviews v WHERE v.id = review_ AND v.issue_id = src AND (v.state <> 'pending' OR v.author_id = me)))
     OR (line_ IS NOT NULL AND NOT EXISTS (SELECT 1 FROM pull_review_comments l WHERE l.id = line_ AND l.issue_id = src AND (NOT l.pending OR l.author_id = me))) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  DELETE FROM attachment_links x WHERE x.issue_id = src AND coalesce(x.comment_id, x.review_id, x.line_id) IS NOT DISTINCT FROM part
    AND x.chat_message_id IS NULL AND x.evidence_version_id IS NULL AND NOT x.attachment_id = ANY(named);
  INSERT INTO attachment_links (attachment_id, issue_id, comment_id, review_id, line_id)
  SELECT a.id, src, comment_, review_, line_ FROM attachments a WHERE a.id = ANY(named) AND a.id = ANY(seen) AND a.repo_id = sr
  ON CONFLICT DO NOTHING;
  UPDATE attachments a SET unlinked_at = NULL
  WHERE a.id = ANY(named) AND a.unlinked_at IS NOT NULL AND EXISTS (SELECT 1 FROM attachment_links l WHERE l.attachment_id = a.id);
END $$;
-- +goose StatementEnd

-- Links a new version to the attachments its Markdown names (named) that
-- the caller could read (seen). A version never changes, so its links
-- don't either; they go with it.
-- +goose StatementBegin
CREATE FUNCTION hagane_set_evidence_attachments(vid uuid, named uuid[], seen uuid[]) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE v evidence_versions;
BEGIN
  SELECT * INTO v FROM evidence_versions x WHERE x.id = vid AND x.writer_id = hagane_current_principal();
  IF v.id IS NULL OR NOT hagane_sees_issue(v.issue_id) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  INSERT INTO attachment_links (attachment_id, issue_id, evidence_version_id)
  SELECT a.id, v.issue_id, vid FROM attachments a WHERE a.id = ANY(named) AND a.id = ANY(seen) AND a.repo_id = v.repo_id
  ON CONFLICT DO NOTHING;
  UPDATE attachments a SET unlinked_at = NULL
  WHERE a.id = ANY(named) AND a.unlinked_at IS NOT NULL AND EXISTS (SELECT 1 FROM attachment_links l WHERE l.attachment_id = a.id);
END $$;
-- +goose StatementEnd

-- --- The audit window ---

-- Before when repo rid's evidence goes: the longest of the enterprise's
-- audit retention (13 months where the audit log is kept for ever), the
-- enterprise's evidence_retention_days and the org's.
-- +goose StatementBegin
CREATE FUNCTION hagane_evidence_before(rid uuid, at timestamptz) RETURNS timestamptz
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT least(
    CASE WHEN e.audit_retention_days IS NULL THEN at - interval '13 months' ELSE at - make_interval(days => e.audit_retention_days) END,
    at - make_interval(days => coalesce(e.evidence_retention_days, 0)),
    at - make_interval(days => coalesce(o.evidence_retention_days, 0)))
  FROM repos r JOIN orgs o ON o.id = r.org_id JOIN enterprises e ON e.id = r.enterprise_id
  WHERE r.id = rid
$$;
-- +goose StatementEnd

-- How long an org's evidence is kept: its own days, the enterprise's,
-- the audit log's (null: kept for ever) and the window that results.
-- +goose StatementBegin
CREATE FUNCTION hagane_org_evidence_retention(oid uuid, OUT org_days int, OUT enterprise_days int, OUT audit_days int, OUT window_days int)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT o.evidence_retention_days, e.evidence_retention_days, e.audit_retention_days,
    greatest(coalesce(e.audit_retention_days, 395), coalesce(e.evidence_retention_days, 0), coalesce(o.evidence_retention_days, 0))
  FROM orgs o JOIN enterprises e ON e.id = o.enterprise_id WHERE o.id = oid
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_set_org_evidence_retention(oid uuid, days int) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE was int;
BEGIN
  IF hagane_current_principal() IS NULL OR NOT 'org.security.write' = ANY(hagane_request_org_perms(oid)) THEN
    RAISE EXCEPTION 'only org.security.write sets an org''s evidence retention' USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT o.evidence_retention_days INTO was FROM orgs o WHERE o.id = oid AND o.deleted_at IS NULL FOR UPDATE;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such org' USING ERRCODE = 'no_data_found';
  END IF;
  UPDATE orgs SET evidence_retention_days = days WHERE id = oid;
  RETURN was;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_enterprise_evidence_retention(eid uuid, OUT days int, OUT audit_days int)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT e.evidence_retention_days, e.audit_retention_days FROM enterprises e
  WHERE e.id = eid AND eid = hagane_current_enterprise()
$$;
-- +goose StatementEnd

-- ok is false when the caller may not (enterprise.retention.write).
-- +goose StatementBegin
CREATE FUNCTION hagane_set_enterprise_evidence_retention(eid uuid, days_ int, OUT ok boolean, OUT was int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  ok := false;
  IF eid IS DISTINCT FROM hagane_current_enterprise()
     OR NOT 'enterprise.retention.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid)) THEN
    RETURN;
  END IF;
  SELECT e.evidence_retention_days INTO was FROM enterprises e WHERE e.id = eid FOR UPDATE;
  UPDATE enterprises SET evidence_retention_days = days_ WHERE id = eid;
  ok := true;
END $$;
-- +goose StatementEnd

-- For the leader's daily job: drops up to lim versions older than their
-- repo's window, except each live piece of evidence's latest, and the
-- deleted evidence whose window has passed since its delete, with all its
-- versions; then the bodies no version has any more. A legal hold over the
-- repo (on it, its org or its enterprise) keeps all of it. Each enterprise
-- is done under its hold lock. Each repo's drop is audited by count.
-- Returns how many versions went.
-- +goose StatementBegin
CREATE FUNCTION hagane_evidence_prune(at timestamptz, lim int) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  eid uuid;
  r record;
  before_ timestamptz;
  nv bigint;
  ne bigint;
  total bigint := 0;
BEGIN
  PERFORM hagane_worker_only();
  FOR eid IN SELECT DISTINCT x.enterprise_id FROM repos x JOIN evidence e ON e.repo_id = x.id ORDER BY 1 LOOP
    EXIT WHEN total >= lim;
    PERFORM hagane_hold_lock(eid);
    FOR r IN SELECT x.id, x.org_id, x.enterprise_id FROM repos x
             WHERE x.enterprise_id = eid AND EXISTS (SELECT 1 FROM evidence e WHERE e.repo_id = x.id) ORDER BY x.id LOOP
      EXIT WHEN total >= lim;
      CONTINUE WHEN hagane_hold_covers(r.enterprise_id, r.org_id, r.id);
      before_ := hagane_evidence_before(r.id, at);
      WITH gone AS (
        DELETE FROM evidence e WHERE e.repo_id = r.id AND e.deleted_at < before_
        RETURNING e.latest_version)
      SELECT count(*) INTO ne FROM gone;
      WITH due AS (
        SELECT v.id FROM evidence_versions v JOIN evidence e ON e.id = v.artifact_id
        WHERE v.repo_id = r.id AND v.created_at < before_ AND (e.deleted_at IS NOT NULL OR v.version < e.latest_version)
        ORDER BY v.created_at LIMIT lim - total),
      gone AS (DELETE FROM evidence_versions v USING due WHERE v.id = due.id RETURNING 1)
      SELECT count(*) INTO nv FROM gone;
      DELETE FROM evidence_bodies b WHERE b.repo_id = r.id
        AND NOT EXISTS (SELECT 1 FROM evidence_versions v WHERE v.body_id = b.id);
      CONTINUE WHEN nv = 0 AND ne = 0;
      total := total + nv;
      INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_login, actor_kind, resource, detail)
      VALUES (r.enterprise_id, r.org_id, at, 'evidence.pruned', 'retention', 'hagane', 'system', 'repo:' || r.id,
        jsonb_build_object('repo_id', r.id, 'versions', nv, 'deleted_evidence', ne, 'before', before_));
    END LOOP;
  END LOOP;
  RETURN total;
END $$;
-- +goose StatementEnd

-- --- The org export (export-format.md, evidence.jsonl) ---

-- A repo's evidence, deleted pieces left out, by issue then number, each
-- with every version kept.
-- +goose StatementBegin
CREATE FUNCTION hagane_export_evidence(rid uuid) RETURNS SETOF jsonb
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

-- 00232's: a version's links are in evidence.jsonl, not here.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_files(rid uuid) RETURNS TABLE (kind text, j jsonb, blob_key text, size bigint, sha256 text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  SELECT 'assets'::text, jsonb_build_object('release', r.tag, 'name', a.name, 'size', a.size, 'sha256', a.sha256,
      'uploader', hagane_export_who(a.uploader_id), 'created_at', a.created_at), a.blob_key, a.size, a.sha256
  FROM release_assets a JOIN releases r ON r.id = a.release_id WHERE a.repo_id = rid
  UNION ALL
  SELECT 'attachments', jsonb_strip_nulls(jsonb_build_object('id', t.id, 'name', t.name, 'content_type', t.content_type, 'size', t.size,
      'uploader', hagane_export_who(t.uploader_id), 'created_at', t.created_at,
      'links', (SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object('issue', i.number, 'comment', l.comment_id, 'review', l.review_id,
          'review_comment', l.line_id)) ORDER BY i.number, l.comment_id) FROM attachment_links l JOIN issues i ON i.id = l.issue_id
        WHERE l.attachment_id = t.id AND i.deleted_at IS NULL AND l.evidence_version_id IS NULL AND l.chat_message_id IS NULL))),
    t.blob_key, t.size, ''
  FROM attachments t WHERE t.repo_id = rid AND t.conversation_id IS NULL AND t.unlinked_at IS NULL
    AND EXISTS (SELECT 1 FROM attachment_links l WHERE l.attachment_id = t.id AND l.issue_id IS NOT NULL)
  UNION ALL
  SELECT 'lfs', jsonb_build_object('oid', o.oid, 'size', o.size, 'pull', l.pull_number, 'inherited', l.inherited,
      'added_by', hagane_export_who(l.added_by), 'created_at', l.created_at), o.blob_key, o.size, o.oid
  FROM lfs_links l JOIN lfs_objects o ON o.id = l.object_id WHERE l.repo_id = rid
  ORDER BY 1, 2;
END $$;
-- +goose StatementEnd

-- 00241's: an attachment's links come in as they did, but for a version's,
-- which evidence.jsonl brings (and, before this, a thread message's, which
-- an issue's own link stood for).
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_org_import_attachments(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x jsonb; aid uuid;
BEGIN
  PERFORM hagane_worker_only();
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v WHERE v ? 'blob_key' LOOP
    aid := hagane_org_import_new(iid, 'attachment', x->>'id');
    INSERT INTO attachments (id, repo_id, uploader_id, name, content_type, size, blob_key, created_at)
    VALUES (aid, rid, hagane_org_import_must(iid, x->>'uploader'), x->>'name', x->>'content_type', (x->>'size')::bigint, x->>'blob_key',
      (x->>'created_at')::timestamptz);
    INSERT INTO attachment_links (attachment_id, issue_id, comment_id, review_id, line_id)
    SELECT aid, hagane_org_import_issue(rid, (l->>'issue')::bigint), hagane_org_import_id(iid, 'comment', l->>'comment'),
      hagane_org_import_id(iid, 'review', l->>'review'), hagane_org_import_id(iid, 'review_comment', l->>'review_comment')
    FROM jsonb_array_elements(hagane_org_import_arr(x->'links')) l
    ON CONFLICT DO NOTHING;
  END LOOP;
END $$;
-- +goose StatementEnd

-- evidence.jsonl, after the repo's issues and attachments. Who isn't
-- anyone here is ghost; runs and agent tasks aren't imported, so a
-- version keeps their numbers and job names alone.
-- +goose StatementBegin
CREATE FUNCTION hagane_org_import_evidence(iid uuid, rid uuid, recs jsonb) RETURNS void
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

-- --- Webhooks: GitHub's format has them as issue_artifact and
-- pull_request_artifact (00284's, with the evidence events) ---

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_webhook_translates(fmt text, typ text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT fmt = 'hagane'
    OR fmt = 'slack' AND typ IN (
      'push.created', 'push.updated', 'pull.opened', 'pull.closed', 'pull.reopened', 'pull.merged', 'pull.ready_for_review',
      'issue.opened', 'issue.closed', 'issue.reopened', 'issue_comment.created', 'pull_review.submitted',
      'release.published', 'workflow_run.completed')
    OR fmt IN ('github', 'gitea') AND typ IN (
      'push.created', 'push.updated', 'push.deleted', 'pull.opened', 'pull.edited', 'pull.closed', 'pull.reopened',
      'pull.merged', 'pull.synchronize', 'pull.converted_to_draft', 'pull.ready_for_review',
      'pull.review_requested', 'pull.review_request_removed', 'issue.opened', 'issue.edited', 'issue.closed',
      'issue.reopened', 'issue.deleted', 'issue.labeled', 'issue.unlabeled', 'issue.assigned', 'issue.unassigned',
      'issue.milestoned', 'issue.demilestoned', 'issue_comment.created', 'issue_comment.edited',
      'issue_comment.deleted', 'pull_review.submitted', 'status.created', 'merge_group.checks_requested',
      'workflow_run.requested', 'workflow_run.in_progress', 'workflow_run.completed', 'workflow_job.waiting',
      'workflow_job.queued', 'workflow_job.in_progress', 'workflow_job.completed',
      'release.published', 'release.edited', 'release.deleted')
    OR fmt = 'github' AND typ IN (
      'pull.enqueued', 'pull.dequeued', 'pull.automerge.enabled', 'pull.automerge.disabled', 'issue.locked',
      'issue.unlocked', 'pull_review.dismissed', 'pull_review_comment.created', 'pull_review_comment.edited',
      'pull_review_comment.deleted', 'issue.parent_changed', 'issue.sub_issues_changed', 'issue.links_changed',
      'issue.typed', 'issue.untyped',
      'project.created', 'project.edited', 'project.closed', 'project.reopened', 'project.deleted',
      'project_item.created', 'project_item.edited', 'project_item.archived', 'project_item.restored',
      'project_item.deleted', 'project_item.converted', 'project_item.reordered',
      'deployment.created', 'deployment_status.created', 'deployment_protection_rule.requested',
      'issue.evidence.created', 'issue.evidence.versioned', 'issue.evidence.deleted',
      'pull.evidence.created', 'pull.evidence.versioned', 'pull.evidence.deleted')
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_evidence_provenance(), hagane_agent_evidence_hidden(uuid, uuid[]), hagane_storage_evidence_bodies(),
  hagane_set_evidence_attachments(uuid, uuid[], uuid[]), hagane_evidence_before(uuid, timestamptz), hagane_org_evidence_retention(uuid),
  hagane_set_org_evidence_retention(uuid, int), hagane_enterprise_evidence_retention(uuid), hagane_set_enterprise_evidence_retention(uuid, int),
  hagane_evidence_prune(timestamptz, int), hagane_export_evidence(uuid), hagane_org_import_evidence(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_agent_evidence_hidden(uuid, uuid[]), hagane_set_evidence_attachments(uuid, uuid[], uuid[]),
  hagane_org_evidence_retention(uuid), hagane_set_org_evidence_retention(uuid, int), hagane_enterprise_evidence_retention(uuid),
  hagane_set_enterprise_evidence_retention(uuid, int), hagane_evidence_prune(timestamptz, int), hagane_export_evidence(uuid),
  hagane_org_import_evidence(uuid, uuid, jsonb) TO hagane_app;

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_webhook_translates(fmt text, typ text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT fmt = 'hagane'
    OR fmt = 'slack' AND typ IN (
      'push.created', 'push.updated', 'pull.opened', 'pull.closed', 'pull.reopened', 'pull.merged', 'pull.ready_for_review',
      'issue.opened', 'issue.closed', 'issue.reopened', 'issue_comment.created', 'pull_review.submitted',
      'release.published', 'workflow_run.completed')
    OR fmt IN ('github', 'gitea') AND typ IN (
      'push.created', 'push.updated', 'push.deleted', 'pull.opened', 'pull.edited', 'pull.closed', 'pull.reopened',
      'pull.merged', 'pull.synchronize', 'pull.converted_to_draft', 'pull.ready_for_review',
      'pull.review_requested', 'pull.review_request_removed', 'issue.opened', 'issue.edited', 'issue.closed',
      'issue.reopened', 'issue.deleted', 'issue.labeled', 'issue.unlabeled', 'issue.assigned', 'issue.unassigned',
      'issue.milestoned', 'issue.demilestoned', 'issue_comment.created', 'issue_comment.edited',
      'issue_comment.deleted', 'pull_review.submitted', 'status.created', 'merge_group.checks_requested',
      'workflow_run.requested', 'workflow_run.in_progress', 'workflow_run.completed', 'workflow_job.waiting',
      'workflow_job.queued', 'workflow_job.in_progress', 'workflow_job.completed',
      'release.published', 'release.edited', 'release.deleted')
    OR fmt = 'github' AND typ IN (
      'pull.enqueued', 'pull.dequeued', 'pull.automerge.enabled', 'pull.automerge.disabled', 'issue.locked',
      'issue.unlocked', 'pull_review.dismissed', 'pull_review_comment.created', 'pull_review_comment.edited',
      'pull_review_comment.deleted', 'issue.parent_changed', 'issue.sub_issues_changed', 'issue.links_changed',
      'issue.typed', 'issue.untyped',
      'project.created', 'project.edited', 'project.closed', 'project.reopened', 'project.deleted',
      'project_item.created', 'project_item.edited', 'project_item.archived', 'project_item.restored',
      'project_item.deleted', 'project_item.converted', 'project_item.reordered',
      'deployment.created', 'deployment_status.created', 'deployment_protection_rule.requested')
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_org_import_attachments(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x jsonb; aid uuid;
BEGIN
  PERFORM hagane_worker_only();
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v WHERE v ? 'blob_key' LOOP
    aid := hagane_org_import_new(iid, 'attachment', x->>'id');
    INSERT INTO attachments (id, repo_id, uploader_id, name, content_type, size, blob_key, created_at)
    VALUES (aid, rid, hagane_org_import_must(iid, x->>'uploader'), x->>'name', x->>'content_type', (x->>'size')::bigint, x->>'blob_key',
      (x->>'created_at')::timestamptz);
    INSERT INTO attachment_links (attachment_id, issue_id, comment_id, review_id, line_id)
    SELECT aid, hagane_org_import_issue(rid, (l->>'issue')::bigint), hagane_org_import_id(iid, 'comment', l->>'comment'),
      hagane_org_import_id(iid, 'review', l->>'review'), hagane_org_import_id(iid, 'review_comment', l->>'review_comment')
    FROM jsonb_array_elements(hagane_org_import_arr(x->'links')) l;
  END LOOP;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_files(rid uuid) RETURNS TABLE (kind text, j jsonb, blob_key text, size bigint, sha256 text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  SELECT 'assets'::text, jsonb_build_object('release', r.tag, 'name', a.name, 'size', a.size, 'sha256', a.sha256,
      'uploader', hagane_export_who(a.uploader_id), 'created_at', a.created_at), a.blob_key, a.size, a.sha256
  FROM release_assets a JOIN releases r ON r.id = a.release_id WHERE a.repo_id = rid
  UNION ALL
  SELECT 'attachments', jsonb_strip_nulls(jsonb_build_object('id', t.id, 'name', t.name, 'content_type', t.content_type, 'size', t.size,
      'uploader', hagane_export_who(t.uploader_id), 'created_at', t.created_at,
      'links', (SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object('issue', i.number, 'comment', l.comment_id, 'review', l.review_id,
          'review_comment', l.line_id)) ORDER BY i.number, l.comment_id) FROM attachment_links l JOIN issues i ON i.id = l.issue_id
        WHERE l.attachment_id = t.id AND i.deleted_at IS NULL))), t.blob_key, t.size, ''
  FROM attachments t WHERE t.repo_id = rid AND t.conversation_id IS NULL AND t.unlinked_at IS NULL
    AND EXISTS (SELECT 1 FROM attachment_links l WHERE l.attachment_id = t.id AND l.issue_id IS NOT NULL)
  UNION ALL
  SELECT 'lfs', jsonb_build_object('oid', o.oid, 'size', o.size, 'pull', l.pull_number, 'inherited', l.inherited,
      'added_by', hagane_export_who(l.added_by), 'created_at', l.created_at), o.blob_key, o.size, o.oid
  FROM lfs_links l JOIN lfs_objects o ON o.id = l.object_id WHERE l.repo_id = rid
  ORDER BY 1, 2;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_set_attachments(src uuid, comment_ uuid, review_ uuid, line_ uuid, named uuid[], seen uuid[]) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE sr uuid; perms text[]; part uuid := coalesce(comment_, review_, line_); me uuid := hagane_current_principal();
BEGIN
  SELECT i.repo_id INTO sr FROM issues i WHERE i.id = src;
  perms := hagane_request_repo_perms(sr);
  IF sr IS NULL OR me IS NULL OR NOT hagane_sees_issue(src)
     OR NOT ('repo.issues.create' = ANY(perms) OR 'repo.pulls.create' = ANY(perms))
     OR (comment_ IS NOT NULL AND NOT EXISTS (SELECT 1 FROM issue_comments c WHERE c.id = comment_ AND c.issue_id = src))
     OR (review_ IS NOT NULL AND NOT EXISTS (SELECT 1 FROM pull_reviews v WHERE v.id = review_ AND v.issue_id = src AND (v.state <> 'pending' OR v.author_id = me)))
     OR (line_ IS NOT NULL AND NOT EXISTS (SELECT 1 FROM pull_review_comments l WHERE l.id = line_ AND l.issue_id = src AND (NOT l.pending OR l.author_id = me))) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  DELETE FROM attachment_links x WHERE x.issue_id = src AND coalesce(x.comment_id, x.review_id, x.line_id) IS NOT DISTINCT FROM part
    AND NOT x.attachment_id = ANY(named);
  INSERT INTO attachment_links (attachment_id, issue_id, comment_id, review_id, line_id)
  SELECT a.id, src, comment_, review_, line_ FROM attachments a WHERE a.id = ANY(named) AND a.id = ANY(seen) AND a.repo_id = sr
  ON CONFLICT DO NOTHING;
  UPDATE attachments a SET unlinked_at = NULL
  WHERE a.id = ANY(named) AND a.unlinked_at IS NOT NULL AND EXISTS (SELECT 1 FROM attachment_links l WHERE l.attachment_id = a.id);
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_repo_storage(rid uuid) RETURNS TABLE (category text, bytes bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT 'lfs', coalesce(sum(o.size), 0)::bigint FROM lfs_links l JOIN lfs_objects o ON o.id = l.object_id
  WHERE l.repo_id = rid AND NOT l.inherited
  UNION ALL
  SELECT 'packages', (SELECT coalesce(sum(b.size), 0) FROM package_blobs b WHERE b.repo_id = rid AND b.freed_at IS NULL)::bigint
    + (SELECT coalesce(sum(m.size), 0) FROM packages p JOIN package_manifests m ON m.package_id = p.id WHERE p.repo_id = rid)::bigint
  UNION ALL
  SELECT 'attachments', coalesce(sum(a.size), 0)::bigint FROM attachments a WHERE a.repo_id = rid
  UNION ALL
  SELECT 'releases', coalesce(sum(a.size), 0)::bigint FROM release_assets a WHERE a.repo_id = rid
$$;
-- +goose StatementEnd
DROP FUNCTION hagane_org_import_evidence(uuid, uuid, jsonb), hagane_export_evidence(uuid), hagane_evidence_prune(timestamptz, int),
  hagane_set_enterprise_evidence_retention(uuid, int), hagane_enterprise_evidence_retention(uuid),
  hagane_set_org_evidence_retention(uuid, int), hagane_org_evidence_retention(uuid), hagane_evidence_before(uuid, timestamptz),
  hagane_set_evidence_attachments(uuid, uuid[], uuid[]), hagane_agent_evidence_hidden(uuid, uuid[]);
DROP POLICY attachment_links_read ON attachment_links;
CREATE POLICY attachment_links_read ON attachment_links FOR SELECT TO hagane_app
  USING ((issue_id IS NULL OR EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.deleted_at IS NULL
      AND hagane_reads_kind(hagane_request_repo_perms(i.repo_id), i.kind)))
    AND (comment_id IS NULL OR EXISTS (SELECT 1 FROM issue_comments c WHERE c.id = comment_id AND c.deleted_at IS NULL))
    AND (review_id IS NULL OR EXISTS (SELECT 1 FROM pull_reviews v WHERE v.id = review_id))
    AND (line_id IS NULL OR EXISTS (SELECT 1 FROM pull_review_comments l WHERE l.id = line_id AND l.deleted_at IS NULL))
    AND (chat_message_id IS NULL OR EXISTS (SELECT 1 FROM chat_messages m WHERE m.id = chat_message_id AND m.deleted_at IS NULL
      AND (issue_id IS NOT NULL OR hagane_chat_reads(m.conversation_id)))));
DELETE FROM attachment_links WHERE evidence_version_id IS NOT NULL;
DROP INDEX attachment_links_evidence;
DROP INDEX attachment_links_one;
ALTER TABLE attachment_links DROP CONSTRAINT attachment_links_check;
ALTER TABLE attachment_links DROP COLUMN evidence_version_id;
ALTER TABLE attachment_links ADD CONSTRAINT attachment_links_check CHECK (num_nonnulls(comment_id, review_id, line_id, chat_message_id) <= 1);
CREATE UNIQUE INDEX attachment_links_one ON attachment_links
  (attachment_id, coalesce(issue_id, '00000000-0000-0000-0000-000000000000'),
   coalesce(comment_id, review_id, line_id, chat_message_id, '00000000-0000-0000-0000-000000000000'));
DROP TABLE evidence_versions;
DROP TABLE evidence_bodies;
DROP FUNCTION hagane_storage_evidence_bodies(), hagane_evidence_provenance();
DROP TABLE evidence;
ALTER TABLE orgs DROP COLUMN evidence_retention_days;
ALTER TABLE enterprises DROP COLUMN evidence_retention_days;
