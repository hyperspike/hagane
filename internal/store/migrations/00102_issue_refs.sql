-- +goose Up
-- References between issues and pull requests (docs/design/collaboration.md
-- §2): what a body or a comment names, found by internal/refs as it is
-- written. A row is made only for a target its writer could read. It is
-- shown only to those who can read both ends, whenever they look.
CREATE TABLE issue_refs (
  id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  source_issue   uuid NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
  -- What in the source names it: a comment, or a pull request's submitted
  -- review or line comment. All null: the source's own body.
  source_comment uuid REFERENCES issue_comments(id) ON DELETE CASCADE,
  source_review  uuid REFERENCES pull_reviews(id) ON DELETE CASCADE,
  source_line    uuid REFERENCES pull_review_comments(id) ON DELETE CASCADE,
  target_issue   uuid NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
  actor_id       uuid REFERENCES principals(id) ON DELETE SET NULL,
  -- A closing keyword came before it. Only a pull request's body closes.
  closes         boolean NOT NULL DEFAULT false,
  at             timestamptz NOT NULL,
  pos            bigint NOT NULL DEFAULT nextval('issue_timeline_pos'),
  CHECK (source_issue <> target_issue),
  CHECK (num_nonnulls(source_comment, source_review, source_line) <= CASE WHEN closes THEN 0 ELSE 1 END)
);
CREATE UNIQUE INDEX issue_refs_one ON issue_refs (source_issue, coalesce(source_comment, source_review, source_line, '00000000-0000-0000-0000-000000000000'), target_issue);
CREATE INDEX issue_refs_target ON issue_refs (target_issue, at);
CREATE INDEX issue_refs_comment ON issue_refs (source_comment) WHERE source_comment IS NOT NULL;
CREATE INDEX issue_refs_review ON issue_refs (source_review) WHERE source_review IS NOT NULL;
CREATE INDEX issue_refs_line ON issue_refs (source_line) WHERE source_line IS NOT NULL;
-- Read and written only through the functions below.
ALTER TABLE issue_refs ENABLE ROW LEVEL SECURITY;

-- +goose StatementBegin
-- What names refer to, whoever may see it: owners, repos and numbers are
-- parallel, an empty owner meaning repo rid's own.
CREATE FUNCTION hagane_ref_targets(rid uuid, owners text[], names text[], numbers bigint[])
RETURNS TABLE (ord bigint, issue_id uuid, repo_id uuid, kind text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT w.ord, i.id, i.repo_id, i.kind
  FROM unnest(owners, names, numbers) WITH ORDINALITY AS w(owner, name, number, ord)
  CROSS JOIN LATERAL (
    SELECT rid AS id WHERE w.owner = ''
    UNION ALL
    SELECT r.id FROM repos r JOIN orgs o ON o.id = r.org_id
    WHERE w.owner <> '' AND lower(o.login) = lower(w.owner) AND lower(r.name) = lower(w.name) AND r.deleted_at IS NULL
  ) t
  JOIN issues i ON i.repo_id = t.id AND i.number = w.number AND i.deleted_at IS NULL
$$;

-- Whether perms on a repo read its issues, or its pull requests.
CREATE FUNCTION hagane_reads_kind(perms text[], kind text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT 'repo.issues.read' = ANY(perms) AND (kind = 'issue' OR 'repo.pulls.read' = ANY(perms))
$$;

-- Those of the names the request can read, to link to.
CREATE FUNCTION hagane_ref_links(rid uuid, owners text[], names text[], numbers bigint[])
RETURNS TABLE (ord bigint, owner text, repo text, number bigint, kind text, title text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH t AS (SELECT * FROM hagane_ref_targets(rid, owners, names, numbers)),
  pm AS (SELECT * FROM hagane_request_repos_perms(ARRAY(SELECT DISTINCT repo_id FROM t)))
  SELECT t.ord, o.login, r.name, i.number, i.kind, i.title
  FROM t JOIN pm ON pm.repo_id = t.repo_id AND hagane_reads_kind(pm.perms, t.kind)
  JOIN issues i ON i.id = t.issue_id JOIN repos r ON r.id = t.repo_id JOIN orgs o ON o.id = r.org_id
$$;

-- Makes the references of an issue's body (comment_, review_ and line_
-- null), or of one of its comments, reviews or line comments, what its text
-- now names. A pending review has none: only its author may know of it. A reference it had already keeps its
-- place and its writer. One the caller can't read stays if the text still
-- names it, and isn't made if it doesn't exist yet; neither is said.
CREATE FUNCTION hagane_set_issue_refs(src uuid, comment_ uuid, review_ uuid, line_ uuid, owners text[], names text[], numbers bigint[], closing boolean[], now_at timestamptz)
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

-- What refers to an issue, for its timeline: each issue and pull request
-- once, where it first did, if the request can read it.
CREATE FUNCTION hagane_issue_referrers(target uuid)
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

-- What pull request pull closes when it merges: open issues its body names
-- so, in its enterprise, while its base is the default branch.
CREATE FUNCTION hagane_pull_closing(pull uuid) RETURNS TABLE (issue_id uuid, repo_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT i.id, i.repo_id
  FROM pulls p JOIN repos r ON r.id = p.repo_id AND r.default_branch = p.base_ref
  JOIN issue_refs f ON f.source_issue = p.issue_id AND f.closes
  JOIN issues i ON i.id = f.target_issue AND i.kind = 'issue' AND i.deleted_at IS NULL
  JOIN repos ir ON ir.id = i.repo_id AND ir.enterprise_id = r.enterprise_id AND ir.deleted_at IS NULL
  WHERE p.issue_id = pull
$$;

-- The other end of closing references, that the request can read: for a
-- pull request, the issues it closes; for an issue, the open pull requests
-- that would close it.
CREATE FUNCTION hagane_closing_links(iid uuid)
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

-- Closes, as p with credential c (null: p's own permissions), the open
-- issues that pull request pull closes and those of repo rid numbered
-- numbers, which commits named. p must be able to close each one
-- themselves: triage on its repo, or it is theirs. The rest stay open.
-- via goes in the timeline of rid's own issues; another repo's readers may
-- not be able to read rid. Not for hagane_app to call.
CREATE FUNCTION hagane_close_issues(p uuid, c uuid, pull uuid, rid uuid, numbers bigint[], via jsonb, now_at timestamptz)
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

-- The same as the request, whose handler emits and audits.
CREATE FUNCTION hagane_request_close_issues(pull uuid, rid uuid, numbers bigint[], via jsonb, now_at timestamptz)
RETURNS TABLE (issue_id uuid, repo_id uuid, number bigint, title text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT 'repo.pulls.merge' = ANY(hagane_request_repo_perms(rid))
     OR NOT EXISTS (SELECT 1 FROM pulls x WHERE x.issue_id = pull AND x.repo_id = rid AND x.merged_at IS NOT NULL) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  RETURN QUERY SELECT * FROM hagane_close_issues(hagane_current_principal(), hagane_current_credential(), pull, rid, numbers, via, now_at);
END $$;

-- The same for a worker (a push, the merge queue), as whoever pushed or
-- queued, with its audit records and events. pull may be null.
CREATE FUNCTION hagane_worker_close_issues(actor uuid, pull uuid, rid uuid, numbers bigint[], via jsonb, op text, now_at timestamptz) RETURNS int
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

-- Whether branch is repo rid's default, for the push worker.
CREATE FUNCTION hagane_push_default_branch(rid uuid, branch text) RETURNS boolean
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN EXISTS (SELECT 1 FROM repos r WHERE r.id = rid AND r.default_branch = branch);
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_ref_targets(uuid, text[], text[], bigint[]), hagane_ref_links(uuid, text[], text[], bigint[]),
  hagane_set_issue_refs(uuid, uuid, uuid, uuid, text[], text[], bigint[], boolean[], timestamptz), hagane_issue_referrers(uuid),
  hagane_pull_closing(uuid), hagane_closing_links(uuid),
  hagane_close_issues(uuid, uuid, uuid, uuid, bigint[], jsonb, timestamptz),
  hagane_request_close_issues(uuid, uuid, bigint[], jsonb, timestamptz),
  hagane_worker_close_issues(uuid, uuid, uuid, bigint[], jsonb, text, timestamptz),
  hagane_push_default_branch(uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_ref_links(uuid, text[], text[], bigint[]),
  hagane_set_issue_refs(uuid, uuid, uuid, uuid, text[], text[], bigint[], boolean[], timestamptz), hagane_issue_referrers(uuid),
  hagane_closing_links(uuid), hagane_request_close_issues(uuid, uuid, bigint[], jsonb, timestamptz),
  hagane_worker_close_issues(uuid, uuid, uuid, bigint[], jsonb, text, timestamptz),
  hagane_push_default_branch(uuid, text) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_push_default_branch(uuid, text);
DROP FUNCTION hagane_worker_close_issues(uuid, uuid, uuid, bigint[], jsonb, text, timestamptz);
DROP FUNCTION hagane_request_close_issues(uuid, uuid, bigint[], jsonb, timestamptz);
DROP FUNCTION hagane_close_issues(uuid, uuid, uuid, uuid, bigint[], jsonb, timestamptz);
DROP FUNCTION hagane_closing_links(uuid);
DROP FUNCTION hagane_pull_closing(uuid);
DROP FUNCTION hagane_issue_referrers(uuid);
DROP FUNCTION hagane_set_issue_refs(uuid, uuid, uuid, uuid, text[], text[], bigint[], boolean[], timestamptz);
DROP FUNCTION hagane_ref_links(uuid, text[], text[], bigint[]);
DROP FUNCTION hagane_reads_kind(text[], text);
DROP FUNCTION hagane_ref_targets(uuid, text[], text[], bigint[]);
DROP TABLE issue_refs;
