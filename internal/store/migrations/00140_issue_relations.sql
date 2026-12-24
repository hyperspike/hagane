-- +goose Up
-- Planning PL1 (docs/design/planning.md §1): sub-issues, and links between
-- issues (blocks, relates_to). Both stay within one owner, and neither
-- takes a pull request. A link is read only by those who read both its
-- issues (hagane_reads_issue): one to an issue the reader can't see isn't
-- shown, and isn't counted.
ALTER TABLE issues ADD COLUMN parent_id uuid REFERENCES issues(id) ON DELETE SET NULL,
  -- The order of a parent's children, the parent's own. Set by
  -- hagane_issues_nest when the parent changes; moved by the server.
  ADD COLUMN sub_issue_rank float8;
CREATE INDEX issues_parent ON issues (parent_id, sub_issue_rank) WHERE parent_id IS NOT NULL;

-- "source blocks target", or "source relates to target" with the smaller
-- id first, so that each pair is one row.
CREATE TABLE issue_links (
  source_id  uuid NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
  target_id  uuid NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
  kind       text NOT NULL CHECK (kind IN ('blocks', 'relates_to')),
  created_at timestamptz NOT NULL,
  created_by uuid REFERENCES principals(id) ON DELETE SET NULL,
  PRIMARY KEY (source_id, target_id, kind),
  CONSTRAINT issue_links_self CHECK (source_id <> target_id),
  CONSTRAINT issue_links_order CHECK (kind <> 'relates_to' OR source_id < target_id)
);
CREATE INDEX issue_links_target ON issue_links (target_id, kind);

-- +goose StatementBegin
-- Whether the request reads issue iid: a live issue of a repo whose issues
-- it reads, and, when it is confidential, one it sees.
CREATE FUNCTION hagane_reads_issue(iid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM issues i WHERE i.id = iid AND i.deleted_at IS NULL
    AND 'repo.issues.read' = ANY(hagane_request_repo_perms(i.repo_id))
    AND (NOT i.confidential OR hagane_request_sees_confidential(i.repo_id, i.id, i.author_id, i.on_behalf_of)))
$$;

-- Whether the request may make or take away a link: it reads both issues,
-- and triages the one being changed. That is the blocked one (target) of
-- blocks, and either one of relates_to.
CREATE FUNCTION hagane_may_link(src uuid, tgt uuid, kind_ text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT hagane_reads_issue(src) AND hagane_reads_issue(tgt) AND EXISTS (
    SELECT 1 FROM issues i WHERE (i.id = tgt OR (kind_ = 'relates_to' AND i.id = src))
      AND 'repo.issues.triage' = ANY(hagane_request_repo_perms(i.repo_id)))
$$;

-- Takes the locks a change to sub-issues or links takes, always in this
-- order: the repos of both issues, shared, so that neither moves to
-- another owner meanwhile (hagane_issue_relations_moved runs under the
-- repo's row lock); then the owner's lock, so that two changes can't make
-- a cycle together. The server calls it before it writes, so that it holds
-- these before any issue's row lock; the triggers call it again, which
-- costs nothing, for writes that don't come through the server.
CREATE FUNCTION hagane_lock_issue_relations(a uuid, b uuid) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE org uuid;
BEGIN
  PERFORM 1 FROM repos r WHERE r.id IN (a, b) ORDER BY r.id FOR SHARE;
  SELECT r.org_id INTO org FROM repos r WHERE r.id = a;
  IF org IS NOT NULL THEN
    PERFORM pg_advisory_xact_lock(hashtextextended('hagane_issue_relations:' || org::text, 0));
  END IF;
  RETURN org;
END $$;

-- The repos of two issues, for hagane_lock_issue_relations.
CREATE FUNCTION hagane_lock_issue_pair(x uuid, y uuid) RETURNS uuid
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT hagane_lock_issue_relations((SELECT i.repo_id FROM issues i WHERE i.id = x), (SELECT i.repo_id FROM issues i WHERE i.id = y))
$$;

-- Keeps sub-issues a tree of issues of one owner: no pull request, no
-- cycle, at most 8 deep (the top one counted) and at most 100 children to
-- a parent. A new child goes last in its parent's order.
CREATE FUNCTION hagane_issues_nest() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  up   int;
  down int;
  org  uuid;
BEGIN
  IF TG_OP = 'UPDATE' AND NEW.parent_id IS NOT DISTINCT FROM OLD.parent_id THEN
    RETURN NEW;
  END IF;
  IF NEW.parent_id IS NULL THEN
    NEW.sub_issue_rank := NULL;
    RETURN NEW;
  END IF;
  org := hagane_lock_issue_relations(NEW.repo_id, (SELECT p.repo_id FROM issues p WHERE p.id = NEW.parent_id));
  IF NEW.kind <> 'issue' OR EXISTS (SELECT 1 FROM issues p WHERE p.id = NEW.parent_id AND p.kind <> 'issue') THEN
    RAISE EXCEPTION 'a pull request is never a parent or a child' USING ERRCODE = 'check_violation', CONSTRAINT = 'issues_parent_kind';
  END IF;
  IF NOT EXISTS (SELECT 1 FROM issues p JOIN repos r ON r.id = p.repo_id
      WHERE p.id = NEW.parent_id AND p.deleted_at IS NULL AND r.org_id = org) THEN
    RAISE EXCEPTION 'the parent is not a live issue of the same owner' USING ERRCODE = 'check_violation', CONSTRAINT = 'issues_parent_owner';
  END IF;
  WITH RECURSIVE a(id, n) AS (
    SELECT NEW.parent_id, 1
    UNION ALL
    SELECT i.parent_id, a.n + 1 FROM a JOIN issues i ON i.id = a.id WHERE i.parent_id IS NOT NULL AND a.n < 64
  )
  SELECT max(n), bool_or(id = NEW.id)::int INTO up, down FROM a;
  IF down = 1 THEN
    RAISE EXCEPTION 'an issue can''t be below itself' USING ERRCODE = 'check_violation', CONSTRAINT = 'issues_parent_cycle';
  END IF;
  WITH RECURSIVE d(id, n) AS (
    SELECT NEW.id, 1
    UNION ALL
    SELECT c.id, d.n + 1 FROM d JOIN issues c ON c.parent_id = d.id AND c.deleted_at IS NULL WHERE d.n < 64
  )
  SELECT max(n) INTO down FROM d;
  IF up + down > 8 THEN
    RAISE EXCEPTION 'sub-issues nest at most 8 deep' USING ERRCODE = 'check_violation', CONSTRAINT = 'issues_parent_depth';
  END IF;
  IF (SELECT count(*) FROM issues c WHERE c.parent_id = NEW.parent_id AND c.id <> NEW.id AND c.deleted_at IS NULL) >= 100 THEN
    RAISE EXCEPTION 'a parent has at most 100 sub-issues' USING ERRCODE = 'check_violation', CONSTRAINT = 'issues_parent_children';
  END IF;
  NEW.sub_issue_rank := coalesce((SELECT max(c.sub_issue_rank) FROM issues c WHERE c.parent_id = NEW.parent_id AND c.id <> NEW.id), 0) + 1;
  RETURN NEW;
END $$;

-- Keeps links between live issues of one owner, none a pull request, at
-- most 50 of a kind on either side, and blocks without a cycle.
CREATE FUNCTION hagane_issue_links_check() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  org uuid;
  n   int;
BEGIN
  -- Already there: nothing to check, and nothing to add.
  IF EXISTS (SELECT 1 FROM issue_links l WHERE l.source_id = NEW.source_id AND l.target_id = NEW.target_id AND l.kind = NEW.kind) THEN
    RETURN NULL;
  END IF;
  org := hagane_lock_issue_pair(NEW.source_id, NEW.target_id);
  SELECT count(*) INTO n FROM issues i JOIN repos r ON r.id = i.repo_id
  WHERE i.id IN (NEW.source_id, NEW.target_id) AND i.kind = 'issue' AND i.deleted_at IS NULL AND r.org_id = org;
  IF n <> 2 THEN
    RAISE EXCEPTION 'links are between live issues of the same owner' USING ERRCODE = 'check_violation', CONSTRAINT = 'issue_links_owner';
  END IF;
  IF (SELECT count(*) FROM issue_links l JOIN issues s ON s.id = l.source_id AND s.deleted_at IS NULL JOIN issues t ON t.id = l.target_id AND t.deleted_at IS NULL
      WHERE l.kind = NEW.kind AND (l.source_id = NEW.source_id OR l.target_id = NEW.source_id)) >= 50
     OR (SELECT count(*) FROM issue_links l JOIN issues s ON s.id = l.source_id AND s.deleted_at IS NULL JOIN issues t ON t.id = l.target_id AND t.deleted_at IS NULL
      WHERE l.kind = NEW.kind AND (l.source_id = NEW.target_id OR l.target_id = NEW.target_id)) >= 50 THEN
    RAISE EXCEPTION 'an issue has at most 50 links of a kind' USING ERRCODE = 'check_violation', CONSTRAINT = 'issue_links_count';
  END IF;
  IF NEW.kind = 'blocks' AND EXISTS (
    WITH RECURSIVE b(id, n) AS (
      SELECT NEW.target_id, 1
      UNION
      SELECT l.target_id, b.n + 1 FROM b JOIN issue_links l ON l.source_id = b.id AND l.kind = 'blocks'
        JOIN issues t ON t.id = l.target_id AND t.deleted_at IS NULL WHERE b.n < 1000
    )
    SELECT 1 FROM b WHERE b.id = NEW.source_id) THEN
    RAISE EXCEPTION 'that would make issues block each other' USING ERRCODE = 'check_violation', CONSTRAINT = 'issue_links_cycle';
  END IF;
  RETURN NEW;
END $$;

-- A repo moving to another owner drops its sub-issues and links that would
-- cross the new boundary, writing on each side's timeline why.
CREATE FUNCTION hagane_issue_relations_moved() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  actor  uuid := hagane_current_principal();
  behalf uuid := (SELECT p.on_behalf_of FROM principals p WHERE p.id = hagane_current_principal());
  why    jsonb := jsonb_build_object('reason', 'transferred');
  r      record;
BEGIN
  IF NEW.org_id IS NOT DISTINCT FROM OLD.org_id THEN
    RETURN NULL;
  END IF;
  FOR r IN
    SELECT c.id AS child, c.repo_id AS child_repo, p.id AS parent, p.repo_id AS parent_repo
    FROM issues c JOIN issues p ON p.id = c.parent_id
    JOIN repos cr ON cr.id = c.repo_id JOIN repos pr ON pr.id = p.repo_id
    WHERE (c.repo_id = NEW.id OR p.repo_id = NEW.id) AND cr.org_id <> pr.org_id
  LOOP
    UPDATE issues SET parent_id = NULL WHERE id = r.child;
    INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, on_behalf_of, data, at) VALUES
      (r.child, r.child_repo, 'parent_removed', actor, behalf, why || jsonb_build_object('issue_id', r.parent), NEW.updated_at),
      (r.parent, r.parent_repo, 'sub_issue_removed', actor, behalf, why || jsonb_build_object('issue_id', r.child), NEW.updated_at);
  END LOOP;
  FOR r IN
    SELECT l.source_id, l.target_id, l.kind, s.repo_id AS source_repo, t.repo_id AS target_repo
    FROM issue_links l JOIN issues s ON s.id = l.source_id JOIN issues t ON t.id = l.target_id
    JOIN repos sr ON sr.id = s.repo_id JOIN repos tr ON tr.id = t.repo_id
    WHERE (s.repo_id = NEW.id OR t.repo_id = NEW.id) AND sr.org_id <> tr.org_id
  LOOP
    DELETE FROM issue_links WHERE source_id = r.source_id AND target_id = r.target_id AND kind = r.kind;
    INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, on_behalf_of, data, at) VALUES
      (r.source_id, r.source_repo, CASE r.kind WHEN 'blocks' THEN 'blocking_removed' ELSE 'related_removed' END, actor, behalf,
        why || jsonb_build_object('issue_id', r.target_id), NEW.updated_at),
      (r.target_id, r.target_repo, CASE r.kind WHEN 'blocks' THEN 'blocked_by_removed' ELSE 'related_removed' END, actor, behalf,
        why || jsonb_build_object('issue_id', r.source_id), NEW.updated_at);
  END LOOP;
  RETURN NULL;
END $$;

-- An issue deleted leaves its parent and its sub-issues, and its links go,
-- each other issue's timeline saying so. The entry names no issue, as the
-- deleted one is read by nobody.
CREATE FUNCTION hagane_issue_relations_deleted() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  actor  uuid := hagane_current_principal();
  behalf uuid := (SELECT p.on_behalf_of FROM principals p WHERE p.id = hagane_current_principal());
  why    jsonb := jsonb_build_object('reason', 'deleted');
  r      record;
BEGIN
  IF OLD.deleted_at IS NOT NULL OR NEW.deleted_at IS NULL THEN
    RETURN NULL;
  END IF;
  PERFORM hagane_lock_issue_relations(NEW.repo_id, NEW.repo_id);
  IF NEW.parent_id IS NOT NULL THEN
    INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, on_behalf_of, data, at)
    SELECT p.id, p.repo_id, 'sub_issue_removed', actor, behalf, why, NEW.deleted_at FROM issues p WHERE p.id = NEW.parent_id;
    UPDATE issues SET parent_id = NULL WHERE id = NEW.id;
  END IF;
  FOR r IN SELECT c.id, c.repo_id FROM issues c WHERE c.parent_id = NEW.id ORDER BY c.id LOOP
    UPDATE issues SET parent_id = NULL WHERE id = r.id;
    INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, on_behalf_of, data, at)
      VALUES (r.id, r.repo_id, 'parent_removed', actor, behalf, why, NEW.deleted_at);
  END LOOP;
  FOR r IN
    DELETE FROM issue_links l WHERE l.source_id = NEW.id OR l.target_id = NEW.id RETURNING l.source_id, l.target_id, l.kind
  LOOP
    INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, on_behalf_of, data, at)
    SELECT o.id, o.repo_id,
      CASE WHEN r.kind = 'relates_to' THEN 'related_removed' WHEN o.id = r.source_id THEN 'blocking_removed' ELSE 'blocked_by_removed' END,
      actor, behalf, why, NEW.deleted_at
    FROM issues o WHERE o.id = CASE WHEN r.source_id = NEW.id THEN r.target_id ELSE r.source_id END;
  END LOOP;
  RETURN NULL;
END $$;

-- Whether every sub-issue of parent is closed, there being at least one:
-- all of them, not only those the request reads, as the answer goes to
-- everyone who reads the parent. Only a reader of the parent gets an
-- answer, and only the yes or no.
CREATE FUNCTION hagane_sub_issues_closed(parent uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT hagane_reads_issue(parent)
    AND EXISTS (SELECT 1 FROM issues c WHERE c.parent_id = parent AND c.deleted_at IS NULL)
    AND NOT EXISTS (SELECT 1 FROM issues c WHERE c.parent_id = parent AND c.deleted_at IS NULL AND c.state = 'open')
$$;

-- Moves a sub-issue in its parent's order, to rank: the server works the
-- rank out from the neighbours the caller sees. It needs triage on the
-- parent's repo, and sight of both.
CREATE FUNCTION hagane_rank_sub_issue(parent uuid, child uuid, rank_ float8) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_reads_issue(parent) OR NOT hagane_reads_issue(child) OR NOT EXISTS (SELECT 1 FROM issues p
      WHERE p.id = parent AND 'repo.issues.triage' = ANY(hagane_request_repo_perms(p.repo_id))) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  UPDATE issues SET sub_issue_rank = rank_ WHERE id = child AND parent_id = parent;
  RETURN FOUND;
END $$;

-- As in 00104, and an issue's title in another's link events (payload
-- linked.issue) is hidden with it too. Those are in repos of its owner.
CREATE OR REPLACE FUNCTION hagane_hide_issue_events(iid uuid) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE rid uuid := (SELECT i.repo_id FROM issues i WHERE i.id = iid AND i.confidential);
BEGIN
  IF rid IS NULL OR hagane_current_principal() IS NULL OR NOT hagane_sees_issue(iid) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  UPDATE events e SET perm = 'repo.issues.confidential.read'
  WHERE e.repo_id = rid AND e.perm = 'repo.issues.read' AND e.payload #>> '{issue,id}' = iid::text;
  UPDATE events e SET perm = 'repo.issues.confidential.read'
  WHERE e.repo_id IN (SELECT r.id FROM repos r WHERE r.org_id = (SELECT x.org_id FROM repos x WHERE x.id = rid))
    AND e.perm = 'repo.issues.read'
    AND e.type IN ('issue.parent_changed', 'issue.sub_issues_changed', 'issue.links_changed', 'issue.related_changed')
    AND e.payload #>> '{linked,issue,id}' = iid::text;
END $$;
-- +goose StatementEnd

CREATE TRIGGER issues_nest BEFORE INSERT OR UPDATE OF parent_id ON issues
  FOR EACH ROW EXECUTE FUNCTION hagane_issues_nest();
CREATE TRIGGER issue_links_check BEFORE INSERT ON issue_links
  FOR EACH ROW EXECUTE FUNCTION hagane_issue_links_check();
CREATE TRIGGER repos_issue_relations AFTER UPDATE OF org_id ON repos
  FOR EACH ROW EXECUTE FUNCTION hagane_issue_relations_moved();
CREATE TRIGGER issues_relations_deleted AFTER UPDATE OF deleted_at ON issues
  FOR EACH ROW EXECUTE FUNCTION hagane_issue_relations_deleted();

REVOKE ALL ON FUNCTION hagane_reads_issue(uuid), hagane_may_link(uuid, uuid, text), hagane_rank_sub_issue(uuid, uuid, float8),
  hagane_lock_issue_relations(uuid, uuid), hagane_lock_issue_pair(uuid, uuid), hagane_sub_issues_closed(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_reads_issue(uuid), hagane_may_link(uuid, uuid, text), hagane_rank_sub_issue(uuid, uuid, float8),
  hagane_lock_issue_relations(uuid, uuid), hagane_lock_issue_pair(uuid, uuid), hagane_sub_issues_closed(uuid) TO hagane_app;

ALTER TABLE issue_links ENABLE ROW LEVEL SECURITY;
CREATE POLICY issue_links_read ON issue_links FOR SELECT TO hagane_app
  USING (hagane_reads_issue(source_id) AND hagane_reads_issue(target_id));
CREATE POLICY issue_links_insert ON issue_links FOR INSERT TO hagane_app
  WITH CHECK (hagane_may_link(source_id, target_id, kind) AND created_by IS NOT DISTINCT FROM hagane_current_principal());
CREATE POLICY issue_links_delete ON issue_links FOR DELETE TO hagane_app
  USING (hagane_may_link(source_id, target_id, kind));
GRANT SELECT, INSERT, DELETE ON issue_links TO hagane_app;

-- The GitHub format has sub-issues and dependencies (sub_issues,
-- issue_dependencies); Gitea has neither as webhooks.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_webhook_translates(fmt text, typ text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT fmt = 'hagane'
    OR typ IN (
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
      'pull_review_comment.deleted', 'issue.parent_changed', 'issue.sub_issues_changed', 'issue.links_changed')
$$;
-- +goose StatementEnd

-- Search gains parent-issue:, has:sub-issues, is:blocked and is:blocking.
-- Each counts only the issues the request reads.
DROP FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[], boolean);
-- +goose StatementBegin
CREATE FUNCTION hagane_search_issues(text_ text, kind_ text, state_ text, merged_ boolean, draft_ boolean,
  repos_ text[], orgs_ text[], author_ uuid, assignee_ uuid, labels_ text[], sort_ text, descending_ boolean,
  off_ integer, lim_ integer, only_ uuid[], confidential_ boolean, parent_ uuid, has_sub_ boolean, blocked_ boolean,
  blocking_ boolean)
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
      AND ($17 IS NULL OR i.parent_id = $17)
      AND (NOT $18 OR EXISTS (SELECT 1 FROM issues c WHERE c.parent_id = i.id AND c.deleted_at IS NULL AND hagane_reads_issue(c.id)))
      AND (NOT $19 OR EXISTS (SELECT 1 FROM issue_links l JOIN issues b ON b.id = l.source_id
        WHERE l.target_id = i.id AND l.kind = 'blocks' AND b.state = 'open' AND hagane_reads_issue(b.id)))
      AND (NOT $20 OR (i.state = 'open' AND EXISTS (SELECT 1 FROM issue_links l JOIN issues b ON b.id = l.target_id
        WHERE l.source_id = i.id AND l.kind = 'blocks' AND b.state = 'open' AND hagane_reads_issue(b.id))))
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
  $q$ USING text_, kind_, state_, merged_, draft_, author_, assignee_, labels_, sort_, descending_, off_, lim_, ids, pull_ids, only_,
    confidential_, parent_, coalesce(has_sub_, false), coalesce(blocked_, false), coalesce(blocking_, false);
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[], boolean, uuid, boolean, boolean, boolean) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[], boolean, uuid, boolean, boolean, boolean) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[], boolean, uuid, boolean, boolean, boolean);
-- +goose StatementBegin
CREATE FUNCTION hagane_search_issues(text_ text, kind_ text, state_ text, merged_ boolean, draft_ boolean,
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
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[], boolean) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[], boolean) TO hagane_app;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_webhook_translates(fmt text, typ text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT fmt = 'hagane'
    OR typ IN (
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
      'pull_review_comment.deleted')
$$;

CREATE OR REPLACE FUNCTION hagane_hide_issue_events(iid uuid) RETURNS void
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
DROP TRIGGER repos_issue_relations ON repos;
DROP TRIGGER issues_relations_deleted ON issues;
DROP TRIGGER issues_nest ON issues;
DROP TABLE issue_links;
DROP FUNCTION hagane_sub_issues_closed(uuid);
DROP FUNCTION hagane_issue_relations_deleted();
DROP FUNCTION hagane_rank_sub_issue(uuid, uuid, float8);
DROP FUNCTION hagane_issue_relations_moved();
DROP FUNCTION hagane_issue_links_check();
DROP FUNCTION hagane_issues_nest();
DROP FUNCTION hagane_lock_issue_pair(uuid, uuid);
DROP FUNCTION hagane_lock_issue_relations(uuid, uuid);
DROP FUNCTION hagane_may_link(uuid, uuid, text);
DROP FUNCTION hagane_reads_issue(uuid);
DROP INDEX issues_parent;
ALTER TABLE issues DROP COLUMN sub_issue_rank, DROP COLUMN parent_id;
