-- +goose Up
-- Confidential issues (docs/design/confidential-issues.md): an issue only
-- some of the repo's readers see. Plain reads are covered by the policies
-- below. The functions that read issues past them each make the same check;
-- a new one must too (TestConfidentialFunctions lists them).
ALTER TABLE issues ADD COLUMN confidential boolean NOT NULL DEFAULT false,
  -- A pull request's branches are readable by everyone who reads the repo.
  ADD CONSTRAINT issues_confidential_kind CHECK (NOT confidential OR kind = 'issue');
ALTER TABLE webhooks ADD COLUMN confidential boolean NOT NULL DEFAULT false;

-- +goose StatementBegin
-- Whether the request's (p with credential c) own part in a confidential
-- issue of repo rid counts: as its author or, assigned, as its assignee. A
-- credential that is narrowed must name the permission, and the repo: an app
-- with issues:read doesn't get its user's confidential reports. An assignee
-- must meet the org's sign-on too; an author, often an outsider, needn't.
CREATE FUNCTION hagane_own_confidential(p uuid, c uuid, rid uuid, assigned boolean) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p IS NOT NULL
    AND (c IS NULL OR EXISTS (SELECT 1 FROM credentials x WHERE x.id = c
      AND (x.permissions IS NULL OR 'repo.issues.confidential.read' = ANY(x.permissions))
      AND (x.repo_ids IS NULL OR rid = ANY(x.repo_ids))))
    AND (NOT assigned OR hagane_sso_satisfied(p, c, (SELECT r.org_id FROM repos r WHERE r.id = rid)))
$$;

-- Whether p, with credential c (null: p's own permissions), sees a
-- confidential issue: those who hold repo.issues.confidential.read, its
-- author (or the human its author acted for) and its assignees, while they
-- can read the repo's issues at all. It takes the row's columns, not just
-- its id, so that a policy can ask about a row being written.
CREATE FUNCTION hagane_sees_confidential(p uuid, c uuid, rid uuid, iid uuid, author uuid, behalf uuid) RETURNS boolean
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE perms text[] := hagane_effective_repo_perms(p, c, rid);
BEGIN
  IF NOT coalesce('repo.issues.read' = ANY(perms), false) THEN RETURN false; END IF;
  IF 'repo.issues.confidential.read' = ANY(perms) THEN RETURN true; END IF;
  RETURN (coalesce(author = p OR behalf = p, false) AND hagane_own_confidential(p, c, rid, false))
    OR (EXISTS (SELECT 1 FROM issue_assignees a WHERE a.issue_id = iid AND a.principal_id = p) AND hagane_own_confidential(p, c, rid, true));
END $$;

-- The same for the request.
CREATE FUNCTION hagane_request_sees_confidential(rid uuid, iid uuid, author uuid, behalf uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT hagane_sees_confidential(hagane_current_principal(), hagane_current_credential(), rid, iid, author, behalf)
$$;

-- Whether confidentiality lets the request see issue iid. Whether it reads
-- the repo's issues (or pull requests) is the caller's to check.
CREATE FUNCTION hagane_sees_issue(iid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM issues i WHERE i.id = iid AND (NOT i.confidential OR hagane_request_sees_confidential(i.repo_id, i.id, i.author_id, i.on_behalf_of)))
$$;

-- What reads an issue's events (events.perm).
CREATE FUNCTION hagane_issue_event_perm(confidential boolean) RETURNS text
LANGUAGE sql IMMUTABLE AS $$ SELECT CASE WHEN confidential THEN 'repo.issues.confidential.read' ELSE 'repo.issues.read' END $$;

-- After an issue is made confidential: its earlier events, which hold its
-- title and text, take the permission to read too.
CREATE FUNCTION hagane_hide_issue_events(iid uuid) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE rid uuid := (SELECT i.repo_id FROM issues i WHERE i.id = iid AND i.confidential);
BEGIN
  IF rid IS NULL OR hagane_current_principal() IS NULL OR NOT hagane_sees_issue(iid) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  UPDATE events e SET perm = 'repo.issues.confidential.read'
  WHERE e.repo_id = rid AND e.perm = 'repo.issues.read' AND e.payload #>> '{issue,id}' = iid::text;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_own_confidential(uuid, uuid, uuid, boolean),
  hagane_sees_confidential(uuid, uuid, uuid, uuid, uuid, uuid) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_request_sees_confidential(uuid, uuid, uuid, uuid), hagane_sees_issue(uuid), hagane_hide_issue_events(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_request_sees_confidential(uuid, uuid, uuid, uuid), hagane_sees_issue(uuid), hagane_hide_issue_events(uuid) TO hagane_app;

DROP POLICY issues_read ON issues;
CREATE POLICY issues_read ON issues FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id))
    AND (NOT confidential OR hagane_request_sees_confidential(repo_id, id, author_id, on_behalf_of)));
DROP POLICY issues_update ON issues;
CREATE POLICY issues_update ON issues FOR UPDATE TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id))
    AND (NOT confidential OR hagane_request_sees_confidential(repo_id, id, author_id, on_behalf_of)));
DROP POLICY issue_comments_read ON issue_comments;
CREATE POLICY issue_comments_read ON issue_comments FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) AND hagane_sees_issue(issue_id));
DROP POLICY issue_comments_update ON issue_comments;
CREATE POLICY issue_comments_update ON issue_comments FOR UPDATE TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) AND hagane_sees_issue(issue_id));
DROP POLICY issue_events_read ON issue_events;
CREATE POLICY issue_events_read ON issue_events FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) AND hagane_sees_issue(issue_id));
DROP POLICY reactions_read ON reactions;
CREATE POLICY reactions_read ON reactions FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) AND hagane_sees_issue(issue_id));

-- As they were, each with the check. An agent holds the permission only
-- when its credential names it, never from the human it acts for.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_effective_repo_perms(p uuid, c uuid, rid uuid) RETURNS text[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  perms text[];
  cred credentials;
BEGIN
  IF c IS NULL THEN
    perms := hagane_principal_repo_perms(p, rid);
    IF 'repo.issues.confidential.read' = ANY(perms) AND EXISTS (SELECT 1 FROM principals x WHERE x.id = p AND x.kind = 'agent') THEN
      perms := array_remove(perms, 'repo.issues.confidential.read');
    END IF;
    RETURN perms;
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND THEN
    RETURN '{}';
  END IF;
  IF cred.task_id IS NOT NULL THEN
    perms := coalesce(hagane_visibility_repo_perms(p, rid), '{}');
    IF rid = ANY(cred.repo_ids) AND EXISTS (SELECT 1 FROM job_tasks t WHERE t.id = cred.task_id AND t.status = 'running') THEN
      perms := ARRAY(SELECT DISTINCT unnest(perms || cred.permissions) ORDER BY 1);
    END IF;
    RETURN perms;
  END IF;
  perms := hagane_principal_repo_perms(p, rid);
  IF cred.repo_ids IS NOT NULL AND NOT rid = ANY(cred.repo_ids) THEN
    perms := hagane_visibility_repo_perms(p, rid);
  END IF;
  IF NOT hagane_sso_satisfied(p, c, (SELECT org_id FROM repos WHERE id = rid)) THEN
    perms := hagane_intersect(perms, coalesce(hagane_visibility_repo_perms(p, rid), '{}'));
  END IF;
  IF cred.permissions IS NOT NULL THEN
    perms := hagane_intersect(perms, cred.permissions);
  ELSIF 'repo.issues.confidential.read' = ANY(perms) AND EXISTS (SELECT 1 FROM principals x WHERE x.id = p AND x.kind = 'agent') THEN
    perms := array_remove(perms, 'repo.issues.confidential.read');
  END IF;
  RETURN perms;
END $$;

CREATE OR REPLACE FUNCTION hagane_effective_repos_perms(p uuid, c uuid, rids uuid[]) RETURNS TABLE (repo_id uuid, perms text[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE
  cred credentials;
  running boolean;
  agent boolean := EXISTS (SELECT 1 FROM principals x WHERE x.id = p AND x.kind = 'agent');
BEGIN
  IF c IS NULL THEN
    RETURN QUERY SELECT x.repo_id, CASE WHEN agent THEN array_remove(x.perms, 'repo.issues.confidential.read') ELSE x.perms END
      FROM hagane_principal_repos_perms(p, rids) x;
    RETURN;
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND THEN
    RETURN QUERY SELECT r.id, '{}'::text[] FROM repos r WHERE rids IS NULL OR r.id = ANY(rids);
    RETURN;
  END IF;
  IF cred.task_id IS NOT NULL THEN
    running := EXISTS (SELECT 1 FROM job_tasks t WHERE t.id = cred.task_id AND t.status = 'running');
    RETURN QUERY SELECT v.repo_id,
      CASE WHEN v.repo_id = ANY(cred.repo_ids) AND running
           THEN ARRAY(SELECT DISTINCT unnest(v.perms || cred.permissions) ORDER BY 1) ELSE v.perms END
      FROM hagane_visibility_repos_perms(p, rids) v;
    RETURN;
  END IF;
  RETURN QUERY
  WITH pp AS (SELECT * FROM hagane_principal_repos_perms(p, rids)),
  vis AS (SELECT * FROM hagane_visibility_repos_perms(p, rids)),
  rs AS (SELECT r.id, r.org_id FROM repos r WHERE rids IS NULL OR r.id = ANY(rids)),
  sso AS (SELECT o.org_id, hagane_sso_satisfied(p, c, o.org_id) AS ok FROM (SELECT DISTINCT org_id FROM rs) o),
  narrowed AS (
    SELECT pp.repo_id,
           CASE WHEN cred.repo_ids IS NOT NULL AND NOT pp.repo_id = ANY(cred.repo_ids) THEN vis.perms ELSE pp.perms END AS perms,
           vis.perms AS vperms, rs.org_id
    FROM pp JOIN vis ON vis.repo_id = pp.repo_id JOIN rs ON rs.id = pp.repo_id
  ),
  sso_capped AS (
    SELECT n.repo_id, CASE WHEN s.ok IS FALSE THEN hagane_intersect(n.perms, n.vperms) ELSE n.perms END AS perms
    FROM narrowed n LEFT JOIN sso s ON s.org_id = n.org_id
  )
  SELECT s.repo_id, CASE WHEN cred.permissions IS NOT NULL THEN hagane_intersect(s.perms, cred.permissions)
    WHEN agent THEN array_remove(s.perms, 'repo.issues.confidential.read') ELSE s.perms END
  FROM sso_capped s;
END $$;

CREATE OR REPLACE FUNCTION hagane_ref_links(rid uuid, owners text[], names text[], numbers bigint[])
RETURNS TABLE (ord bigint, owner text, repo text, number bigint, kind text, title text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH t AS (SELECT * FROM hagane_ref_targets(rid, owners, names, numbers)),
  pm AS (SELECT * FROM hagane_request_repos_perms(ARRAY(SELECT DISTINCT repo_id FROM t)))
  SELECT t.ord, o.login, r.name, i.number, i.kind, i.title
  FROM t JOIN pm ON pm.repo_id = t.repo_id AND hagane_reads_kind(pm.perms, t.kind)
  JOIN issues i ON i.id = t.issue_id AND (NOT i.confidential OR hagane_request_sees_confidential(i.repo_id, i.id, i.author_id, i.on_behalf_of))
  JOIN repos r ON r.id = t.repo_id JOIN orgs o ON o.id = r.org_id
$$;

CREATE OR REPLACE FUNCTION hagane_set_issue_refs(src uuid, comment_ uuid, review_ uuid, line_ uuid, owners text[], names text[], numbers bigint[], closing boolean[], now_at timestamptz)
RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE sr uuid; perms text[]; part uuid := coalesce(comment_, review_, line_);
BEGIN
  SELECT i.repo_id INTO sr FROM issues i WHERE i.id = src;
  perms := hagane_request_repo_perms(sr);
  IF sr IS NULL OR hagane_current_principal() IS NULL OR NOT hagane_sees_issue(src)
     OR NOT ('repo.issues.create' = ANY(perms) OR 'repo.pulls.create' = ANY(perms))
     OR (comment_ IS NOT NULL AND NOT EXISTS (SELECT 1 FROM issue_comments c WHERE c.id = comment_ AND c.issue_id = src))
     OR (review_ IS NOT NULL AND NOT EXISTS (SELECT 1 FROM pull_reviews v WHERE v.id = review_ AND v.issue_id = src AND v.state <> 'pending'))
     OR (line_ IS NOT NULL AND NOT EXISTS (SELECT 1 FROM pull_review_comments l WHERE l.id = line_ AND l.issue_id = src AND NOT l.pending)) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  DELETE FROM issue_refs x WHERE x.source_issue = src AND coalesce(x.source_comment, x.source_review, x.source_line) IS NOT DISTINCT FROM part
    AND NOT x.target_issue IN (SELECT t.issue_id FROM hagane_ref_targets(sr, owners, names, numbers) t);
  INSERT INTO issue_refs (source_issue, source_comment, source_review, source_line, target_issue, actor_id, closes, at)
  SELECT src, comment_, review_, line_, t.issue_id, hagane_current_principal(), part IS NULL AND bool_or(closing[t.ord]), now_at
  FROM hagane_ref_targets(sr, owners, names, numbers) t
  WHERE t.issue_id <> src
    AND (EXISTS (SELECT 1 FROM issue_refs x WHERE x.source_issue = src AND coalesce(x.source_comment, x.source_review, x.source_line) IS NOT DISTINCT FROM part AND x.target_issue = t.issue_id)
      OR (hagane_reads_kind(hagane_request_repo_perms(t.repo_id), t.kind) AND hagane_sees_issue(t.issue_id)))
  GROUP BY t.issue_id
  ORDER BY min(t.ord)
  ON CONFLICT (source_issue, coalesce(source_comment, source_review, source_line, '00000000-0000-0000-0000-000000000000'), target_issue)
  DO UPDATE SET closes = excluded.closes;
END $$;

CREATE OR REPLACE FUNCTION hagane_issue_referrers(target uuid)
RETURNS TABLE (id uuid, at timestamptz, pos bigint, actor_id uuid, data jsonb)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH x AS (
    SELECT DISTINCT ON (f.source_issue) f.*, s.repo_id AS srepo, s.number, s.title, s.kind, s.state
    FROM issue_refs f JOIN issues s ON s.id = f.source_issue AND s.deleted_at IS NULL
      AND (NOT s.confidential OR hagane_request_sees_confidential(s.repo_id, s.id, s.author_id, s.on_behalf_of))
    LEFT JOIN issue_comments c ON c.id = f.source_comment
    LEFT JOIN pull_review_comments l ON l.id = f.source_line
    WHERE f.target_issue = target AND hagane_sees_issue(target) AND c.deleted_at IS NULL AND l.deleted_at IS NULL
      AND 'repo.issues.read' = ANY(hagane_request_repo_perms((SELECT i.repo_id FROM issues i WHERE i.id = target)))
    ORDER BY f.source_issue, f.at, f.pos
  ),
  pm AS (SELECT * FROM hagane_request_repos_perms(ARRAY(SELECT DISTINCT srepo FROM x)))
  SELECT x.id, x.at, x.pos, x.actor_id, jsonb_strip_nulls(jsonb_build_object('repository', o.login || '/' || r.name, 'number', x.number,
    'title', x.title, 'state', x.state, 'pull_request', x.kind = 'pull', 'merged', p.merged_at IS NOT NULL, 'comment_id', x.source_comment,
    'review_id', x.source_review, 'review_comment_id', x.source_line))
  FROM x JOIN pm ON pm.repo_id = x.srepo AND hagane_reads_kind(pm.perms, x.kind)
  JOIN repos r ON r.id = x.srepo AND r.deleted_at IS NULL JOIN orgs o ON o.id = r.org_id
  LEFT JOIN pulls p ON p.issue_id = x.source_issue
$$;

CREATE OR REPLACE FUNCTION hagane_closing_links(iid uuid)
RETURNS TABLE (repository text, number bigint, title text, state text, kind text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH x AS (
    SELECT c.issue_id FROM hagane_pull_closing(iid) c
    UNION
    SELECT f.source_issue FROM issue_refs f JOIN issues s ON s.id = f.source_issue AND s.kind = 'pull' AND s.state = 'open' AND s.deleted_at IS NULL
    WHERE f.target_issue = iid AND f.closes
      AND EXISTS (SELECT 1 FROM hagane_pull_closing(f.source_issue) c WHERE c.issue_id = iid)
  ),
  i AS (SELECT s.* FROM issues s JOIN x ON x.issue_id = s.id
    WHERE (NOT s.confidential OR hagane_request_sees_confidential(s.repo_id, s.id, s.author_id, s.on_behalf_of))),
  pm AS (SELECT * FROM hagane_request_repos_perms(ARRAY(SELECT DISTINCT repo_id FROM i)))
  SELECT o.login || '/' || r.name, i.number, i.title, i.state, i.kind
  FROM i JOIN pm ON pm.repo_id = i.repo_id AND hagane_reads_kind(pm.perms, i.kind)
  JOIN repos r ON r.id = i.repo_id JOIN orgs o ON o.id = r.org_id
  ORDER BY 1, 2
$$;

CREATE OR REPLACE FUNCTION hagane_close_issues(p uuid, c uuid, pull uuid, rid uuid, numbers bigint[], via jsonb, now_at timestamptz)
RETURNS TABLE (issue_id uuid, repo_id uuid, number bigint, title text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE i issues; perms text[]; behalf uuid;
BEGIN
  SELECT on_behalf_of INTO behalf FROM principals WHERE id = p AND deleted_at IS NULL;
  IF NOT FOUND THEN RETURN; END IF;
  FOR i IN
    SELECT s.* FROM issues s JOIN repos r ON r.id = s.repo_id AND NOT r.archived AND r.deleted_at IS NULL
    WHERE s.kind = 'issue' AND s.state = 'open' AND s.deleted_at IS NULL
      AND (s.id IN (SELECT x.issue_id FROM hagane_pull_closing(pull) x) OR (s.repo_id = rid AND s.number = ANY(numbers)))
    ORDER BY s.id FOR UPDATE OF s
  LOOP
    perms := hagane_effective_repo_perms(p, c, i.repo_id);
    CONTINUE WHEN NOT ('repo.issues.read' = ANY(perms) AND 'repo.issues.create' = ANY(perms));
    CONTINUE WHEN i.confidential AND NOT hagane_sees_confidential(p, c, i.repo_id, i.id, i.author_id, i.on_behalf_of);
    CONTINUE WHEN NOT ('repo.issues.triage' = ANY(perms) OR i.author_id IS NOT DISTINCT FROM p OR i.on_behalf_of IS NOT DISTINCT FROM p);
    UPDATE issues s SET state = 'closed', state_reason = 'completed', closed_at = now_at, closed_by = p, updated_at = now_at WHERE s.id = i.id;
    INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, on_behalf_of, data, at)
    VALUES (i.id, i.repo_id, 'closed', p, behalf,
      jsonb_build_object('state_reason', 'completed') || CASE WHEN i.repo_id = rid THEN via ELSE '{}'::jsonb END, now_at);
    issue_id := i.id; repo_id := i.repo_id; number := i.number; title := i.title;
    RETURN NEXT;
  END LOOP;
END $$;

CREATE OR REPLACE FUNCTION hagane_worker_close_issues(actor uuid, pull uuid, rid uuid, numbers bigint[], via jsonb, op text, now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x record; n int := 0;
BEGIN
  PERFORM hagane_worker_only();
  FOR x IN SELECT * FROM hagane_close_issues(actor, NULL, pull, rid, numbers, via, now_at) LOOP
    PERFORM hagane_worker_audit(x.repo_id, 'issue.updated', op, actor, 'issue:' || x.issue_id,
      jsonb_build_object('number', x.number, 'changed', jsonb_build_array('issue.closed')) || via, now_at);
    PERFORM hagane_push_event(x.repo_id, 'issue.closed',
      (SELECT hagane_issue_event_perm(i.confidential) FROM issues i WHERE i.id = x.issue_id), actor,
      jsonb_build_object('issue', jsonb_build_object('id', x.issue_id, 'number', x.number, 'title', x.title)), now_at);
    n := n + 1;
  END LOOP;
  RETURN n;
END $$;

CREATE OR REPLACE FUNCTION hagane_webhook_fanout(lim int, now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  f record;
  upto bigint;
  made int := 0;
  n int;
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN 0; -- the worker's, never a request's
  END IF;
  FOR f IN SELECT * FROM webhook_fanout LOOP
    IF NOT pg_try_advisory_xact_lock(hashtextextended('hagane_webhook_fanout:' || f.enterprise_id::text, 0)) THEN
      CONTINUE;
    END IF;
    SELECT max(seq) INTO upto FROM (SELECT seq FROM events WHERE enterprise_id = f.enterprise_id AND seq > f.seq
      ORDER BY seq LIMIT lim) s;
    IF upto IS NULL THEN
      CONTINUE;
    END IF;
    INSERT INTO webhook_deliveries (webhook_id, enterprise_id, event_seq, event_id, event_type, next_attempt_at, created_at)
    SELECT h.id, e.enterprise_id, e.seq, e.id, e.type, now_at, now_at
    FROM events e
    JOIN webhooks h ON h.enterprise_id = e.enterprise_id AND h.active AND e.seq > h.from_seq
      AND (h.repo_id = e.repo_id OR (h.org_id IS NOT NULL AND h.org_id = e.org_id))
    WHERE e.enterprise_id = f.enterprise_id AND e.seq > f.seq AND e.seq <= upto
      AND hagane_event_matches(e.type, h.events) AND hagane_webhook_translates(h.format, e.type)
      AND h.created_by IS NOT NULL
      -- A confidential issue's events only go to a hook that asked for them.
      AND (e.perm <> 'repo.issues.confidential.read' OR h.confidential)
      -- An org's own event (no repo) reaches the org's hooks only: a repo
      -- hook's repo_id never equals a null one.
      AND e.perm = ANY(CASE WHEN e.repo_id IS NOT NULL THEN hagane_effective_repo_perms(h.created_by, NULL, e.repo_id)
        ELSE hagane_principal_org_perms(h.created_by, e.org_id) END)
    ON CONFLICT (webhook_id, event_id) DO NOTHING;
    GET DIAGNOSTICS n = ROW_COUNT;
    made := made + n;
    UPDATE webhook_fanout SET seq = upto WHERE enterprise_id = f.enterprise_id;
  END LOOP;
  RETURN made;
END $$;

CREATE OR REPLACE FUNCTION hagane_webhook_due(lim int, now_at timestamptz, lease interval)
RETURNS TABLE (id uuid, webhook_id uuid, attempts int, url text, secret text, event_id uuid, seq bigint, type text,
  event_at timestamptz, actor_login text, actor_kind text, on_behalf_login text, repo_id uuid, repo_full_name text, org_id uuid, org_login text,
  payload jsonb, format text)
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  -- An event may have become confidential since it was queued, or be
  -- redelivered: one its hook wouldn't be sent now isn't.
  UPDATE webhook_deliveries d SET state = 'failed', last_error = 'not sent: the issue is confidential'
  FROM webhooks h, events e
  WHERE hagane_current_principal() IS NULL AND d.state = 'pending' AND d.next_attempt_at <= now_at AND h.id = d.webhook_id
    AND e.enterprise_id = d.enterprise_id AND e.seq = d.event_seq AND e.perm = 'repo.issues.confidential.read'
    AND NOT (h.confidential AND e.perm = ANY(hagane_effective_repo_perms(h.created_by, NULL, e.repo_id)));
  WITH due AS (
    SELECT d.id FROM webhook_deliveries d JOIN webhooks h ON h.id = d.webhook_id AND h.active AND h.created_by IS NOT NULL
    WHERE hagane_current_principal() IS NULL AND d.state = 'pending' AND d.next_attempt_at <= now_at
    ORDER BY d.next_attempt_at, d.event_seq LIMIT lim
    FOR UPDATE OF d SKIP LOCKED
  ), claimed AS (
    UPDATE webhook_deliveries d SET next_attempt_at = now_at + lease FROM due WHERE d.id = due.id
    RETURNING d.id, d.webhook_id, d.attempts, d.enterprise_id, d.event_seq
  )
  SELECT c.id, c.webhook_id, c.attempts, h.url, h.secret, e.id, e.seq, e.type, e.at, e.actor_login, e.actor_kind,
    e.on_behalf_login, e.repo_id, coalesce(o.login || '/' || r.name, ''), e.org_id, coalesce(eo.login, ''), e.payload, h.format
  FROM claimed c
  JOIN webhooks h ON h.id = c.webhook_id
  JOIN events e ON e.enterprise_id = c.enterprise_id AND e.seq = c.event_seq
  LEFT JOIN repos r ON r.id = e.repo_id
  LEFT JOIN orgs o ON o.id = r.org_id
  LEFT JOIN orgs eo ON eo.id = e.org_id AND eo.personal_principal_id IS NULL
  ORDER BY e.seq
$$;

CREATE OR REPLACE FUNCTION hagane_webhook_context(did uuid) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  e events; by_ uuid; perms text[]; num bigint; i issues; p pulls; head uuid;
  out_ jsonb;
BEGIN
  PERFORM hagane_worker_only();
  SELECT ev.* INTO e FROM webhook_deliveries d JOIN events ev ON ev.enterprise_id = d.enterprise_id AND ev.seq = d.event_seq WHERE d.id = did;
  SELECT h.created_by INTO by_ FROM webhook_deliveries d JOIN webhooks h ON h.id = d.webhook_id WHERE d.id = did;
  IF by_ IS NULL OR e.repo_id IS NULL THEN
    RETURN NULL;
  END IF;
  perms := hagane_effective_repo_perms(by_, NULL, e.repo_id);
  IF NOT e.perm = ANY(perms) THEN
    RETURN NULL;
  END IF;
  out_ := jsonb_build_object('repo', hagane_webhook_repo_json(e.repo_id));
  num := coalesce(e.payload #>> '{issue,number}', e.payload #>> '{pull,number}')::bigint;
  IF num IS NULL THEN
    RETURN out_;
  END IF;
  SELECT * INTO i FROM issues WHERE repo_id = e.repo_id AND number = num;
  IF NOT FOUND THEN
    RETURN out_;
  END IF;
  -- An event from before it was confidential.
  IF i.confidential AND NOT ('repo.issues.confidential.read' = ANY(perms)
     AND EXISTS (SELECT 1 FROM webhook_deliveries d JOIN webhooks h ON h.id = d.webhook_id AND h.confidential WHERE d.id = did)) THEN
    RETURN NULL;
  END IF;
  out_ := out_ || jsonb_build_object('is_pull', i.kind = 'pull', 'issue', jsonb_strip_nulls(jsonb_build_object(
    'id', i.id, 'number', i.number, 'title', i.title, 'body', i.body, 'state', i.state, 'state_reason', i.state_reason,
    'locked', i.locked_at IS NOT NULL, 'lock_reason', i.lock_reason, 'comments', i.comments,
    'created_at', i.created_at, 'updated_at', i.updated_at, 'closed_at', i.closed_at,
    'author', hagane_webhook_person_json(i.author_id), 'closed_by', hagane_webhook_person_json(i.closed_by),
    'assignees', (SELECT coalesce(jsonb_agg(hagane_webhook_person_json(a.principal_id)), '[]') FROM issue_assignees a WHERE a.issue_id = i.id),
    'labels', (SELECT coalesce(jsonb_agg(jsonb_build_object('id', l.id, 'name', l.name, 'color', l.color, 'description', l.description)
        ORDER BY l.name), '[]') FROM issue_labels il JOIN labels l ON l.id = il.label_id WHERE il.issue_id = i.id),
    'milestone', (SELECT jsonb_build_object('id', m.id, 'title', m.title, 'description', m.description, 'state', m.state,
        'due_on', m.due_on, 'closed_at', m.closed_at, 'created_at', m.created_at, 'updated_at', m.updated_at)
      FROM milestones m WHERE m.id = i.milestone_id))));
  SELECT * INTO p FROM pulls WHERE issue_id = i.id;
  IF NOT FOUND OR NOT 'repo.pulls.read' = ANY(perms) THEN
    RETURN out_;
  END IF;
  head := CASE WHEN p.cross_repo THEN p.head_repo_id END;
  RETURN out_ || jsonb_build_object('pull', jsonb_strip_nulls(jsonb_build_object(
      'number', i.number, 'draft', p.draft, 'merged', p.merged_at IS NOT NULL, 'merged_at', p.merged_at,
      'merged_by', hagane_webhook_person_json(p.merged_by), 'merge_commit_sha', p.merge_commit_sha,
      'head', jsonb_build_object('ref', p.head_ref, 'sha', p.head_sha, 'cross_repo', p.cross_repo),
      'base', jsonb_build_object('ref', p.base_ref, 'sha', p.base_sha),
      'requested_reviewers', (SELECT coalesce(jsonb_agg(hagane_webhook_person_json(q.principal_id)), '[]')
        FROM pull_review_requests q WHERE q.issue_id = i.id))),
    'head_repo', CASE WHEN head IS NOT NULL AND cardinality(hagane_effective_repo_perms(by_, NULL, head)) > 0
      THEN hagane_webhook_repo_json(head) END);
END $$;

-- Whom an inbox tells of a thread (00103).
CREATE OR REPLACE FUNCTION hagane_reads_thread(p uuid, iid uuid, part text, part_id uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM issues i JOIN repos r ON r.id = i.repo_id AND r.deleted_at IS NULL
    JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
    WHERE i.id = iid AND i.deleted_at IS NULL AND hagane_reads_kind(hagane_effective_repo_perms(p, NULL, i.repo_id), i.kind)
      AND (NOT i.confidential OR hagane_sees_confidential(p, NULL, i.repo_id, i.id, i.author_id, i.on_behalf_of)))
$$;
-- +goose StatementEnd

DROP FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[]);
DROP FUNCTION hagane_search_docs(integer, uuid[]);
DROP FUNCTION hagane_search_scope(text[], text[]);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_search_issues(text_ text, kind_ text, state_ text, merged_ boolean, draft_ boolean,
  repos_ text[], orgs_ text[], author_ uuid, assignee_ uuid, labels_ text[], sort_ text, descending_ boolean,
  off_ integer, lim_ integer, only_ uuid[], confidential_ boolean)
RETURNS TABLE (id uuid, score float8, total integer)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ids uuid[];
  pull_ids uuid[];
BEGIN
  SELECT coalesce(array_agg(r.id), '{}'), coalesce(array_agg(r.id) FILTER (WHERE 'repo.pulls.read' = ANY(rp.perms)), '{}')
  INTO ids, pull_ids
  FROM repos r JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
  JOIN hagane_request_repos_perms(NULL) rp ON rp.repo_id = r.id
  WHERE r.deleted_at IS NULL AND 'repo.issues.read' = ANY(rp.perms)
    AND (cardinality(repos_) = 0 OR lower(o.login) || '/' || lower(r.name) = ANY(repos_))
    AND (cardinality(orgs_) = 0 OR lower(o.login) = ANY(orgs_));
  IF cardinality(ids) = 0 THEN
    RETURN;
  END IF;
  RETURN QUERY EXECUTE $q$
  WITH q AS MATERIALIZED (SELECT websearch_to_tsquery('simple', $1) AS tsq),
  matched AS (
    SELECT i.id FROM issues i
    WHERE $1 = '' AND $15 IS NULL AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
    UNION
    SELECT i.id FROM issues i
    WHERE $1 = '' AND $15 IS NOT NULL AND i.id = ANY($15) AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
    UNION
    SELECT i.id FROM issues i
    WHERE $1 <> '' AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
      AND hagane_issue_search(i.title, i.body) @@ websearch_to_tsquery('simple', $1)
    UNION
    SELECT c.issue_id FROM issue_comments c
    WHERE $1 <> '' AND c.deleted_at IS NULL AND c.repo_id = ANY($13)
      AND hagane_comment_search(c.body) @@ websearch_to_tsquery('simple', $1)
  ),
  hits AS (
    SELECT i.id, i.number, i.created_at, i.updated_at, i.comments, lower(o.login) AS owner, lower(r.name) AS name,
           CASE WHEN $1 = '' THEN 0 ELSE ts_rank(hagane_issue_search(i.title, i.body), (SELECT tsq FROM q)) END::float8 AS score
    FROM matched m
    JOIN issues i ON i.id = m.id AND i.deleted_at IS NULL AND i.repo_id = ANY($13) AND ($15 IS NULL OR i.id = ANY($15))
    JOIN repos r ON r.id = i.repo_id
    JOIN orgs o ON o.id = r.org_id
    LEFT JOIN pulls p ON p.issue_id = i.id
    WHERE (i.kind = 'issue' OR (i.repo_id = ANY($14) AND p.issue_id IS NOT NULL))
      AND (NOT i.confidential OR hagane_request_sees_confidential(i.repo_id, i.id, i.author_id, i.on_behalf_of))
      AND ($16 IS NULL OR i.confidential = $16)
      AND ($2 = '' OR i.kind = $2)
      AND ($3 = '' OR i.state = $3)
      AND ($4 IS NULL OR (p.merged_at IS NOT NULL) = $4)
      AND ($5 IS NULL OR p.draft = $5)
      AND ($6 IS NULL OR i.author_id = $6)
      AND ($7 IS NULL OR EXISTS (SELECT 1 FROM issue_assignees a WHERE a.issue_id = i.id AND a.principal_id = $7))
      AND (cardinality($8) = 0 OR (
        SELECT count(DISTINCT lower(l.name)) FROM issue_labels il JOIN labels l ON l.id = il.label_id
        WHERE il.issue_id = i.id AND lower(l.name) = ANY($8)) = cardinality($8))
  )
  SELECT h.id, h.score, (count(*) OVER ())::integer
  FROM hits h
  ORDER BY
    CASE WHEN $9 = 'best-match' THEN h.score END DESC,
    CASE WHEN $9 = 'created' AND $10 THEN h.created_at END DESC,
    CASE WHEN $9 = 'created' AND NOT $10 THEN h.created_at END ASC,
    CASE WHEN $9 = 'updated' AND $10 THEN h.updated_at END DESC,
    CASE WHEN $9 = 'updated' AND NOT $10 THEN h.updated_at END ASC,
    CASE WHEN $9 = 'comments' AND $10 THEN h.comments END DESC,
    CASE WHEN $9 = 'comments' AND NOT $10 THEN h.comments END ASC,
    h.created_at DESC, h.number DESC, h.owner, h.name
  LIMIT $12 OFFSET $11
  $q$ USING text_, kind_, state_, merged_, draft_, author_, assignee_, labels_, sort_, descending_, off_, lim_, ids, pull_ids, only_, confidential_;
END $$;

CREATE OR REPLACE FUNCTION hagane_search_docs(shard_ integer, ids uuid[])
RETURNS TABLE (id uuid, repo_id uuid, number bigint, kind text, title text, body text, comment_text text, state text,
  author_id uuid, assignees uuid[], labels text[], merged boolean, draft boolean, comments integer,
  created_at timestamptz, updated_at timestamptz, confidential boolean, on_behalf_of uuid)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n integer := (SELECT x.shards FROM search_index x);
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  SELECT i.id, i.repo_id, i.number, i.kind, i.title, left(i.body, 20000),
    coalesce((SELECT left(string_agg(left(c.body, 20000), E'\n\n' ORDER BY c.created_at, c.pos), 1000000)
              FROM issue_comments c WHERE c.issue_id = i.id AND c.deleted_at IS NULL), ''),
    i.state, i.author_id,
    ARRAY(SELECT a.principal_id FROM issue_assignees a WHERE a.issue_id = i.id),
    ARRAY(SELECT lower(l.name) FROM issue_labels il JOIN labels l ON l.id = il.label_id WHERE il.issue_id = i.id),
    p.merged_at IS NOT NULL, coalesce(p.draft, false), i.comments, i.created_at, i.updated_at, i.confidential, i.on_behalf_of
  FROM issues i LEFT JOIN pulls p ON p.issue_id = i.id
  WHERE i.id = ANY(ids) AND i.deleted_at IS NULL AND (i.kind = 'issue' OR p.issue_id IS NOT NULL)
    AND hagane_search_shard(i.repo_id, n) = shard_;
END $$;

CREATE OR REPLACE FUNCTION hagane_search_scope(repos_ text[], orgs_ text[]) RETURNS TABLE (repo_id uuid, pulls boolean, confidential boolean, authored boolean, assigned boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT r.id, 'repo.pulls.read' = ANY(rp.perms), 'repo.issues.confidential.read' = ANY(rp.perms),
    hagane_own_confidential(hagane_current_principal(), hagane_current_credential(), r.id, false),
    hagane_own_confidential(hagane_current_principal(), hagane_current_credential(), r.id, true)
  FROM repos r JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
  JOIN hagane_request_repos_perms(NULL) rp ON rp.repo_id = r.id
  WHERE r.deleted_at IS NULL AND 'repo.issues.read' = ANY(rp.perms)
    AND (cardinality(repos_) = 0 OR lower(o.login) || '/' || lower(r.name) = ANY(repos_))
    AND (cardinality(orgs_) = 0 OR lower(o.login) = ANY(orgs_))
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[], boolean), hagane_search_docs(integer, uuid[]),
  hagane_search_scope(text[], text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[], boolean), hagane_search_docs(integer, uuid[]),
  hagane_search_scope(text[], text[]) TO hagane_app;

-- +goose Down
-- Without the flag every reader of the repo would see them.
-- +goose StatementBegin
DO $$ BEGIN
  IF EXISTS (SELECT 1 FROM issues WHERE confidential) THEN
    RAISE EXCEPTION 'there are confidential issues: delete them or make them public before going back';
  END IF;
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_search_scope(text[], text[]);
DROP FUNCTION hagane_search_docs(integer, uuid[]);
DROP FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[], boolean);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_search_issues(text_ text, kind_ text, state_ text, merged_ boolean, draft_ boolean,
  repos_ text[], orgs_ text[], author_ uuid, assignee_ uuid, labels_ text[], sort_ text, descending_ boolean,
  off_ integer, lim_ integer, only_ uuid[])
RETURNS TABLE (id uuid, score float8, total integer)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ids uuid[];
  pull_ids uuid[];
BEGIN
  SELECT coalesce(array_agg(r.id), '{}'), coalesce(array_agg(r.id) FILTER (WHERE 'repo.pulls.read' = ANY(rp.perms)), '{}')
  INTO ids, pull_ids
  FROM repos r JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
  JOIN hagane_request_repos_perms(NULL) rp ON rp.repo_id = r.id
  WHERE r.deleted_at IS NULL AND 'repo.issues.read' = ANY(rp.perms)
    AND (cardinality(repos_) = 0 OR lower(o.login) || '/' || lower(r.name) = ANY(repos_))
    AND (cardinality(orgs_) = 0 OR lower(o.login) = ANY(orgs_));
  IF cardinality(ids) = 0 THEN
    RETURN;
  END IF;
  RETURN QUERY EXECUTE $q$
  WITH q AS MATERIALIZED (SELECT websearch_to_tsquery('simple', $1) AS tsq),
  matched AS (
    SELECT i.id FROM issues i
    WHERE $1 = '' AND $15 IS NULL AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
    UNION
    SELECT i.id FROM issues i
    WHERE $1 = '' AND $15 IS NOT NULL AND i.id = ANY($15) AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
    UNION
    SELECT i.id FROM issues i
    WHERE $1 <> '' AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
      AND hagane_issue_search(i.title, i.body) @@ websearch_to_tsquery('simple', $1)
    UNION
    SELECT c.issue_id FROM issue_comments c
    WHERE $1 <> '' AND c.deleted_at IS NULL AND c.repo_id = ANY($13)
      AND hagane_comment_search(c.body) @@ websearch_to_tsquery('simple', $1)
  ),
  hits AS (
    SELECT i.id, i.number, i.created_at, i.updated_at, i.comments, lower(o.login) AS owner, lower(r.name) AS name,
           CASE WHEN $1 = '' THEN 0 ELSE ts_rank(hagane_issue_search(i.title, i.body), (SELECT tsq FROM q)) END::float8 AS score
    FROM matched m
    JOIN issues i ON i.id = m.id AND i.deleted_at IS NULL AND i.repo_id = ANY($13) AND ($15 IS NULL OR i.id = ANY($15))
    JOIN repos r ON r.id = i.repo_id
    JOIN orgs o ON o.id = r.org_id
    LEFT JOIN pulls p ON p.issue_id = i.id
    WHERE (i.kind = 'issue' OR (i.repo_id = ANY($14) AND p.issue_id IS NOT NULL))
      AND ($2 = '' OR i.kind = $2)
      AND ($3 = '' OR i.state = $3)
      AND ($4 IS NULL OR (p.merged_at IS NOT NULL) = $4)
      AND ($5 IS NULL OR p.draft = $5)
      AND ($6 IS NULL OR i.author_id = $6)
      AND ($7 IS NULL OR EXISTS (SELECT 1 FROM issue_assignees a WHERE a.issue_id = i.id AND a.principal_id = $7))
      AND (cardinality($8) = 0 OR (
        SELECT count(DISTINCT lower(l.name)) FROM issue_labels il JOIN labels l ON l.id = il.label_id
        WHERE il.issue_id = i.id AND lower(l.name) = ANY($8)) = cardinality($8))
  )
  SELECT h.id, h.score, (count(*) OVER ())::integer
  FROM hits h
  ORDER BY
    CASE WHEN $9 = 'best-match' THEN h.score END DESC,
    CASE WHEN $9 = 'created' AND $10 THEN h.created_at END DESC,
    CASE WHEN $9 = 'created' AND NOT $10 THEN h.created_at END ASC,
    CASE WHEN $9 = 'updated' AND $10 THEN h.updated_at END DESC,
    CASE WHEN $9 = 'updated' AND NOT $10 THEN h.updated_at END ASC,
    CASE WHEN $9 = 'comments' AND $10 THEN h.comments END DESC,
    CASE WHEN $9 = 'comments' AND NOT $10 THEN h.comments END ASC,
    h.created_at DESC, h.number DESC, h.owner, h.name
  LIMIT $12 OFFSET $11
  $q$ USING text_, kind_, state_, merged_, draft_, author_, assignee_, labels_, sort_, descending_, off_, lim_, ids, pull_ids, only_;
END $$;

CREATE OR REPLACE FUNCTION hagane_search_docs(shard_ integer, ids uuid[])
RETURNS TABLE (id uuid, repo_id uuid, number bigint, kind text, title text, body text, comment_text text, state text,
  author_id uuid, assignees uuid[], labels text[], merged boolean, draft boolean, comments integer,
  created_at timestamptz, updated_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n integer := (SELECT x.shards FROM search_index x);
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  SELECT i.id, i.repo_id, i.number, i.kind, i.title, left(i.body, 20000),
    coalesce((SELECT left(string_agg(left(c.body, 20000), E'\n\n' ORDER BY c.created_at, c.pos), 1000000)
              FROM issue_comments c WHERE c.issue_id = i.id AND c.deleted_at IS NULL), ''),
    i.state, i.author_id,
    ARRAY(SELECT a.principal_id FROM issue_assignees a WHERE a.issue_id = i.id),
    ARRAY(SELECT lower(l.name) FROM issue_labels il JOIN labels l ON l.id = il.label_id WHERE il.issue_id = i.id),
    p.merged_at IS NOT NULL, coalesce(p.draft, false), i.comments, i.created_at, i.updated_at
  FROM issues i LEFT JOIN pulls p ON p.issue_id = i.id
  WHERE i.id = ANY(ids) AND i.deleted_at IS NULL AND (i.kind = 'issue' OR p.issue_id IS NOT NULL)
    AND hagane_search_shard(i.repo_id, n) = shard_;
END $$;

CREATE OR REPLACE FUNCTION hagane_search_scope(repos_ text[], orgs_ text[]) RETURNS TABLE (repo_id uuid, pulls boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT r.id, 'repo.pulls.read' = ANY(rp.perms)
  FROM repos r JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
  JOIN hagane_request_repos_perms(NULL) rp ON rp.repo_id = r.id
  WHERE r.deleted_at IS NULL AND 'repo.issues.read' = ANY(rp.perms)
    AND (cardinality(repos_) = 0 OR lower(o.login) || '/' || lower(r.name) = ANY(repos_))
    AND (cardinality(orgs_) = 0 OR lower(o.login) = ANY(orgs_))
$$;

CREATE OR REPLACE FUNCTION hagane_effective_repo_perms(p uuid, c uuid, rid uuid) RETURNS text[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  perms text[];
  cred credentials;
BEGIN
  IF c IS NULL THEN
    RETURN hagane_principal_repo_perms(p, rid);
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND THEN
    RETURN '{}';
  END IF;
  IF cred.task_id IS NOT NULL THEN
    perms := coalesce(hagane_visibility_repo_perms(p, rid), '{}');
    IF rid = ANY(cred.repo_ids) AND EXISTS (SELECT 1 FROM job_tasks t WHERE t.id = cred.task_id AND t.status = 'running') THEN
      perms := ARRAY(SELECT DISTINCT unnest(perms || cred.permissions) ORDER BY 1);
    END IF;
    RETURN perms;
  END IF;
  perms := hagane_principal_repo_perms(p, rid);
  IF cred.repo_ids IS NOT NULL AND NOT rid = ANY(cred.repo_ids) THEN
    perms := hagane_visibility_repo_perms(p, rid);
  END IF;
  IF NOT hagane_sso_satisfied(p, c, (SELECT org_id FROM repos WHERE id = rid)) THEN
    perms := hagane_intersect(perms, coalesce(hagane_visibility_repo_perms(p, rid), '{}'));
  END IF;
  IF cred.permissions IS NOT NULL THEN
    perms := hagane_intersect(perms, cred.permissions);
  END IF;
  RETURN perms;
END $$;

CREATE OR REPLACE FUNCTION hagane_effective_repos_perms(p uuid, c uuid, rids uuid[]) RETURNS TABLE (repo_id uuid, perms text[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE
  cred credentials;
  running boolean;
BEGIN
  IF c IS NULL THEN
    RETURN QUERY SELECT x.repo_id, x.perms FROM hagane_principal_repos_perms(p, rids) x;
    RETURN;
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND THEN
    RETURN QUERY SELECT r.id, '{}'::text[] FROM repos r WHERE rids IS NULL OR r.id = ANY(rids);
    RETURN;
  END IF;
  IF cred.task_id IS NOT NULL THEN
    running := EXISTS (SELECT 1 FROM job_tasks t WHERE t.id = cred.task_id AND t.status = 'running');
    RETURN QUERY SELECT v.repo_id,
      CASE WHEN v.repo_id = ANY(cred.repo_ids) AND running
           THEN ARRAY(SELECT DISTINCT unnest(v.perms || cred.permissions) ORDER BY 1) ELSE v.perms END
      FROM hagane_visibility_repos_perms(p, rids) v;
    RETURN;
  END IF;
  RETURN QUERY
  WITH pp AS (SELECT * FROM hagane_principal_repos_perms(p, rids)),
  vis AS (SELECT * FROM hagane_visibility_repos_perms(p, rids)),
  rs AS (SELECT r.id, r.org_id FROM repos r WHERE rids IS NULL OR r.id = ANY(rids)),
  sso AS (SELECT o.org_id, hagane_sso_satisfied(p, c, o.org_id) AS ok FROM (SELECT DISTINCT org_id FROM rs) o),
  narrowed AS (
    SELECT pp.repo_id,
           CASE WHEN cred.repo_ids IS NOT NULL AND NOT pp.repo_id = ANY(cred.repo_ids) THEN vis.perms ELSE pp.perms END AS perms,
           vis.perms AS vperms, rs.org_id
    FROM pp JOIN vis ON vis.repo_id = pp.repo_id JOIN rs ON rs.id = pp.repo_id
  ),
  sso_capped AS (
    SELECT n.repo_id, CASE WHEN s.ok IS FALSE THEN hagane_intersect(n.perms, n.vperms) ELSE n.perms END AS perms
    FROM narrowed n LEFT JOIN sso s ON s.org_id = n.org_id
  )
  SELECT s.repo_id, CASE WHEN cred.permissions IS NOT NULL THEN hagane_intersect(s.perms, cred.permissions) ELSE s.perms END
  FROM sso_capped s;
END $$;

CREATE OR REPLACE FUNCTION hagane_ref_links(rid uuid, owners text[], names text[], numbers bigint[])
RETURNS TABLE (ord bigint, owner text, repo text, number bigint, kind text, title text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH t AS (SELECT * FROM hagane_ref_targets(rid, owners, names, numbers)),
  pm AS (SELECT * FROM hagane_request_repos_perms(ARRAY(SELECT DISTINCT repo_id FROM t)))
  SELECT t.ord, o.login, r.name, i.number, i.kind, i.title
  FROM t JOIN pm ON pm.repo_id = t.repo_id AND hagane_reads_kind(pm.perms, t.kind)
  JOIN issues i ON i.id = t.issue_id JOIN repos r ON r.id = t.repo_id JOIN orgs o ON o.id = r.org_id
$$;

CREATE OR REPLACE FUNCTION hagane_set_issue_refs(src uuid, comment_ uuid, review_ uuid, line_ uuid, owners text[], names text[], numbers bigint[], closing boolean[], now_at timestamptz)
RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE sr uuid; perms text[]; part uuid := coalesce(comment_, review_, line_);
BEGIN
  SELECT i.repo_id INTO sr FROM issues i WHERE i.id = src;
  perms := hagane_request_repo_perms(sr);
  IF sr IS NULL OR hagane_current_principal() IS NULL
     OR NOT ('repo.issues.create' = ANY(perms) OR 'repo.pulls.create' = ANY(perms))
     OR (comment_ IS NOT NULL AND NOT EXISTS (SELECT 1 FROM issue_comments c WHERE c.id = comment_ AND c.issue_id = src))
     OR (review_ IS NOT NULL AND NOT EXISTS (SELECT 1 FROM pull_reviews v WHERE v.id = review_ AND v.issue_id = src AND v.state <> 'pending'))
     OR (line_ IS NOT NULL AND NOT EXISTS (SELECT 1 FROM pull_review_comments l WHERE l.id = line_ AND l.issue_id = src AND NOT l.pending)) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  DELETE FROM issue_refs x WHERE x.source_issue = src AND coalesce(x.source_comment, x.source_review, x.source_line) IS NOT DISTINCT FROM part
    AND NOT x.target_issue IN (SELECT t.issue_id FROM hagane_ref_targets(sr, owners, names, numbers) t);
  INSERT INTO issue_refs (source_issue, source_comment, source_review, source_line, target_issue, actor_id, closes, at)
  SELECT src, comment_, review_, line_, t.issue_id, hagane_current_principal(), part IS NULL AND bool_or(closing[t.ord]), now_at
  FROM hagane_ref_targets(sr, owners, names, numbers) t
  WHERE t.issue_id <> src
    AND (EXISTS (SELECT 1 FROM issue_refs x WHERE x.source_issue = src AND coalesce(x.source_comment, x.source_review, x.source_line) IS NOT DISTINCT FROM part AND x.target_issue = t.issue_id)
      OR hagane_reads_kind(hagane_request_repo_perms(t.repo_id), t.kind))
  GROUP BY t.issue_id
  ORDER BY min(t.ord)
  ON CONFLICT (source_issue, coalesce(source_comment, source_review, source_line, '00000000-0000-0000-0000-000000000000'), target_issue)
  DO UPDATE SET closes = excluded.closes;
END $$;

CREATE OR REPLACE FUNCTION hagane_issue_referrers(target uuid)
RETURNS TABLE (id uuid, at timestamptz, pos bigint, actor_id uuid, data jsonb)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH x AS (
    SELECT DISTINCT ON (f.source_issue) f.*, s.repo_id AS srepo, s.number, s.title, s.kind, s.state
    FROM issue_refs f JOIN issues s ON s.id = f.source_issue AND s.deleted_at IS NULL
    LEFT JOIN issue_comments c ON c.id = f.source_comment
    LEFT JOIN pull_review_comments l ON l.id = f.source_line
    WHERE f.target_issue = target AND c.deleted_at IS NULL AND l.deleted_at IS NULL
      AND 'repo.issues.read' = ANY(hagane_request_repo_perms((SELECT i.repo_id FROM issues i WHERE i.id = target)))
    ORDER BY f.source_issue, f.at, f.pos
  ),
  pm AS (SELECT * FROM hagane_request_repos_perms(ARRAY(SELECT DISTINCT srepo FROM x)))
  SELECT x.id, x.at, x.pos, x.actor_id, jsonb_strip_nulls(jsonb_build_object('repository', o.login || '/' || r.name, 'number', x.number,
    'title', x.title, 'state', x.state, 'pull_request', x.kind = 'pull', 'merged', p.merged_at IS NOT NULL, 'comment_id', x.source_comment,
    'review_id', x.source_review, 'review_comment_id', x.source_line))
  FROM x JOIN pm ON pm.repo_id = x.srepo AND hagane_reads_kind(pm.perms, x.kind)
  JOIN repos r ON r.id = x.srepo AND r.deleted_at IS NULL JOIN orgs o ON o.id = r.org_id
  LEFT JOIN pulls p ON p.issue_id = x.source_issue
$$;

CREATE OR REPLACE FUNCTION hagane_closing_links(iid uuid)
RETURNS TABLE (repository text, number bigint, title text, state text, kind text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH x AS (
    SELECT c.issue_id FROM hagane_pull_closing(iid) c
    UNION
    SELECT f.source_issue FROM issue_refs f JOIN issues s ON s.id = f.source_issue AND s.kind = 'pull' AND s.state = 'open' AND s.deleted_at IS NULL
    WHERE f.target_issue = iid AND f.closes
      AND EXISTS (SELECT 1 FROM hagane_pull_closing(f.source_issue) c WHERE c.issue_id = iid)
  ),
  i AS (SELECT s.* FROM issues s JOIN x ON x.issue_id = s.id),
  pm AS (SELECT * FROM hagane_request_repos_perms(ARRAY(SELECT DISTINCT repo_id FROM i)))
  SELECT o.login || '/' || r.name, i.number, i.title, i.state, i.kind
  FROM i JOIN pm ON pm.repo_id = i.repo_id AND hagane_reads_kind(pm.perms, i.kind)
  JOIN repos r ON r.id = i.repo_id JOIN orgs o ON o.id = r.org_id
  ORDER BY 1, 2
$$;

CREATE OR REPLACE FUNCTION hagane_close_issues(p uuid, c uuid, pull uuid, rid uuid, numbers bigint[], via jsonb, now_at timestamptz)
RETURNS TABLE (issue_id uuid, repo_id uuid, number bigint, title text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE i issues; perms text[]; behalf uuid;
BEGIN
  SELECT on_behalf_of INTO behalf FROM principals WHERE id = p AND deleted_at IS NULL;
  IF NOT FOUND THEN RETURN; END IF;
  FOR i IN
    SELECT s.* FROM issues s JOIN repos r ON r.id = s.repo_id AND NOT r.archived AND r.deleted_at IS NULL
    WHERE s.kind = 'issue' AND s.state = 'open' AND s.deleted_at IS NULL
      AND (s.id IN (SELECT x.issue_id FROM hagane_pull_closing(pull) x) OR (s.repo_id = rid AND s.number = ANY(numbers)))
    ORDER BY s.id FOR UPDATE OF s
  LOOP
    perms := hagane_effective_repo_perms(p, c, i.repo_id);
    CONTINUE WHEN NOT ('repo.issues.read' = ANY(perms) AND 'repo.issues.create' = ANY(perms));
    CONTINUE WHEN NOT ('repo.issues.triage' = ANY(perms) OR i.author_id IS NOT DISTINCT FROM p OR i.on_behalf_of IS NOT DISTINCT FROM p);
    UPDATE issues s SET state = 'closed', state_reason = 'completed', closed_at = now_at, closed_by = p, updated_at = now_at WHERE s.id = i.id;
    INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, on_behalf_of, data, at)
    VALUES (i.id, i.repo_id, 'closed', p, behalf,
      jsonb_build_object('state_reason', 'completed') || CASE WHEN i.repo_id = rid THEN via ELSE '{}'::jsonb END, now_at);
    issue_id := i.id; repo_id := i.repo_id; number := i.number; title := i.title;
    RETURN NEXT;
  END LOOP;
END $$;

CREATE OR REPLACE FUNCTION hagane_worker_close_issues(actor uuid, pull uuid, rid uuid, numbers bigint[], via jsonb, op text, now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x record; n int := 0;
BEGIN
  PERFORM hagane_worker_only();
  FOR x IN SELECT * FROM hagane_close_issues(actor, NULL, pull, rid, numbers, via, now_at) LOOP
    PERFORM hagane_worker_audit(x.repo_id, 'issue.updated', op, actor, 'issue:' || x.issue_id,
      jsonb_build_object('number', x.number, 'changed', jsonb_build_array('issue.closed')) || via, now_at);
    PERFORM hagane_push_event(x.repo_id, 'issue.closed', 'repo.issues.read', actor,
      jsonb_build_object('issue', jsonb_build_object('id', x.issue_id, 'number', x.number, 'title', x.title)), now_at);
    n := n + 1;
  END LOOP;
  RETURN n;
END $$;

CREATE OR REPLACE FUNCTION hagane_webhook_fanout(lim int, now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  f record;
  upto bigint;
  made int := 0;
  n int;
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN 0; -- the worker's, never a request's
  END IF;
  FOR f IN SELECT * FROM webhook_fanout LOOP
    IF NOT pg_try_advisory_xact_lock(hashtextextended('hagane_webhook_fanout:' || f.enterprise_id::text, 0)) THEN
      CONTINUE;
    END IF;
    SELECT max(seq) INTO upto FROM (SELECT seq FROM events WHERE enterprise_id = f.enterprise_id AND seq > f.seq
      ORDER BY seq LIMIT lim) s;
    IF upto IS NULL THEN
      CONTINUE;
    END IF;
    INSERT INTO webhook_deliveries (webhook_id, enterprise_id, event_seq, event_id, event_type, next_attempt_at, created_at)
    SELECT h.id, e.enterprise_id, e.seq, e.id, e.type, now_at, now_at
    FROM events e
    JOIN webhooks h ON h.enterprise_id = e.enterprise_id AND h.active AND e.seq > h.from_seq
      AND (h.repo_id = e.repo_id OR (h.org_id IS NOT NULL AND h.org_id = e.org_id))
    WHERE e.enterprise_id = f.enterprise_id AND e.seq > f.seq AND e.seq <= upto
      AND hagane_event_matches(e.type, h.events) AND hagane_webhook_translates(h.format, e.type)
      AND h.created_by IS NOT NULL
      -- An org's own event (no repo) reaches the org's hooks only: a repo
      -- hook's repo_id never equals a null one.
      AND e.perm = ANY(CASE WHEN e.repo_id IS NOT NULL THEN hagane_effective_repo_perms(h.created_by, NULL, e.repo_id)
        ELSE hagane_principal_org_perms(h.created_by, e.org_id) END)
    ON CONFLICT (webhook_id, event_id) DO NOTHING;
    GET DIAGNOSTICS n = ROW_COUNT;
    made := made + n;
    UPDATE webhook_fanout SET seq = upto WHERE enterprise_id = f.enterprise_id;
  END LOOP;
  RETURN made;
END $$;

CREATE OR REPLACE FUNCTION hagane_webhook_due(lim int, now_at timestamptz, lease interval)
RETURNS TABLE (id uuid, webhook_id uuid, attempts int, url text, secret text, event_id uuid, seq bigint, type text,
  event_at timestamptz, actor_login text, actor_kind text, on_behalf_login text, repo_id uuid, repo_full_name text, org_id uuid, org_login text,
  payload jsonb, format text)
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH due AS (
    SELECT d.id FROM webhook_deliveries d JOIN webhooks h ON h.id = d.webhook_id AND h.active AND h.created_by IS NOT NULL
    WHERE hagane_current_principal() IS NULL AND d.state = 'pending' AND d.next_attempt_at <= now_at
    ORDER BY d.next_attempt_at, d.event_seq LIMIT lim
    FOR UPDATE OF d SKIP LOCKED
  ), claimed AS (
    UPDATE webhook_deliveries d SET next_attempt_at = now_at + lease FROM due WHERE d.id = due.id
    RETURNING d.id, d.webhook_id, d.attempts, d.enterprise_id, d.event_seq
  )
  SELECT c.id, c.webhook_id, c.attempts, h.url, h.secret, e.id, e.seq, e.type, e.at, e.actor_login, e.actor_kind,
    e.on_behalf_login, e.repo_id, coalesce(o.login || '/' || r.name, ''), e.org_id, coalesce(eo.login, ''), e.payload, h.format
  FROM claimed c
  JOIN webhooks h ON h.id = c.webhook_id
  JOIN events e ON e.enterprise_id = c.enterprise_id AND e.seq = c.event_seq
  LEFT JOIN repos r ON r.id = e.repo_id
  LEFT JOIN orgs o ON o.id = r.org_id
  LEFT JOIN orgs eo ON eo.id = e.org_id AND eo.personal_principal_id IS NULL
  ORDER BY e.seq
$$;

CREATE OR REPLACE FUNCTION hagane_webhook_context(did uuid) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  e events; by_ uuid; perms text[]; num bigint; i issues; p pulls; head uuid;
  out_ jsonb;
BEGIN
  PERFORM hagane_worker_only();
  SELECT ev.* INTO e FROM webhook_deliveries d JOIN events ev ON ev.enterprise_id = d.enterprise_id AND ev.seq = d.event_seq WHERE d.id = did;
  SELECT h.created_by INTO by_ FROM webhook_deliveries d JOIN webhooks h ON h.id = d.webhook_id WHERE d.id = did;
  IF by_ IS NULL OR e.repo_id IS NULL THEN
    RETURN NULL;
  END IF;
  perms := hagane_effective_repo_perms(by_, NULL, e.repo_id);
  IF NOT e.perm = ANY(perms) THEN
    RETURN NULL;
  END IF;
  out_ := jsonb_build_object('repo', hagane_webhook_repo_json(e.repo_id));
  num := coalesce(e.payload #>> '{issue,number}', e.payload #>> '{pull,number}')::bigint;
  IF num IS NULL THEN
    RETURN out_;
  END IF;
  SELECT * INTO i FROM issues WHERE repo_id = e.repo_id AND number = num;
  IF NOT FOUND THEN
    RETURN out_;
  END IF;
  out_ := out_ || jsonb_build_object('is_pull', i.kind = 'pull', 'issue', jsonb_strip_nulls(jsonb_build_object(
    'id', i.id, 'number', i.number, 'title', i.title, 'body', i.body, 'state', i.state, 'state_reason', i.state_reason,
    'locked', i.locked_at IS NOT NULL, 'lock_reason', i.lock_reason, 'comments', i.comments,
    'created_at', i.created_at, 'updated_at', i.updated_at, 'closed_at', i.closed_at,
    'author', hagane_webhook_person_json(i.author_id), 'closed_by', hagane_webhook_person_json(i.closed_by),
    'assignees', (SELECT coalesce(jsonb_agg(hagane_webhook_person_json(a.principal_id)), '[]') FROM issue_assignees a WHERE a.issue_id = i.id),
    'labels', (SELECT coalesce(jsonb_agg(jsonb_build_object('id', l.id, 'name', l.name, 'color', l.color, 'description', l.description)
        ORDER BY l.name), '[]') FROM issue_labels il JOIN labels l ON l.id = il.label_id WHERE il.issue_id = i.id),
    'milestone', (SELECT jsonb_build_object('id', m.id, 'title', m.title, 'description', m.description, 'state', m.state,
        'due_on', m.due_on, 'closed_at', m.closed_at, 'created_at', m.created_at, 'updated_at', m.updated_at)
      FROM milestones m WHERE m.id = i.milestone_id))));
  SELECT * INTO p FROM pulls WHERE issue_id = i.id;
  IF NOT FOUND OR NOT 'repo.pulls.read' = ANY(perms) THEN
    RETURN out_;
  END IF;
  head := CASE WHEN p.cross_repo THEN p.head_repo_id END;
  RETURN out_ || jsonb_build_object('pull', jsonb_strip_nulls(jsonb_build_object(
      'number', i.number, 'draft', p.draft, 'merged', p.merged_at IS NOT NULL, 'merged_at', p.merged_at,
      'merged_by', hagane_webhook_person_json(p.merged_by), 'merge_commit_sha', p.merge_commit_sha,
      'head', jsonb_build_object('ref', p.head_ref, 'sha', p.head_sha, 'cross_repo', p.cross_repo),
      'base', jsonb_build_object('ref', p.base_ref, 'sha', p.base_sha),
      'requested_reviewers', (SELECT coalesce(jsonb_agg(hagane_webhook_person_json(q.principal_id)), '[]')
        FROM pull_review_requests q WHERE q.issue_id = i.id))),
    'head_repo', CASE WHEN head IS NOT NULL AND cardinality(hagane_effective_repo_perms(by_, NULL, head)) > 0
      THEN hagane_webhook_repo_json(head) END);
END $$;

CREATE OR REPLACE FUNCTION hagane_reads_thread(p uuid, iid uuid, part text, part_id uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM issues i JOIN repos r ON r.id = i.repo_id AND r.deleted_at IS NULL
    JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
    WHERE i.id = iid AND i.deleted_at IS NULL AND hagane_reads_kind(hagane_effective_repo_perms(p, NULL, i.repo_id), i.kind))
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[]), hagane_search_docs(integer, uuid[]),
  hagane_search_scope(text[], text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[]), hagane_search_docs(integer, uuid[]),
  hagane_search_scope(text[], text[]) TO hagane_app;
DROP POLICY issues_read ON issues;
CREATE POLICY issues_read ON issues FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)));
DROP POLICY issues_update ON issues;
CREATE POLICY issues_update ON issues FOR UPDATE TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)));
DROP POLICY issue_comments_read ON issue_comments;
CREATE POLICY issue_comments_read ON issue_comments FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)));
DROP POLICY issue_comments_update ON issue_comments;
CREATE POLICY issue_comments_update ON issue_comments FOR UPDATE TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)));
DROP POLICY issue_events_read ON issue_events;
CREATE POLICY issue_events_read ON issue_events FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)));
DROP POLICY reactions_read ON reactions;
CREATE POLICY reactions_read ON reactions FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)));
DROP FUNCTION hagane_hide_issue_events(uuid);
DROP FUNCTION hagane_issue_event_perm(boolean);
DROP FUNCTION hagane_sees_issue(uuid);
DROP FUNCTION hagane_request_sees_confidential(uuid, uuid, uuid, uuid);
DROP FUNCTION hagane_sees_confidential(uuid, uuid, uuid, uuid, uuid, uuid);
DROP FUNCTION hagane_own_confidential(uuid, uuid, uuid, boolean);
ALTER TABLE webhooks DROP COLUMN confidential;
ALTER TABLE issues DROP CONSTRAINT issues_confidential_kind, DROP COLUMN confidential;
