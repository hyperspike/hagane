-- +goose Up
-- Named approval rules, part two (docs/design/approval-rules.md):
--
--   - an org's rules, which the org's repos inherit, targeted as org
--     rulesets are (repository name patterns and custom properties);
--   - a bar on approvals from those who pushed to the pull request
--     (pusher_approvals);
--   - push-time records of who pushed each head of a pull request
--     (pull_pushes), and of who last pushed each branch, for the head a
--     pull request opens with (branch_last_pushes);
--   - the rules whose approvers a pull request has asked for a review
--     (pull_rule_requests), so each rule asks once.

ALTER TABLE approval_rules ALTER COLUMN repo_id DROP NOT NULL,
  ADD COLUMN org_id uuid REFERENCES orgs(id) ON DELETE CASCADE,
  -- An org rule's repos, as org rulesets' conditions: name patterns (none
  -- being every repo of the org) and custom property targets.
  ADD COLUMN repo_include text[] NOT NULL DEFAULT '{}' CHECK (cardinality(repo_include) <= 50),
  ADD COLUMN repo_exclude text[] NOT NULL DEFAULT '{}' CHECK (cardinality(repo_exclude) <= 50),
  ADD COLUMN prop_include jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(prop_include) = 'array'),
  ADD COLUMN prop_exclude jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(prop_exclude) = 'array'),
  -- Whose approval counts among those who pushed to the pull request:
  -- count (everyone's), except_last_pusher (not the pusher of the head, as
  -- GitHub's "most recent reviewable push"), except_pushers (nobody who
  -- pushed to it).
  ADD COLUMN pusher_approvals text NOT NULL DEFAULT 'count'
    CHECK (pusher_approvals IN ('count', 'except_last_pusher', 'except_pushers')),
  ADD CONSTRAINT approval_rules_owner CHECK (num_nonnulls(repo_id, org_id) = 1),
  ADD CONSTRAINT approval_rules_repo_targets CHECK (repo_id IS NULL
    OR (repo_include = '{}' AND repo_exclude = '{}' AND prop_include = '[]' AND prop_exclude = '[]'));
CREATE UNIQUE INDEX approval_rules_org_name ON approval_rules (org_id, lower(name)) WHERE org_id IS NOT NULL;

-- An org's rules are read by anyone of its enterprise (the server shows a
-- repo's inherited ones to those who read its pull requests, the org's
-- list to those with org.rulesets.read), and changed with
-- org.rulesets.write.
CREATE POLICY approval_rules_org_read ON approval_rules FOR SELECT TO hagane_app
  USING (org_id IS NOT NULL AND EXISTS (SELECT 1 FROM orgs o WHERE o.id = org_id AND o.enterprise_id = hagane_current_enterprise()));
CREATE POLICY approval_rules_org_write ON approval_rules FOR ALL TO hagane_app
  USING (org_id IS NOT NULL AND 'org.rulesets.write' = ANY(hagane_request_org_perms(org_id)))
  WITH CHECK (org_id IS NOT NULL AND 'org.rulesets.write' = ANY(hagane_request_org_perms(org_id)));
CREATE POLICY approval_rule_approvers_org_write ON approval_rule_approvers FOR ALL TO hagane_app
  USING (EXISTS (SELECT 1 FROM approval_rules a WHERE a.id = rule_id AND a.org_id IS NOT NULL
    AND 'org.rulesets.write' = ANY(hagane_request_org_perms(a.org_id))))
  WITH CHECK (EXISTS (SELECT 1 FROM approval_rules a WHERE a.id = rule_id AND a.org_id IS NOT NULL
    AND 'org.rulesets.write' = ANY(hagane_request_org_perms(a.org_id))));

-- 00280's, again: at most 50 rules a repo, and 50 an org.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_approval_rules_limit() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.repo_id IS NOT NULL THEN
    PERFORM 1 FROM repos WHERE id = NEW.repo_id FOR UPDATE;
    IF (SELECT count(*) FROM approval_rules WHERE repo_id = NEW.repo_id) >= 50 THEN
      RAISE EXCEPTION 'at most 50 approval rules' USING ERRCODE = 'check_violation', CONSTRAINT = 'approval_rules_limit';
    END IF;
  ELSE
    PERFORM 1 FROM orgs WHERE id = NEW.org_id FOR UPDATE;
    IF (SELECT count(*) FROM approval_rules WHERE org_id = NEW.org_id) >= 50 THEN
      RAISE EXCEPTION 'at most 50 approval rules' USING ERRCODE = 'check_violation', CONSTRAINT = 'approval_rules_limit';
    END IF;
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd

-- 00280's, again: a repo rule's approver is a person of the repo's
-- enterprise or a team of its org; an org rule's, a member of the org or
-- one of its teams.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_approval_rule_approver_check() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE rule approval_rules; eid uuid; oid uuid;
BEGIN
  SELECT * INTO rule FROM approval_rules WHERE id = NEW.rule_id;
  IF rule.repo_id IS NOT NULL THEN
    SELECT r.enterprise_id, r.org_id INTO eid, oid FROM repos r WHERE r.id = rule.repo_id;
  ELSE
    SELECT o.enterprise_id, o.id INTO eid, oid FROM orgs o WHERE o.id = rule.org_id;
  END IF;
  IF NEW.principal_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM principals p WHERE p.id = NEW.principal_id
      AND p.kind = 'user' AND p.enterprise_id = eid AND p.deleted_at IS NULL
      AND (rule.org_id IS NULL OR EXISTS (SELECT 1 FROM org_members m WHERE m.org_id = oid AND m.principal_id = p.id)))
    OR NEW.team_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM teams t WHERE t.id = NEW.team_id
      AND t.org_id = oid AND t.deleted_at IS NULL) THEN
    RAISE EXCEPTION 'an approver of another enterprise or org' USING ERRCODE = 'check_violation', CONSTRAINT = 'approval_rule_approver';
  END IF;
  IF (SELECT count(*) FROM approval_rule_approvers WHERE rule_id = NEW.rule_id AND (principal_id IS NULL) = (NEW.principal_id IS NULL))
      >= (CASE WHEN NEW.principal_id IS NULL THEN 20 ELSE 50 END) THEN
    RAISE EXCEPTION 'too many approvers' USING ERRCODE = 'check_violation', CONSTRAINT = 'approval_rule_approvers_limit';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd

-- Someone who leaves an org stops being an approver of its rules.
-- +goose StatementBegin
CREATE FUNCTION hagane_approval_rule_member_left() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM approval_rule_approvers x USING approval_rules a
  WHERE a.id = x.rule_id AND a.org_id = OLD.org_id AND x.principal_id = OLD.principal_id;
  RETURN OLD;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_approval_rule_member_left() FROM PUBLIC;
CREATE TRIGGER org_members_approval_rules AFTER DELETE ON org_members FOR EACH ROW
  EXECUTE FUNCTION hagane_approval_rule_member_left();

-- Who pushed each head of a pull request, as it was pushed: by git or
-- the API (from the ref stream), or by one of Hagane's own writes of the
-- head for someone (update_branch, suggestions, resolve_conflicts), or the
-- head it opened with (opened: from branch_last_pushes). One record a
-- commit: pushing the same commit again records the latest pusher.
CREATE TABLE pull_pushes (
  issue_id      uuid NOT NULL REFERENCES pulls(issue_id) ON DELETE CASCADE,
  after_sha     text NOT NULL CHECK (after_sha <> ''),
  before_sha    text NOT NULL DEFAULT '',
  pusher_id     uuid REFERENCES principals(id) ON DELETE SET NULL,
  on_behalf_of  uuid REFERENCES principals(id) ON DELETE SET NULL,
  via           text NOT NULL CHECK (via IN ('git', 'api', 'update_branch', 'suggestions', 'resolve_conflicts', 'opened')),
  at            timestamptz NOT NULL,
  PRIMARY KEY (issue_id, after_sha)
);
ALTER TABLE pull_pushes ENABLE ROW LEVEL SECURITY;
CREATE POLICY pull_pushes_read ON pull_pushes FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM pulls p WHERE p.issue_id = pull_pushes.issue_id));
GRANT SELECT ON pull_pushes TO hagane_app;

-- Who last pushed each branch, from the ref stream: what a pull request
-- opened on the branch records as its first push.
CREATE TABLE branch_last_pushes (
  repo_id       uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  ref           text NOT NULL,
  after_sha     text NOT NULL,
  pusher_id     uuid REFERENCES principals(id) ON DELETE SET NULL,
  on_behalf_of  uuid REFERENCES principals(id) ON DELETE SET NULL,
  via           text NOT NULL,
  at            timestamptz NOT NULL,
  PRIMARY KEY (repo_id, ref)
);
ALTER TABLE branch_last_pushes ENABLE ROW LEVEL SECURITY;

-- The rules a pull request has asked the approvers of: each asks once,
-- when it first applies.
CREATE TABLE pull_rule_requests (
  issue_id  uuid NOT NULL REFERENCES pulls(issue_id) ON DELETE CASCADE,
  rule_id   uuid NOT NULL REFERENCES approval_rules(id) ON DELETE CASCADE,
  at        timestamptz NOT NULL,
  PRIMARY KEY (issue_id, rule_id)
);
CREATE INDEX pull_rule_requests_rule ON pull_rule_requests (rule_id);
ALTER TABLE pull_rule_requests ENABLE ROW LEVEL SECURITY;
CREATE POLICY pull_rule_requests_read ON pull_rule_requests FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM pulls p WHERE p.issue_id = pull_rule_requests.issue_id));
GRANT SELECT ON pull_rule_requests TO hagane_app;

-- The CODEOWNERS entries (a login, or org/team) a pull request has asked
-- for a review, as pull_rule_requests for rules: each asks once, so
-- marking a pull request ready again doesn't ask someone who withdrew.
-- Written by whoever opens pull requests in the repo, as the request is.
CREATE TABLE pull_owner_requests (
  issue_id  uuid NOT NULL REFERENCES pulls(issue_id) ON DELETE CASCADE,
  owner     text NOT NULL CHECK (owner <> ''),
  at        timestamptz NOT NULL,
  PRIMARY KEY (issue_id, owner)
);
ALTER TABLE pull_owner_requests ENABLE ROW LEVEL SECURITY;
CREATE POLICY pull_owner_requests_read ON pull_owner_requests FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM pulls p WHERE p.issue_id = pull_owner_requests.issue_id));
CREATE POLICY pull_owner_requests_write ON pull_owner_requests FOR INSERT TO hagane_app
  WITH CHECK (EXISTS (SELECT 1 FROM pulls p WHERE p.issue_id = pull_owner_requests.issue_id
    AND 'repo.pulls.create' = ANY(hagane_request_repo_perms(p.repo_id))));
GRANT SELECT, INSERT ON pull_owner_requests TO hagane_app;

-- The ref stream: branch ref of repo rid moved to after (or went, '') by
-- actor.
-- +goose StatementBegin
CREATE FUNCTION hagane_branch_pushed(rid uuid, ref_ text, after text, actor uuid, via_ text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  IF after = '' THEN
    DELETE FROM branch_last_pushes WHERE repo_id = rid AND ref = ref_;
    RETURN;
  END IF;
  INSERT INTO branch_last_pushes (repo_id, ref, after_sha, pusher_id, on_behalf_of, via, at)
  SELECT rid, ref_, after, actor, (SELECT on_behalf_of FROM principals WHERE id = actor), via_, now_at
  ON CONFLICT (repo_id, ref) DO UPDATE SET after_sha = excluded.after_sha, pusher_id = excluded.pusher_id,
    on_behalf_of = excluded.on_behalf_of, via = excluded.via, at = excluded.at;
END $$;
-- +goose StatementEnd

-- The ref stream: actor pushed after as the head of open pull request
-- issue.
-- +goose StatementBegin
CREATE FUNCTION hagane_pull_pushed(issue uuid, before text, after text, actor uuid, via_ text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  IF actor IS NULL OR after = '' THEN RETURN; END IF;
  INSERT INTO pull_pushes (issue_id, after_sha, before_sha, pusher_id, on_behalf_of, via, at)
  SELECT p.issue_id, after, before, actor, (SELECT on_behalf_of FROM principals WHERE id = actor), via_, now_at
  FROM pulls p WHERE p.issue_id = issue AND p.merged_at IS NULL
  ON CONFLICT (issue_id, after_sha) DO UPDATE SET before_sha = excluded.before_sha, pusher_id = excluded.pusher_id,
    on_behalf_of = excluded.on_behalf_of, via = excluded.via, at = excluded.at;
END $$;
-- +goose StatementEnd

-- A request's own write of a pull request's head (via: update_branch,
-- suggestions, resolve_conflicts), by its principal, who could write it.
-- +goose StatementBegin
CREATE FUNCTION hagane_record_pull_push(issue uuid, before text, after text, via_ text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal();
BEGIN
  IF me IS NULL OR via_ NOT IN ('update_branch', 'suggestions', 'resolve_conflicts') THEN RETURN; END IF;
  INSERT INTO pull_pushes (issue_id, after_sha, before_sha, pusher_id, on_behalf_of, via, at)
  SELECT p.issue_id, after, before, me, (SELECT on_behalf_of FROM principals WHERE id = me), via_, now_at
  FROM pulls p WHERE p.issue_id = issue AND p.merged_at IS NULL AND p.head_sha = after
    AND 'repo.pulls.create' = ANY(hagane_request_repo_perms(p.repo_id))
  ON CONFLICT (issue_id, after_sha) DO UPDATE SET before_sha = excluded.before_sha, pusher_id = excluded.pusher_id,
    on_behalf_of = excluded.on_behalf_of, via = excluded.via, at = excluded.at;
END $$;
-- +goose StatementEnd

-- A new pull request's first push: whoever last pushed its head branch,
-- if that push is its head.
-- +goose StatementBegin
CREATE FUNCTION hagane_pull_opened_push(issue uuid) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  INSERT INTO pull_pushes (issue_id, after_sha, before_sha, pusher_id, on_behalf_of, via, at)
  SELECT p.issue_id, b.after_sha, '', b.pusher_id, b.on_behalf_of, 'opened', b.at
  FROM pulls p JOIN branch_last_pushes b ON b.repo_id = coalesce(p.head_repo_id, p.repo_id) AND b.ref = p.head_ref
    AND b.after_sha = p.head_sha
  WHERE p.issue_id = issue AND b.pusher_id IS NOT NULL
    AND 'repo.pulls.read' = ANY(hagane_request_repo_perms(p.repo_id))
  ON CONFLICT (issue_id, after_sha) DO NOTHING;
END $$;
-- +goose StatementEnd

-- The ref stream's candidates for a pull request's review requests: the
-- rules of its repo and those its org's give it by property (name
-- patterns, branches and paths are matched by the server) that haven't
-- asked yet.
-- +goose StatementBegin
CREATE FUNCTION hagane_worker_pull_rules(issue uuid)
RETURNS TABLE (id uuid, org_level boolean, branches text[], paths text[], repo_include text[], repo_exclude text[],
               repo_name text, default_branch text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  SELECT a.id, a.org_id IS NOT NULL, a.branches, a.paths, a.repo_include, a.repo_exclude, r.name, r.default_branch
  FROM pulls p JOIN repos r ON r.id = p.repo_id
  JOIN approval_rules a ON a.repo_id = r.id
    OR (a.org_id = r.org_id AND hagane_props_match(a.prop_include, a.prop_exclude, hagane_repo_property_values(r.id)))
  WHERE p.issue_id = issue AND p.merged_at IS NULL
    AND NOT EXISTS (SELECT 1 FROM pull_rule_requests x WHERE x.issue_id = issue AND x.rule_id = a.id);
END $$;
-- +goose StatementEnd

-- Asks the approvers of rules (which the server found apply) for their
-- review of open pull request issue, unless it's a draft, for each rule that hasn't asked yet:
-- its people who can read the repo's pull requests, never the author (or
-- the human an agent author acts for), and its teams, as team requests.
-- For a request, by its principal, who must be able to open pull
-- requests and see the pull request (hagane_sees_issue); for the ref
-- stream, by actor. What it asked, for the caller: approvers' logins and
-- team slugs, nothing of the issue.
-- +goose StatementBegin
CREATE FUNCTION hagane_request_rule_reviews(issue uuid, rule_ids uuid[], actor uuid, now_at timestamptz)
RETURNS TABLE (rule_name text, login text, team text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  p pulls; i issues; r repos; rule approval_rules; behalf uuid; x record; n int := 0;
BEGIN
  SELECT * INTO p FROM pulls WHERE issue_id = issue;
  SELECT * INTO i FROM issues WHERE id = issue;
  -- A draft asks nobody: marking it ready asks (as GitHub's code owners).
  IF p.issue_id IS NULL OR p.merged_at IS NOT NULL OR i.state <> 'open' OR p.draft THEN RETURN; END IF;
  SELECT * INTO r FROM repos WHERE id = p.repo_id;
  IF hagane_current_principal() IS NOT NULL THEN
    IF NOT 'repo.pulls.create' = ANY(hagane_request_repo_perms(r.id)) OR NOT hagane_sees_issue(issue) THEN RETURN; END IF;
    actor := hagane_current_principal();
  END IF;
  SELECT on_behalf_of INTO behalf FROM principals WHERE id = actor;
  FOR rule IN SELECT a.* FROM approval_rules a WHERE a.id = ANY(rule_ids) AND (a.repo_id = r.id OR a.org_id = r.org_id) LOOP
    INSERT INTO pull_rule_requests (issue_id, rule_id, at) VALUES (issue, rule.id, now_at) ON CONFLICT DO NOTHING;
    IF NOT FOUND THEN CONTINUE; END IF;
    FOR x IN
      INSERT INTO pull_review_requests (issue_id, principal_id, requested_by, at)
      SELECT issue, pr.id, actor, now_at FROM approval_rule_approvers ap JOIN principals pr ON pr.id = ap.principal_id
      WHERE ap.rule_id = rule.id AND pr.kind = 'user' AND pr.deleted_at IS NULL AND pr.enterprise_id = r.enterprise_id
        AND pr.id IS DISTINCT FROM i.author_id AND pr.id IS DISTINCT FROM i.on_behalf_of
        AND 'repo.pulls.read' = ANY(hagane_effective_repo_perms(pr.id, NULL, r.id))
      ON CONFLICT DO NOTHING
      RETURNING principal_id
    LOOP
      INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, on_behalf_of, data, at)
      SELECT issue, r.id, 'review_requested', actor, behalf, jsonb_build_object('reviewer', pr.login, 'approval_rule', rule.name), now_at
      FROM principals pr WHERE pr.id = x.principal_id;
      rule_name := rule.name; team := NULL; n := n + 1;
      SELECT pr.login INTO login FROM principals pr WHERE pr.id = x.principal_id;
      RETURN NEXT;
    END LOOP;
    FOR x IN
      INSERT INTO pull_review_team_requests (issue_id, team_id, requested_by, at)
      SELECT issue, t.id, actor, now_at FROM approval_rule_approvers ap JOIN teams t ON t.id = ap.team_id
      WHERE ap.rule_id = rule.id AND t.org_id = r.org_id AND t.deleted_at IS NULL
      ON CONFLICT DO NOTHING
      RETURNING team_id
    LOOP
      INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, on_behalf_of, data, at)
      SELECT issue, r.id, 'review_requested', actor, behalf, jsonb_build_object('team', t.slug, 'approval_rule', rule.name), now_at
      FROM teams t WHERE t.id = x.team_id;
      rule_name := rule.name; login := NULL; n := n + 1;
      SELECT t.slug INTO team FROM teams t WHERE t.id = x.team_id;
      RETURN NEXT;
    END LOOP;
  END LOOP;
  IF n > 0 THEN
    UPDATE issues SET updated_at = now_at WHERE id = issue;
  END IF;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_branch_pushed(uuid, text, text, uuid, text, timestamptz),
  hagane_pull_pushed(uuid, text, text, uuid, text, timestamptz), hagane_record_pull_push(uuid, text, text, text, timestamptz),
  hagane_pull_opened_push(uuid), hagane_worker_pull_rules(uuid), hagane_request_rule_reviews(uuid, uuid[], uuid, timestamptz)
  FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_branch_pushed(uuid, text, text, uuid, text, timestamptz),
  hagane_pull_pushed(uuid, text, text, uuid, text, timestamptz), hagane_record_pull_push(uuid, text, text, text, timestamptz),
  hagane_pull_opened_push(uuid), hagane_worker_pull_rules(uuid), hagane_request_rule_reviews(uuid, uuid[], uuid, timestamptz)
  TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_request_rule_reviews(uuid, uuid[], uuid, timestamptz);
DROP FUNCTION hagane_worker_pull_rules(uuid);
DROP FUNCTION hagane_pull_opened_push(uuid);
DROP FUNCTION hagane_record_pull_push(uuid, text, text, text, timestamptz);
DROP FUNCTION hagane_pull_pushed(uuid, text, text, uuid, text, timestamptz);
DROP FUNCTION hagane_branch_pushed(uuid, text, text, uuid, text, timestamptz);
DROP TABLE pull_owner_requests;
DROP TABLE pull_rule_requests;
DROP TABLE branch_last_pushes;
DROP TABLE pull_pushes;
DROP TRIGGER org_members_approval_rules ON org_members;
DROP FUNCTION hagane_approval_rule_member_left();
DROP POLICY approval_rule_approvers_org_write ON approval_rule_approvers;
DROP POLICY approval_rules_org_write ON approval_rules;
DROP POLICY approval_rules_org_read ON approval_rules;
DELETE FROM approval_rules WHERE org_id IS NOT NULL;
DROP INDEX approval_rules_org_name;
ALTER TABLE approval_rules DROP CONSTRAINT approval_rules_repo_targets, DROP CONSTRAINT approval_rules_owner,
  DROP COLUMN pusher_approvals, DROP COLUMN prop_exclude, DROP COLUMN prop_include, DROP COLUMN repo_exclude,
  DROP COLUMN repo_include, DROP COLUMN org_id;
ALTER TABLE approval_rules ALTER COLUMN repo_id SET NOT NULL;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_approval_rules_limit() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM 1 FROM repos WHERE id = NEW.repo_id FOR UPDATE;
  IF (SELECT count(*) FROM approval_rules WHERE repo_id = NEW.repo_id) >= 50 THEN
    RAISE EXCEPTION 'at most 50 approval rules' USING ERRCODE = 'check_violation', CONSTRAINT = 'approval_rules_limit';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_approval_rule_approver_check() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r repos;
BEGIN
  SELECT x.* INTO r FROM repos x JOIN approval_rules a ON a.repo_id = x.id WHERE a.id = NEW.rule_id;
  IF NEW.principal_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM principals p WHERE p.id = NEW.principal_id
      AND p.kind = 'user' AND p.enterprise_id = r.enterprise_id AND p.deleted_at IS NULL)
    OR NEW.team_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM teams t WHERE t.id = NEW.team_id
      AND t.org_id = r.org_id AND t.deleted_at IS NULL) THEN
    RAISE EXCEPTION 'an approver of another enterprise or org' USING ERRCODE = 'check_violation', CONSTRAINT = 'approval_rule_approver';
  END IF;
  IF (SELECT count(*) FROM approval_rule_approvers WHERE rule_id = NEW.rule_id AND (principal_id IS NULL) = (NEW.principal_id IS NULL))
      >= (CASE WHEN NEW.principal_id IS NULL THEN 20 ELSE 50 END) THEN
    RAISE EXCEPTION 'too many approvers' USING ERRCODE = 'check_violation', CONSTRAINT = 'approval_rule_approvers_limit';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
