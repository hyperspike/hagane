-- +goose Up
-- Abuse reports, hidden comments and org blocks
-- (docs/design/impersonation-and-abuse.md). A report is routed to its
-- repo's maintainers (repo.issues.triage) or to the enterprise's admins
-- (enterprise.abuse.*), and decided once; deciding it may act on what it's
-- about. Times are the server's clock.

-- A comment shown collapsed, for a reason; anyone who reads it can open it.
CREATE TABLE hidden_comments (
  comment_id uuid PRIMARY KEY REFERENCES issue_comments(id) ON DELETE CASCADE,
  repo_id    uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  reason     text NOT NULL CHECK (reason IN ('spam', 'abuse', 'off_topic', 'outdated', 'duplicate', 'resolved')),
  hidden_by  uuid REFERENCES principals(id) ON DELETE SET NULL,
  hidden_at  timestamptz NOT NULL
);
CREATE INDEX hidden_comments_repo ON hidden_comments (repo_id);
-- Read where the comment is read.
ALTER TABLE hidden_comments ENABLE ROW LEVEL SECURITY;
CREATE POLICY hidden_comments_read ON hidden_comments FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM issue_comments c WHERE c.id = hidden_comments.comment_id));
GRANT SELECT ON hidden_comments TO hagane_app;

-- Someone blocked from an org: every write of theirs there is refused.
CREATE TABLE org_blocks (
  org_id        uuid NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
  principal_id  uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
  enterprise_id uuid NOT NULL REFERENCES enterprises(id) ON DELETE CASCADE,
  reason        text NOT NULL DEFAULT '' CHECK (length(reason) <= 1024),
  blocked_by    uuid REFERENCES principals(id) ON DELETE SET NULL,
  created_at    timestamptz NOT NULL,
  PRIMARY KEY (org_id, principal_id)
);
CREATE INDEX org_blocks_principal ON org_blocks (principal_id);
ALTER TABLE org_blocks ENABLE ROW LEVEL SECURITY;
CREATE POLICY org_blocks_read ON org_blocks FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise() AND 'org.members.write' = ANY(hagane_request_org_perms(org_id)));
GRANT SELECT ON org_blocks TO hagane_app;

CREATE TABLE abuse_reports (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL REFERENCES enterprises(id) ON DELETE CASCADE,
  reporter_id   uuid REFERENCES principals(id) ON DELETE SET NULL,
  target_kind   text NOT NULL CHECK (target_kind IN ('repo', 'issue', 'comment', 'user', 'package')),
  -- What it's about; each goes NULL when that is purged, and the label
  -- and excerpt stay.
  repo_id       uuid REFERENCES repos(id) ON DELETE SET NULL,
  org_id        uuid REFERENCES orgs(id) ON DELETE SET NULL,
  issue_id      uuid REFERENCES issues(id) ON DELETE SET NULL,
  comment_id    uuid REFERENCES issue_comments(id) ON DELETE SET NULL,
  package_id    uuid REFERENCES packages(id) ON DELETE SET NULL,
  package       text NOT NULL DEFAULT '',
  -- Whom: the content's author, or the person reported.
  subject_id    uuid REFERENCES principals(id) ON DELETE SET NULL,
  -- One open report per reporter per target.
  target_key    text NOT NULL,
  target_label  text NOT NULL CHECK (length(target_label) <= 512),
  excerpt       text NOT NULL DEFAULT '' CHECK (length(excerpt) <= 4000),
  category      text NOT NULL CHECK (category IN ('spam', 'malware', 'abuse', 'off_topic', 'sensitive_data', 'copyright', 'tos', 'other')),
  details       text NOT NULL DEFAULT '' CHECK (length(details) <= 2000),
  route         text NOT NULL CHECK (route IN ('maintainers', 'admins')),
  state         text NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'resolved', 'dismissed')),
  action        text NOT NULL DEFAULT 'none' CHECK (action IN ('none', 'hide', 'lock', 'block', 'suspend')),
  note          text NOT NULL DEFAULT '' CHECK (length(note) <= 2000),
  created_at    timestamptz NOT NULL,
  escalated_by  uuid REFERENCES principals(id) ON DELETE SET NULL,
  escalated_at  timestamptz,
  decided_by    uuid REFERENCES principals(id) ON DELETE SET NULL,
  decided_at    timestamptz,
  CHECK ((state = 'open') = (decided_at IS NULL)),
  CHECK (state = 'resolved' OR action = 'none'),
  CHECK (category <> 'other' OR details <> '')
);
CREATE INDEX abuse_reports_enterprise ON abuse_reports (enterprise_id, created_at DESC);
CREATE INDEX abuse_reports_repo ON abuse_reports (repo_id, created_at DESC) WHERE route = 'maintainers';
CREATE INDEX abuse_reports_reporter ON abuse_reports (reporter_id, created_at DESC);
CREATE UNIQUE INDEX abuse_reports_one_open ON abuse_reports (reporter_id, target_key) WHERE state = 'open';

-- Whether the request's principal triages report r as a maintainer.
-- +goose StatementBegin
CREATE FUNCTION hagane_abuse_maintains(r abuse_reports) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT r.route = 'maintainers' AND r.repo_id IS NOT NULL
    AND 'repo.issues.triage' = ANY(hagane_request_repo_perms(r.repo_id))
    AND (r.issue_id IS NULL OR hagane_sees_issue(r.issue_id))
    AND (r.comment_id IS NULL OR hagane_sees_comment(r.comment_id))
$$;
-- +goose StatementEnd

-- Read by its reporter, its route's maintainers while they read its
-- thread, and the enterprise's admins. Its subject never does. Written
-- only through the functions below.
ALTER TABLE abuse_reports ENABLE ROW LEVEL SECURITY;
CREATE POLICY abuse_reports_read ON abuse_reports FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise() AND (reporter_id = hagane_current_principal()
    OR 'enterprise.abuse.read' = ANY(hagane_request_enterprise_perms(enterprise_id))
    OR hagane_abuse_maintains(abuse_reports)));
GRANT SELECT ON abuse_reports TO hagane_app;

-- +goose StatementBegin
-- Whether the request's principal, or the person its agent acts for, is
-- blocked from org oid.
CREATE FUNCTION hagane_blocked_in_org(oid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM org_blocks b JOIN principals p ON p.id = hagane_current_principal()
    WHERE b.org_id = oid AND (b.principal_id = p.id OR b.principal_id = p.on_behalf_of))
$$;

-- Hide comment cid for reason_, as the request's principal, unchecked:
-- the callers check.
CREATE FUNCTION hagane_comment_hide_as(cid uuid, reason_ text, at_ timestamptz) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  INSERT INTO hidden_comments (comment_id, repo_id, reason, hidden_by, hidden_at)
  SELECT c.id, c.repo_id, reason_, hagane_current_principal(), at_ FROM issue_comments c WHERE c.id = cid
  ON CONFLICT (comment_id) DO UPDATE SET reason = excluded.reason, hidden_by = excluded.hidden_by, hidden_at = excluded.hidden_at
$$;

-- Hide (reason_ set) or show (NULL) comment cid, for one who triages its
-- repo's issues and sees it. Returns whether it changed.
CREATE FUNCTION hagane_comment_hide(cid uuid, reason_ text, at_ timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c issue_comments; n int;
BEGIN
  SELECT x.* INTO c FROM issue_comments x WHERE x.id = cid AND x.deleted_at IS NULL;
  IF NOT FOUND OR NOT 'repo.issues.triage' = ANY(hagane_request_repo_perms(c.repo_id))
     OR NOT hagane_sees_issue(c.issue_id) OR NOT hagane_sees_comment(c.id) THEN
    RAISE EXCEPTION 'no such comment' USING ERRCODE = 'no_data_found';
  END IF;
  IF reason_ IS NULL THEN
    DELETE FROM hidden_comments WHERE comment_id = cid;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n > 0;
  END IF;
  IF EXISTS (SELECT 1 FROM hidden_comments h WHERE h.comment_id = cid AND h.reason = reason_) THEN
    RETURN false;
  END IF;
  PERFORM hagane_comment_hide_as(cid, reason_, at_);
  RETURN true;
END $$;

-- Block (blocking true) or unblock person login_ from org oid, for its
-- holders of org.members.write. An org member isn't blocked: they are
-- frozen in the org. Returns '' when done, 'unchanged', or raises.
CREATE FUNCTION hagane_org_block_as(oid uuid, pid uuid, reason_ text, at_ timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int;
BEGIN
  IF pid = hagane_current_principal() THEN
    RAISE EXCEPTION 'you can''t block yourself' USING ERRCODE = 'check_violation', CONSTRAINT = 'org_blocks_self';
  END IF;
  IF EXISTS (SELECT 1 FROM org_members m WHERE m.org_id = oid AND m.principal_id = pid) THEN
    RAISE EXCEPTION 'an org member is frozen in the org, not blocked' USING ERRCODE = 'check_violation',
      CONSTRAINT = 'org_blocks_member';
  END IF;
  INSERT INTO org_blocks (org_id, principal_id, enterprise_id, reason, blocked_by, created_at)
  SELECT oid, pid, o.enterprise_id, left(coalesce(reason_, ''), 1024), hagane_current_principal(), at_ FROM orgs o WHERE o.id = oid
  ON CONFLICT DO NOTHING;
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN CASE WHEN n > 0 THEN '' ELSE 'unchanged' END;
END $$;

CREATE FUNCTION hagane_org_block(oid uuid, login_ text, blocking boolean, reason_ text, at_ timestamptz)
RETURNS TABLE (result text, principal_id uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE pid uuid; n int;
BEGIN
  IF NOT 'org.members.write' = ANY(hagane_request_org_perms(oid)) THEN
    RAISE EXCEPTION 'only an org''s owners block people from it' USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT p.id INTO pid FROM principals p WHERE p.enterprise_id = hagane_current_enterprise() AND lower(p.login) = lower(login_)
    AND p.deleted_at IS NULL;
  IF pid IS NULL THEN
    RAISE EXCEPTION 'no such person' USING ERRCODE = 'no_data_found';
  END IF;
  IF blocking THEN
    RETURN QUERY SELECT hagane_org_block_as(oid, pid, reason_, at_), pid;
    RETURN;
  END IF;
  DELETE FROM org_blocks b WHERE b.org_id = oid AND b.principal_id = pid;
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN QUERY SELECT CASE WHEN n > 0 THEN '' ELSE 'unchanged' END, pid;
END $$;

-- Report something as the request's principal, a person, at at_. The
-- server found the target as the reporter sees it; this checks they see it
-- still, routes it, and keeps to the limits: 10 an hour and 50 a day, and
-- one open report per target. A refusal for the limits says in its detail
-- how many seconds until another is taken.
CREATE FUNCTION hagane_abuse_report(kind_ text, rid uuid, iid uuid, cid uuid, image_ text, subject uuid, label_ text,
  excerpt_ text, category_ text, details_ text, at_ timestamptz) RETURNS abuse_reports
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  me uuid := hagane_current_principal();
  eid uuid := hagane_current_enterprise();
  oid uuid;
  key_ text;
  route_ text;
  oldest timestamptz;
  pkg uuid;
  r abuse_reports;
BEGIN
  IF eid IS NULL OR NOT EXISTS (SELECT 1 FROM principals p WHERE p.id = me AND p.kind = 'user' AND p.deleted_at IS NULL) THEN
    RAISE EXCEPTION 'only a person reports' USING ERRCODE = 'insufficient_privilege';
  END IF;
  -- What the reporter can't see is as what doesn't exist.
  IF rid IS NOT NULL THEN
    SELECT x.org_id INTO oid FROM repos x WHERE x.id = rid AND x.enterprise_id = eid AND x.deleted_at IS NULL;
    IF oid IS NULL OR NOT 'repo.metadata.read' = ANY(hagane_request_repo_perms(rid)) THEN
      RAISE EXCEPTION 'no such repo' USING ERRCODE = 'no_data_found';
    END IF;
  END IF;
  IF iid IS NOT NULL AND (NOT EXISTS (SELECT 1 FROM issues x WHERE x.id = iid AND x.repo_id = rid AND x.deleted_at IS NULL)
     OR NOT hagane_reads_kind(hagane_request_repo_perms(rid), (SELECT x.kind FROM issues x WHERE x.id = iid))
     OR NOT hagane_sees_issue(iid)) THEN
    RAISE EXCEPTION 'no such issue or pull request' USING ERRCODE = 'no_data_found';
  END IF;
  IF cid IS NOT NULL AND (NOT EXISTS (SELECT 1 FROM issue_comments x WHERE x.id = cid AND x.issue_id = iid AND x.deleted_at IS NULL)
     OR NOT hagane_sees_comment(cid)) THEN
    RAISE EXCEPTION 'no such comment' USING ERRCODE = 'no_data_found';
  END IF;
  IF image_ IS NOT NULL THEN
    SELECT x.id INTO pkg FROM packages x WHERE x.repo_id = rid AND x.image = image_;
    IF pkg IS NULL OR NOT 'repo.packages.read' = ANY(hagane_request_repo_perms(rid)) THEN
      RAISE EXCEPTION 'no such package' USING ERRCODE = 'no_data_found';
    END IF;
  END IF;
  IF subject IS NOT NULL AND NOT EXISTS (SELECT 1 FROM principals p WHERE p.id = subject AND p.enterprise_id = eid) THEN
    RAISE EXCEPTION 'no such person' USING ERRCODE = 'no_data_found';
  END IF;
  IF kind_ = 'user' AND subject = me THEN
    RAISE EXCEPTION 'you don''t report yourself' USING ERRCODE = 'check_violation', CONSTRAINT = 'abuse_reports_self';
  END IF;
  key_ := kind_ || ':' || coalesce(cid, iid, pkg, CASE WHEN kind_ = 'user' THEN subject END, rid)::text;
  route_ := CASE WHEN kind_ IN ('issue', 'comment') AND category_ IN ('abuse', 'off_topic', 'other') THEN 'maintainers' ELSE 'admins' END;
  PERFORM pg_advisory_xact_lock(hashtextextended('abuse_report:' || me::text, 0));
  SELECT min(x.created_at) INTO oldest FROM (SELECT a.created_at FROM abuse_reports a WHERE a.reporter_id = me
    AND a.created_at > at_ - interval '1 hour' ORDER BY a.created_at DESC LIMIT 10) x HAVING count(*) >= 10;
  IF oldest IS NOT NULL THEN
    RAISE EXCEPTION 'at most 10 reports an hour' USING ERRCODE = 'check_violation', CONSTRAINT = 'abuse_reports_rate',
      DETAIL = ceil(extract(epoch FROM oldest + interval '1 hour' - at_))::bigint::text;
  END IF;
  SELECT min(x.created_at) INTO oldest FROM (SELECT a.created_at FROM abuse_reports a WHERE a.reporter_id = me
    AND a.created_at > at_ - interval '1 day' ORDER BY a.created_at DESC LIMIT 50) x HAVING count(*) >= 50;
  IF oldest IS NOT NULL THEN
    RAISE EXCEPTION 'at most 50 reports a day' USING ERRCODE = 'check_violation', CONSTRAINT = 'abuse_reports_rate',
      DETAIL = ceil(extract(epoch FROM oldest + interval '1 day' - at_))::bigint::text;
  END IF;
  INSERT INTO abuse_reports (enterprise_id, reporter_id, target_kind, repo_id, org_id, issue_id, comment_id, package_id, package, subject_id,
    target_key, target_label, excerpt, category, details, route, created_at)
  VALUES (eid, me, kind_, rid, oid, iid, cid, pkg, coalesce(image_, ''), subject, key_, left(label_, 512), left(coalesce(excerpt_, ''), 4000),
    category_, btrim(coalesce(details_, '')), route_, at_)
  RETURNING * INTO r;
  RETURN r;
END $$;

-- Hand a maintainers' report to the admins.
CREATE FUNCTION hagane_abuse_escalate(id_ uuid, at_ timestamptz) RETURNS abuse_reports
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r abuse_reports;
BEGIN
  SELECT x.* INTO r FROM abuse_reports x WHERE x.id = id_ AND x.enterprise_id = hagane_current_enterprise() FOR UPDATE;
  IF NOT FOUND OR NOT hagane_abuse_maintains(r) THEN
    RAISE EXCEPTION 'no such report' USING ERRCODE = 'no_data_found';
  END IF;
  IF r.state <> 'open' THEN
    RAISE EXCEPTION 'the report is decided' USING ERRCODE = 'check_violation', CONSTRAINT = 'abuse_reports_decided';
  END IF;
  UPDATE abuse_reports SET route = 'admins', escalated_by = hagane_current_principal(), escalated_at = at_ WHERE id = id_
  RETURNING * INTO r;
  RETURN r;
END $$;

-- Decide report id_ once: as an admin (enterprise.abuse.write) or as one
-- of its maintainers. resolved may act: hide its comment, lock its thread,
-- block its subject from its org, or (admins) suspend its subject with the
-- enterprise freeze. Returns the report, and what the freeze said
-- ('' when it froze, or none was asked).
CREATE FUNCTION hagane_abuse_decide(id_ uuid, as_admin boolean, state_ text, action_ text, note_ text, at_ timestamptz)
RETURNS TABLE (report abuse_reports, frozen text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r abuse_reports;
  me uuid := hagane_current_principal();
  iid uuid;
  login_ text;
  fr text := '';
BEGIN
  SELECT x.* INTO r FROM abuse_reports x WHERE x.id = id_ AND x.enterprise_id = hagane_current_enterprise() FOR UPDATE;
  IF NOT FOUND OR NOT (CASE WHEN as_admin THEN 'enterprise.abuse.write' = ANY(hagane_request_enterprise_perms(r.enterprise_id))
                            ELSE hagane_abuse_maintains(r) END) THEN
    RAISE EXCEPTION 'no such report' USING ERRCODE = 'no_data_found';
  END IF;
  IF r.state <> 'open' THEN
    RAISE EXCEPTION 'the report is decided' USING ERRCODE = 'check_violation', CONSTRAINT = 'abuse_reports_decided';
  END IF;
  action_ := coalesce(nullif(action_, ''), 'none');
  IF state_ NOT IN ('resolved', 'dismissed') OR (state_ = 'dismissed' AND action_ <> 'none') THEN
    RAISE EXCEPTION 'a dismissed report does nothing' USING ERRCODE = 'invalid_parameter_value', CONSTRAINT = 'abuse_action';
  END IF;
  CASE action_
  WHEN 'none' THEN NULL;
  WHEN 'hide' THEN
    IF r.comment_id IS NULL OR NOT EXISTS (SELECT 1 FROM issue_comments c WHERE c.id = r.comment_id AND c.deleted_at IS NULL) THEN
      RAISE EXCEPTION 'hide is for a comment' USING ERRCODE = 'invalid_parameter_value', CONSTRAINT = 'abuse_action';
    END IF;
    PERFORM hagane_comment_hide_as(r.comment_id, CASE r.category WHEN 'spam' THEN 'spam' WHEN 'off_topic' THEN 'off_topic' ELSE 'abuse' END, at_);
  WHEN 'lock' THEN
    SELECT i.id INTO iid FROM issues i WHERE i.id = r.issue_id AND i.deleted_at IS NULL;
    IF iid IS NULL THEN
      RAISE EXCEPTION 'lock is for a thread' USING ERRCODE = 'invalid_parameter_value', CONSTRAINT = 'abuse_action';
    END IF;
    UPDATE issues SET locked_at = at_, lock_reason = CASE WHEN r.category = 'spam' THEN 'spam' ELSE 'too_heated' END, updated_at = at_
    WHERE id = iid AND locked_at IS NULL;
    IF FOUND THEN
      INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, data, at)
      VALUES (iid, r.repo_id, 'locked', me, jsonb_build_object('reason', CASE WHEN r.category = 'spam' THEN 'spam' ELSE 'too_heated' END), at_);
    END IF;
  WHEN 'block' THEN
    IF r.subject_id IS NULL OR r.org_id IS NULL THEN
      RAISE EXCEPTION 'block is for content in an org, or a person reported there' USING ERRCODE = 'invalid_parameter_value',
        CONSTRAINT = 'abuse_action';
    END IF;
    IF NOT as_admin AND NOT 'org.members.write' = ANY(hagane_request_org_perms(r.org_id)) THEN
      RAISE EXCEPTION 'blocking needs org.members.write' USING ERRCODE = 'insufficient_privilege';
    END IF;
    PERFORM hagane_org_block_as(r.org_id, r.subject_id, 'abuse report ' || r.id::text, at_);
  WHEN 'suspend' THEN
    IF NOT as_admin THEN
      RAISE EXCEPTION 'only admins suspend' USING ERRCODE = 'insufficient_privilege';
    END IF;
    SELECT p.login INTO login_ FROM principals p WHERE p.id = r.subject_id AND p.deleted_at IS NULL;
    IF login_ IS NULL THEN
      RAISE EXCEPTION 'suspend is for a person' USING ERRCODE = 'invalid_parameter_value', CONSTRAINT = 'abuse_action';
    END IF;
    SELECT f.result INTO fr FROM hagane_set_frozen(NULL, login_, NULL, true, 'abuse report ' || r.id::text, '', at_) f;
    IF fr = 'not_found' THEN
      RAISE EXCEPTION 'suspending needs enterprise.security.write' USING ERRCODE = 'insufficient_privilege';
    END IF;
  ELSE
    RAISE EXCEPTION 'no such action' USING ERRCODE = 'invalid_parameter_value', CONSTRAINT = 'abuse_action';
  END CASE;
  UPDATE abuse_reports SET state = state_, action = action_, note = btrim(coalesce(note_, '')), decided_by = me, decided_at = at_
  WHERE id = id_ RETURNING * INTO r;
  RETURN QUERY SELECT r, coalesce(fr, '');
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_abuse_maintains(abuse_reports), hagane_blocked_in_org(uuid), hagane_comment_hide_as(uuid, text, timestamptz),
  hagane_comment_hide(uuid, text, timestamptz), hagane_org_block_as(uuid, uuid, text, timestamptz),
  hagane_org_block(uuid, text, boolean, text, timestamptz),
  hagane_abuse_report(text, uuid, uuid, uuid, text, uuid, text, text, text, text, timestamptz), hagane_abuse_escalate(uuid, timestamptz),
  hagane_abuse_decide(uuid, boolean, text, text, text, timestamptz) FROM PUBLIC;
-- The policy calls hagane_abuse_maintains as hagane_app; the unchecked
-- ones are for the functions here only.
GRANT EXECUTE ON FUNCTION hagane_abuse_maintains(abuse_reports), hagane_blocked_in_org(uuid), hagane_comment_hide(uuid, text, timestamptz),
  hagane_org_block(uuid, text, boolean, text, timestamptz),
  hagane_abuse_report(text, uuid, uuid, uuid, text, uuid, text, text, text, text, timestamptz), hagane_abuse_escalate(uuid, timestamptz),
  hagane_abuse_decide(uuid, boolean, text, text, text, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_abuse_decide(uuid, boolean, text, text, text, timestamptz);
DROP FUNCTION hagane_abuse_escalate(uuid, timestamptz);
DROP FUNCTION hagane_abuse_report(text, uuid, uuid, uuid, text, uuid, text, text, text, text, timestamptz);
DROP FUNCTION hagane_org_block(uuid, text, boolean, text, timestamptz);
DROP FUNCTION hagane_org_block_as(uuid, uuid, text, timestamptz);
DROP FUNCTION hagane_comment_hide(uuid, text, timestamptz);
DROP FUNCTION hagane_comment_hide_as(uuid, text, timestamptz);
DROP FUNCTION hagane_blocked_in_org(uuid);
DROP POLICY abuse_reports_read ON abuse_reports;
DROP FUNCTION hagane_abuse_maintains(abuse_reports);
DROP TABLE abuse_reports;
DROP TABLE org_blocks;
DROP TABLE hidden_comments;
