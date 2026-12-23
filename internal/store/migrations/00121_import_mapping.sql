-- +goose Up
-- Mapping people at a source to people here (docs/design/importers.md §5,
-- M4). An imported row keeps who wrote it there, and gains who that is here.

ALTER TABLE import_identities ADD COLUMN mapped_to uuid REFERENCES principals ON DELETE SET NULL,
  ADD COLUMN mapped_by uuid REFERENCES principals ON DELETE SET NULL,
  ADD COLUMN mapped_at timestamptz, -- when that last changed, to nobody too
  -- When what they wrote is next to be gone over, NULL once it is done. It
  -- is gone over twice: a page the importer was writing as the mapping
  -- changed may only be seen afterwards.
  ADD COLUMN map_due timestamptz;
CREATE INDEX import_identities_due ON import_identities (map_due) WHERE map_due IS NOT NULL;
CREATE INDEX import_identities_list ON import_identities (enterprise_id, lower(login), id);
CREATE INDEX issues_import_closed_by ON issues (import_closed_by) WHERE import_closed_by IS NOT NULL;
-- A mapped account's reaction is the person's, and still the account's.
ALTER TABLE reactions DROP CONSTRAINT reactions_whose, ADD CONSTRAINT reactions_whose CHECK (num_nonnulls(principal_id, import_identity_id) >= 1);

-- +goose StatementBegin
-- Who an account at a source is here.
CREATE FUNCTION hagane_import_person(identity uuid) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT mapped_to FROM import_identities WHERE id = identity
$$;

-- Fill in the person whenever the account is written, by the importer or
-- by hagane_import_apply. A row that names no account is left alone.
CREATE FUNCTION hagane_mapped_issues() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.import_author_id IS NOT NULL THEN NEW.author_id := hagane_import_person(NEW.import_author_id); END IF;
  IF NEW.import_closed_by IS NOT NULL THEN NEW.closed_by := hagane_import_person(NEW.import_closed_by); END IF;
  RETURN NEW;
END $$;
CREATE FUNCTION hagane_mapped_issue_comments() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.import_author_id IS NOT NULL THEN NEW.author_id := hagane_import_person(NEW.import_author_id); END IF;
  RETURN NEW;
END $$;
CREATE FUNCTION hagane_mapped_issue_refs() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.import_actor_id IS NOT NULL THEN NEW.actor_id := hagane_import_person(NEW.import_actor_id); END IF;
  RETURN NEW;
END $$;
CREATE FUNCTION hagane_mapped_issue_events() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.import_actor_id IS NOT NULL THEN NEW.actor_id := hagane_import_person(NEW.import_actor_id); END IF;
  RETURN NEW;
END $$;
CREATE FUNCTION hagane_mapped_pulls() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.import_merged_by IS NOT NULL THEN NEW.merged_by := hagane_import_person(NEW.import_merged_by); END IF;
  RETURN NEW;
END $$;
CREATE FUNCTION hagane_mapped_pull_reviews() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.import_author_id IS NOT NULL THEN NEW.author_id := hagane_import_person(NEW.import_author_id); END IF;
  IF NEW.import_dismissed_by IS NOT NULL THEN NEW.dismissed_by := hagane_import_person(NEW.import_dismissed_by); END IF;
  RETURN NEW;
END $$;
CREATE FUNCTION hagane_mapped_pull_review_comments() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.import_author_id IS NOT NULL THEN NEW.author_id := hagane_import_person(NEW.import_author_id); END IF;
  IF NEW.import_resolved_by IS NOT NULL THEN NEW.resolved_by := hagane_import_person(NEW.import_resolved_by); END IF;
  RETURN NEW;
END $$;

CREATE FUNCTION hagane_mapped_reactions() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE p uuid := hagane_import_person(NEW.import_identity_id);
BEGIN
  -- Two accounts of one person may have reacted alike; the second's stays its own.
  IF p IS NOT NULL AND EXISTS (SELECT 1 FROM reactions x WHERE x.issue_id = NEW.issue_id AND x.comment_id IS NOT DISTINCT FROM NEW.comment_id
      AND x.principal_id = p AND x.content = NEW.content AND x.import_identity_id IS DISTINCT FROM NEW.import_identity_id) THEN
    p := NULL;
  END IF;
  NEW.principal_id := p;
  RETURN NEW;
END $$;

-- Goes over what one account wrote, lim rows of a kind at a time. Whether
-- there was anything to do.
CREATE FUNCTION hagane_import_apply(lim int, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w import_identities; n int; total int := 0;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO w FROM import_identities WHERE map_due <= now_at ORDER BY map_due, id LIMIT 1 FOR NO KEY UPDATE SKIP LOCKED;
  IF NOT FOUND THEN RETURN false; END IF;
  UPDATE issues SET import_author_id = import_author_id WHERE ctid = ANY(ARRAY(SELECT t.ctid FROM issues t WHERE t.import_author_id = w.id AND t.author_id IS DISTINCT FROM w.mapped_to LIMIT lim));
  GET DIAGNOSTICS n = ROW_COUNT; total := total + n;
  UPDATE issues SET import_closed_by = import_closed_by WHERE ctid = ANY(ARRAY(SELECT t.ctid FROM issues t WHERE t.import_closed_by = w.id AND t.closed_by IS DISTINCT FROM w.mapped_to LIMIT lim));
  GET DIAGNOSTICS n = ROW_COUNT; total := total + n;
  UPDATE issue_comments SET import_author_id = import_author_id WHERE ctid = ANY(ARRAY(SELECT t.ctid FROM issue_comments t WHERE t.import_author_id = w.id AND t.author_id IS DISTINCT FROM w.mapped_to LIMIT lim));
  GET DIAGNOSTICS n = ROW_COUNT; total := total + n;
  UPDATE issue_refs SET import_actor_id = import_actor_id WHERE ctid = ANY(ARRAY(SELECT t.ctid FROM issue_refs t WHERE t.import_actor_id = w.id AND t.actor_id IS DISTINCT FROM w.mapped_to LIMIT lim));
  GET DIAGNOSTICS n = ROW_COUNT; total := total + n;
  UPDATE issue_events SET import_actor_id = import_actor_id WHERE ctid = ANY(ARRAY(SELECT t.ctid FROM issue_events t WHERE t.import_actor_id = w.id AND t.actor_id IS DISTINCT FROM w.mapped_to LIMIT lim));
  GET DIAGNOSTICS n = ROW_COUNT; total := total + n;
  UPDATE pulls SET import_merged_by = import_merged_by WHERE ctid = ANY(ARRAY(SELECT t.ctid FROM pulls t WHERE t.import_merged_by = w.id AND t.merged_by IS DISTINCT FROM w.mapped_to LIMIT lim));
  GET DIAGNOSTICS n = ROW_COUNT; total := total + n;
  UPDATE pull_reviews SET import_author_id = import_author_id WHERE ctid = ANY(ARRAY(SELECT t.ctid FROM pull_reviews t WHERE t.import_author_id = w.id AND t.author_id IS DISTINCT FROM w.mapped_to LIMIT lim));
  GET DIAGNOSTICS n = ROW_COUNT; total := total + n;
  UPDATE pull_reviews SET import_dismissed_by = import_dismissed_by WHERE ctid = ANY(ARRAY(SELECT t.ctid FROM pull_reviews t WHERE t.import_dismissed_by = w.id AND t.dismissed_by IS DISTINCT FROM w.mapped_to LIMIT lim));
  GET DIAGNOSTICS n = ROW_COUNT; total := total + n;
  UPDATE pull_review_comments SET import_author_id = import_author_id WHERE ctid = ANY(ARRAY(SELECT t.ctid FROM pull_review_comments t WHERE t.import_author_id = w.id AND t.author_id IS DISTINCT FROM w.mapped_to LIMIT lim));
  GET DIAGNOSTICS n = ROW_COUNT; total := total + n;
  UPDATE pull_review_comments SET import_resolved_by = import_resolved_by WHERE ctid = ANY(ARRAY(SELECT t.ctid FROM pull_review_comments t WHERE t.import_resolved_by = w.id AND t.resolved_by IS DISTINCT FROM w.mapped_to LIMIT lim));
  GET DIAGNOSTICS n = ROW_COUNT; total := total + n;
  UPDATE reactions SET import_identity_id = import_identity_id WHERE ctid = ANY(ARRAY(SELECT t.ctid FROM reactions t
    WHERE t.import_identity_id = w.id AND t.principal_id IS DISTINCT FROM w.mapped_to
      AND NOT EXISTS (SELECT 1 FROM reactions x WHERE w.mapped_to IS NOT NULL AND t.principal_id IS NULL AND x.issue_id = t.issue_id
        AND x.comment_id IS NOT DISTINCT FROM t.comment_id AND x.principal_id = w.mapped_to AND x.content = t.content) LIMIT lim));
  GET DIAGNOSTICS n = ROW_COUNT; total := total + n;
  IF total = 0 THEN
    UPDATE import_identities SET map_due = CASE WHEN w.map_due < w.mapped_at + interval '5 minutes' THEN w.mapped_at + interval '5 minutes' END WHERE id = w.id;
  END IF;
  RETURN true;
END $$;

-- How many confidential issues an account wrote or was assigned: whoever
-- it is mapped to may come to read them.
CREATE FUNCTION hagane_import_confidential(identity uuid) RETURNS int
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT count(*)::int FROM (
    SELECT i.id FROM issues i WHERE i.import_author_id = identity AND i.confidential AND i.deleted_at IS NULL
    UNION SELECT i.id FROM import_assignees a JOIN issues i ON i.id = a.issue_id
    WHERE a.identity_id = identity AND i.confidential AND i.deleted_at IS NULL) x
$$;

-- The accounts an enterprise's imports have met, by login.
CREATE FUNCTION hagane_import_identities(eid uuid, search text, host_ text, mapped boolean, after_login text, after_id uuid, lim int)
RETURNS TABLE (id uuid, host text, source_id text, login text, url text, mapped_to uuid, mapped_by uuid, mapped_at timestamptz,
  applying boolean, wrote int, confidential int)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT w.id, w.host, w.source_id, w.login, w.url, w.mapped_to, w.mapped_by, w.mapped_at, coalesce(w.map_due < w.mapped_at + interval '5 minutes', false),
    ((SELECT count(*) FROM issues x WHERE x.import_author_id = w.id) + (SELECT count(*) FROM issue_comments x WHERE x.import_author_id = w.id)
     + (SELECT count(*) FROM pull_reviews x WHERE x.import_author_id = w.id) + (SELECT count(*) FROM pull_review_comments x WHERE x.import_author_id = w.id))::int,
    hagane_import_confidential(w.id)
  FROM (SELECT * FROM import_identities i
    WHERE i.enterprise_id = eid AND hagane_idp_admin(eid, 'enterprise.imports.read')
      AND (search = '' OR strpos(lower(i.login), lower(search)) > 0) AND (host_ = '' OR i.host = host_)
      AND (mapped IS NULL OR (i.mapped_to IS NOT NULL) = mapped)
      AND (after_id IS NULL OR (lower(i.login), i.id) > (after_login, after_id))
    ORDER BY lower(i.login), i.id LIMIT lim) w
  ORDER BY lower(w.login), w.id
$$;

-- Maps accounts to people: changes is [{id, person}], a login or an
-- address that the identity provider gave, or '' for nobody. It says what
-- each would do, or why it can't, and does them if write_ and all can.
-- The person is found by what the caller typed, never by the account's login.
CREATE FUNCTION hagane_import_map(eid uuid, changes jsonb, write_ boolean, now_at timestamptz)
RETURNS TABLE (id uuid, host text, source_id text, login text, was uuid, person uuid, confidential int, problem text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x jsonb; w import_identities; p uuid[]; who text; seen uuid[] := '{}'; bad boolean := false; todo jsonb := '[]';
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.imports.write') THEN
    RAISE EXCEPTION 'not the caller''s to map' USING ERRCODE = 'insufficient_privilege';
  END IF;
  FOR x IN SELECT v FROM jsonb_array_elements(changes) WITH ORDINALITY e(v, n) ORDER BY n LOOP
    id := (x->>'id')::uuid; who := lower(btrim(x->>'person'));
    host := ''; source_id := ''; login := ''; was := NULL; person := NULL; confidential := 0; problem := '';
    SELECT * INTO w FROM import_identities i WHERE i.id = (x->>'id')::uuid AND i.enterprise_id = eid;
    IF NOT FOUND THEN
      problem := 'unknown_account';
    ELSE
      host := w.host; source_id := w.source_id; login := w.login; was := w.mapped_to; confidential := hagane_import_confidential(w.id);
      IF w.id = ANY(seen) THEN problem := 'listed_twice'; END IF;
      seen := seen || w.id;
      IF who <> '' THEN
        p := ARRAY(SELECT u.id FROM principals u WHERE u.enterprise_id = eid AND u.kind = 'user' AND u.deleted_at IS NULL AND (
          CASE WHEN strpos(who, '@') = 0 THEN lower(u.login) = who ELSE
            EXISTS (SELECT 1 FROM external_identities e JOIN identity_providers ip ON ip.id = e.provider_id AND ip.disabled_at IS NULL
              WHERE e.principal_id = u.id AND lower(e.email) = who)
            OR EXISTS (SELECT 1 FROM scim_users s JOIN identity_providers ip ON ip.id = s.provider_id AND ip.disabled_at IS NULL, jsonb_array_elements(s.emails) e
              WHERE s.principal_id = u.id AND lower(e->>'value') = who) END));
        person := p[1];
        IF cardinality(p) = 0 THEN problem := 'unknown_person';
        ELSIF cardinality(p) > 1 THEN person := NULL; problem := 'several_people'; END IF;
      END IF;
    END IF;
    bad := bad OR problem <> '';
    todo := todo || jsonb_build_object('id', w.id, 'person', person);
    RETURN NEXT;
  END LOOP;
  IF write_ AND NOT bad THEN
    UPDATE import_identities i SET mapped_to = (t->>'person')::uuid, mapped_by = hagane_current_principal(), mapped_at = now_at, map_due = now_at
    FROM jsonb_array_elements(todo) t WHERE i.id = (t->>'id')::uuid AND i.mapped_to IS DISTINCT FROM (t->>'person')::uuid;
  END IF;
END $$;

CREATE OR REPLACE FUNCTION hagane_import_open(oid uuid, iid uuid, irid uuid, tip text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos;
BEGIN
  IF hagane_import_lock(oid, iid) IS DISTINCT FROM 'imported' THEN
    RAISE EXCEPTION 'the import isn''t ready' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  SELECT * INTO r FROM import_repos x WHERE x.id = irid AND x.import_id = iid AND x.state = 'imported';
  IF NOT FOUND THEN
    RAISE EXCEPTION 'the repo hasn''t arrived' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  UPDATE repos SET importing = false, import_generation = r.generation, archived = r.archived, updated_at = now_at, version = version + 1
  WHERE id = r.repo_id AND importing AND deleted_at IS NULL;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'the repo isn''t being imported' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  -- Who was assigned or asked for a review there is here too, if they are
  -- mapped to someone who may read it.
  INSERT INTO issue_assignees (issue_id, principal_id)
  SELECT DISTINCT i.id, p.id FROM issues i JOIN import_assignees a ON a.issue_id = i.id
    JOIN import_identities w ON w.id = a.identity_id JOIN principals p ON p.id = w.mapped_to AND p.deleted_at IS NULL
  WHERE i.repo_id = r.repo_id AND i.deleted_at IS NULL
    AND ARRAY['repo.issues.read', CASE WHEN i.confidential THEN 'repo.issues.confidential.read' ELSE 'repo.issues.read' END]
        <@ hagane_effective_repo_perms(p.id, NULL, r.repo_id)
  ON CONFLICT DO NOTHING;
  INSERT INTO pull_review_requests (issue_id, principal_id, at)
  SELECT DISTINCT i.id, p.id, now_at FROM issues i JOIN import_reviewers a ON a.issue_id = i.id
    JOIN import_identities w ON w.id = a.identity_id JOIN principals p ON p.id = w.mapped_to AND p.deleted_at IS NULL
  WHERE i.repo_id = r.repo_id AND i.deleted_at IS NULL AND i.state = 'open' AND i.author_id IS DISTINCT FROM p.id
    AND 'repo.pulls.read' = ANY(hagane_effective_repo_perms(p.id, NULL, r.repo_id))
  ON CONFLICT DO NOTHING;
  -- Numbers go on after the source's highest, a pull request's too.
  INSERT INTO issue_numbers (repo_id, last)
  SELECT r.repo_id, greatest(r.last_number, (SELECT max(i.number) FROM issues i WHERE i.repo_id = r.repo_id), 0)
  ON CONFLICT (repo_id) DO UPDATE SET last = greatest(issue_numbers.last, excluded.last);
  UPDATE import_repos SET state = 'finished', updated_at = now_at WHERE id = irid;
  UPDATE imports i SET finished_at = now_at
  WHERE i.id = iid AND NOT EXISTS (SELECT 1 FROM import_repos x WHERE x.import_id = iid AND x.state <> 'finished');
  IF tip <> '' THEN
    INSERT INTO graph_builds (repo_id, branch, commit_id, queued_at, not_before)
    SELECT p.id, p.default_branch, tip, now_at, now_at FROM repos p WHERE p.id = r.repo_id
    ON CONFLICT (repo_id, branch) DO UPDATE SET commit_id = excluded.commit_id, not_before = excluded.not_before;
  END IF;
END $$;

CREATE OR REPLACE FUNCTION hagane_import_issue_assignees(ids uuid[]) RETURNS TABLE (issue_id uuid, identity_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT a.issue_id, a.identity_id FROM import_assignees a JOIN import_identities i ON i.id = a.identity_id
  WHERE a.issue_id = ANY(ids) AND hagane_sees_issue(a.issue_id)
    AND NOT EXISTS (SELECT 1 FROM issue_assignees x WHERE x.issue_id = a.issue_id AND x.principal_id = i.mapped_to) ORDER BY lower(i.login)
$$;

CREATE OR REPLACE FUNCTION hagane_import_pull_reviewers(ids uuid[]) RETURNS TABLE (issue_id uuid, identity_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT a.issue_id, a.identity_id FROM import_reviewers a JOIN import_identities i ON i.id = a.identity_id JOIN pulls p ON p.issue_id = a.issue_id
  WHERE a.issue_id = ANY(ids) AND 'repo.pulls.read' = ANY(hagane_request_repo_perms(p.repo_id))
    AND NOT EXISTS (SELECT 1 FROM pull_review_requests x WHERE x.issue_id = a.issue_id AND x.principal_id = i.mapped_to) ORDER BY lower(i.login)
$$;
-- +goose StatementEnd
CREATE TRIGGER issues_mapped BEFORE INSERT OR UPDATE OF import_author_id, import_closed_by ON issues
  FOR EACH ROW WHEN (NEW.import_author_id IS NOT NULL OR NEW.import_closed_by IS NOT NULL) EXECUTE FUNCTION hagane_mapped_issues();
CREATE TRIGGER issue_comments_mapped BEFORE INSERT OR UPDATE OF import_author_id ON issue_comments
  FOR EACH ROW WHEN (NEW.import_author_id IS NOT NULL) EXECUTE FUNCTION hagane_mapped_issue_comments();
CREATE TRIGGER issue_refs_mapped BEFORE INSERT OR UPDATE OF import_actor_id ON issue_refs
  FOR EACH ROW WHEN (NEW.import_actor_id IS NOT NULL) EXECUTE FUNCTION hagane_mapped_issue_refs();
CREATE TRIGGER issue_events_mapped BEFORE INSERT OR UPDATE OF import_actor_id ON issue_events
  FOR EACH ROW WHEN (NEW.import_actor_id IS NOT NULL) EXECUTE FUNCTION hagane_mapped_issue_events();
CREATE TRIGGER pulls_mapped BEFORE INSERT OR UPDATE OF import_merged_by ON pulls
  FOR EACH ROW WHEN (NEW.import_merged_by IS NOT NULL) EXECUTE FUNCTION hagane_mapped_pulls();
CREATE TRIGGER pull_reviews_mapped BEFORE INSERT OR UPDATE OF import_author_id, import_dismissed_by ON pull_reviews
  FOR EACH ROW WHEN (NEW.import_author_id IS NOT NULL OR NEW.import_dismissed_by IS NOT NULL) EXECUTE FUNCTION hagane_mapped_pull_reviews();
CREATE TRIGGER pull_review_comments_mapped BEFORE INSERT OR UPDATE OF import_author_id, import_resolved_by ON pull_review_comments
  FOR EACH ROW WHEN (NEW.import_author_id IS NOT NULL OR NEW.import_resolved_by IS NOT NULL) EXECUTE FUNCTION hagane_mapped_pull_review_comments();
CREATE TRIGGER reactions_mapped BEFORE INSERT OR UPDATE OF import_identity_id ON reactions
  FOR EACH ROW WHEN (NEW.import_identity_id IS NOT NULL) EXECUTE FUNCTION hagane_mapped_reactions();
REVOKE ALL ON FUNCTION hagane_import_person(uuid), hagane_import_confidential(uuid), hagane_mapped_issues(), hagane_mapped_issue_comments(), hagane_mapped_issue_refs(), hagane_mapped_issue_events(), hagane_mapped_pulls(), hagane_mapped_pull_reviews(), hagane_mapped_pull_review_comments(), hagane_mapped_reactions(),
  hagane_import_apply(int, timestamptz), hagane_import_identities(uuid, text, text, boolean, text, uuid, int),
  hagane_import_map(uuid, jsonb, boolean, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_apply(int, timestamptz), hagane_import_identities(uuid, text, text, boolean, text, uuid, int),
  hagane_import_map(uuid, jsonb, boolean, timestamptz) TO hagane_app;

-- What else M4 brings: whole orgs, and Git LFS files.
ALTER TABLE import_repos DROP CONSTRAINT import_repos_phase_check, ADD CONSTRAINT import_repos_phase_check
  CHECK (phase IN ('repo', 'git', 'labels', 'issues', 'comments', 'pulls', 'events', 'reactions', 'refs', 'lfs', 'scan'));
-- +goose StatementBegin
-- The repos that come over in the same import, by what they are called
-- there: what names one of them names the one here.
CREATE FUNCTION hagane_import_siblings(irid uuid, held uuid) RETURNS TABLE (source text, name text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos;
BEGIN
  r := hagane_import_held(irid, held);
  RETURN QUERY SELECT x.source, o.login || '/' || x.name FROM import_repos x JOIN imports i ON i.id = x.import_id JOIN orgs o ON o.id = i.org_id
  WHERE x.import_id = r.import_id AND x.id <> r.id AND x.state <> 'cancelled';
END $$;

-- The Git LFS files the repo has so far.
CREATE FUNCTION hagane_import_files(irid uuid, held uuid) RETURNS TABLE (oid text, size bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos;
BEGIN
  r := hagane_import_held(irid, held);
  RETURN QUERY SELECT DISTINCT o.oid, o.size FROM lfs_links l JOIN lfs_objects o ON o.id = l.object_id WHERE l.repo_id = r.repo_id;
END $$;

-- The enterprise whose storage they go to; NULL once the lease is lost.
CREATE FUNCTION hagane_import_enterprise(irid uuid, held uuid) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos;
BEGIN
  r := hagane_import_held(irid, held);
  RETURN (SELECT p.enterprise_id FROM repos p WHERE p.id = r.repo_id);
END $$;

-- Changes an import: which files it may do without until it is over, and
-- the rest until it starts. A repo renamed or shown to others is planned
-- again.
CREATE OR REPLACE FUNCTION hagane_update_import(oid uuid, iid uuid, lfs boolean, repos_ jsonb, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE st text := coalesce(hagane_import_lock(oid, iid), '');
BEGIN
  IF st NOT IN ('planning', 'planned') AND (st NOT IN ('importing', 'imported') OR jsonb_array_length(repos_) > 0) THEN
    RAISE EXCEPTION 'the import has started' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  UPDATE imports SET accept_missing_lfs = coalesce(lfs, accept_missing_lfs) WHERE id = iid;
  UPDATE import_repos r SET name = coalesce(v->>'name', r.name), visibility = coalesce(v->>'visibility', r.visibility),
    state = 'planning', not_before = now_at, attempts = 0, last_error = '', lease = NULL, leased_until = NULL, updated_at = now_at
  FROM jsonb_array_elements(repos_) v
  WHERE r.import_id = iid AND r.id = (v->>'id')::uuid
    AND (coalesce(v->>'name', r.name), coalesce(v->>'visibility', r.visibility)) <> (r.name, r.visibility);
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_import_siblings(uuid, uuid), hagane_import_files(uuid, uuid), hagane_import_enterprise(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_siblings(uuid, uuid), hagane_import_files(uuid, uuid), hagane_import_enterprise(uuid, uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_import_enterprise(uuid, uuid);
DROP FUNCTION hagane_import_files(uuid, uuid);
DROP FUNCTION hagane_import_siblings(uuid, uuid);
UPDATE import_repos SET phase = 'refs' WHERE phase = 'lfs';
ALTER TABLE import_repos DROP CONSTRAINT import_repos_phase_check, ADD CONSTRAINT import_repos_phase_check
  CHECK (phase IN ('repo', 'git', 'labels', 'issues', 'comments', 'pulls', 'events', 'reactions', 'refs', 'scan'));
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_update_import(oid uuid, iid uuid, lfs boolean, repos_ jsonb, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF coalesce(hagane_import_lock(oid, iid), '') NOT IN ('planning', 'planned') THEN
    RAISE EXCEPTION 'the import has started' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  UPDATE imports SET accept_missing_lfs = coalesce(lfs, accept_missing_lfs) WHERE id = iid;
  UPDATE import_repos r SET name = coalesce(v->>'name', r.name), visibility = coalesce(v->>'visibility', r.visibility),
    state = 'planning', not_before = now_at, attempts = 0, last_error = '', lease = NULL, leased_until = NULL, updated_at = now_at
  FROM jsonb_array_elements(repos_) v
  WHERE r.import_id = iid AND r.id = (v->>'id')::uuid
    AND (coalesce(v->>'name', r.name), coalesce(v->>'visibility', r.visibility)) <> (r.name, r.visibility);
END $$;
-- +goose StatementEnd
DROP TRIGGER issues_mapped ON issues;
DROP TRIGGER issue_comments_mapped ON issue_comments;
DROP TRIGGER issue_refs_mapped ON issue_refs;
DROP TRIGGER issue_events_mapped ON issue_events;
DROP TRIGGER pulls_mapped ON pulls;
DROP TRIGGER pull_reviews_mapped ON pull_reviews;
DROP TRIGGER pull_review_comments_mapped ON pull_review_comments;
DROP TRIGGER reactions_mapped ON reactions;
-- What was mapped is nobody's again.
UPDATE issues SET author_id = NULL WHERE import_author_id IS NOT NULL AND author_id IS NOT NULL;
UPDATE issues SET closed_by = NULL WHERE import_closed_by IS NOT NULL AND closed_by IS NOT NULL;
UPDATE issue_comments SET author_id = NULL WHERE import_author_id IS NOT NULL AND author_id IS NOT NULL;
UPDATE issue_refs SET actor_id = NULL WHERE import_actor_id IS NOT NULL AND actor_id IS NOT NULL;
UPDATE issue_events SET actor_id = NULL WHERE import_actor_id IS NOT NULL AND actor_id IS NOT NULL;
UPDATE pulls SET merged_by = NULL WHERE import_merged_by IS NOT NULL AND merged_by IS NOT NULL;
UPDATE pull_reviews SET author_id = NULL WHERE import_author_id IS NOT NULL AND author_id IS NOT NULL;
UPDATE pull_reviews SET dismissed_by = NULL WHERE import_dismissed_by IS NOT NULL AND dismissed_by IS NOT NULL;
UPDATE pull_review_comments SET author_id = NULL WHERE import_author_id IS NOT NULL AND author_id IS NOT NULL;
UPDATE pull_review_comments SET resolved_by = NULL WHERE import_resolved_by IS NOT NULL AND resolved_by IS NOT NULL;
UPDATE reactions SET principal_id = NULL WHERE import_identity_id IS NOT NULL;
ALTER TABLE reactions DROP CONSTRAINT reactions_whose, ADD CONSTRAINT reactions_whose CHECK (num_nonnulls(principal_id, import_identity_id) = 1);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_import_open(oid uuid, iid uuid, irid uuid, tip text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos;
BEGIN
  IF hagane_import_lock(oid, iid) IS DISTINCT FROM 'imported' THEN
    RAISE EXCEPTION 'the import isn''t ready' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  SELECT * INTO r FROM import_repos x WHERE x.id = irid AND x.import_id = iid AND x.state = 'imported';
  IF NOT FOUND THEN
    RAISE EXCEPTION 'the repo hasn''t arrived' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  UPDATE repos SET importing = false, import_generation = r.generation, archived = r.archived, updated_at = now_at, version = version + 1
  WHERE id = r.repo_id AND importing AND deleted_at IS NULL;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'the repo isn''t being imported' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  -- Numbers go on after the source's highest, a pull request's too.
  INSERT INTO issue_numbers (repo_id, last)
  SELECT r.repo_id, greatest(r.last_number, (SELECT max(i.number) FROM issues i WHERE i.repo_id = r.repo_id), 0)
  ON CONFLICT (repo_id) DO UPDATE SET last = greatest(issue_numbers.last, excluded.last);
  UPDATE import_repos SET state = 'finished', updated_at = now_at WHERE id = irid;
  UPDATE imports i SET finished_at = now_at
  WHERE i.id = iid AND NOT EXISTS (SELECT 1 FROM import_repos x WHERE x.import_id = iid AND x.state <> 'finished');
  IF tip <> '' THEN
    INSERT INTO graph_builds (repo_id, branch, commit_id, queued_at, not_before)
    SELECT p.id, p.default_branch, tip, now_at, now_at FROM repos p WHERE p.id = r.repo_id
    ON CONFLICT (repo_id, branch) DO UPDATE SET commit_id = excluded.commit_id, not_before = excluded.not_before;
  END IF;
END $$;

CREATE OR REPLACE FUNCTION hagane_import_issue_assignees(ids uuid[]) RETURNS TABLE (issue_id uuid, identity_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT a.issue_id, a.identity_id FROM import_assignees a JOIN import_identities i ON i.id = a.identity_id
  WHERE a.issue_id = ANY(ids) AND hagane_sees_issue(a.issue_id) ORDER BY lower(i.login)
$$;

CREATE OR REPLACE FUNCTION hagane_import_pull_reviewers(ids uuid[]) RETURNS TABLE (issue_id uuid, identity_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT a.issue_id, a.identity_id FROM import_reviewers a JOIN import_identities i ON i.id = a.identity_id JOIN pulls p ON p.issue_id = a.issue_id
  WHERE a.issue_id = ANY(ids) AND 'repo.pulls.read' = ANY(hagane_request_repo_perms(p.repo_id)) ORDER BY lower(i.login)
$$;
-- +goose StatementEnd
DROP FUNCTION hagane_import_map(uuid, jsonb, boolean, timestamptz);
DROP FUNCTION hagane_import_identities(uuid, text, text, boolean, text, uuid, int);
DROP FUNCTION hagane_import_confidential(uuid);
DROP FUNCTION hagane_import_apply(int, timestamptz);
DROP FUNCTION hagane_mapped_issues();
DROP FUNCTION hagane_mapped_issue_comments();
DROP FUNCTION hagane_mapped_issue_refs();
DROP FUNCTION hagane_mapped_issue_events();
DROP FUNCTION hagane_mapped_pulls();
DROP FUNCTION hagane_mapped_pull_reviews();
DROP FUNCTION hagane_mapped_pull_review_comments();
DROP FUNCTION hagane_mapped_reactions();
DROP FUNCTION hagane_import_person(uuid);
DROP INDEX issues_import_closed_by;
DROP INDEX import_identities_list;
ALTER TABLE import_identities DROP COLUMN mapped_to, DROP COLUMN mapped_by, DROP COLUMN mapped_at, DROP COLUMN map_due;
