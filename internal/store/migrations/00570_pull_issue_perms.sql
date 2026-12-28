-- +goose Up
-- A pull request is an issue row (kind 'pull') with a pulls row. Its
-- issue row was gated on issue permissions only, so a credential with the
-- pull request permissions and none of the issue ones (an Actions job
-- token with pull-requests: write, as on GitHub) couldn't number, insert or
-- read a pull request: createPull failed 42501 in hagane_next_issue_number.
-- Now a pull request's issue row and timeline go by either permission:
--
--   - numbering: repo.issues.create numbers an issue; it or
--     repo.pulls.create numbers a pull request;
--   - the issue row: inserted with repo.issues.create, or for a pull
--     request repo.pulls.create; read and updated with repo.issues.read, or
--     for a pull request repo.pulls.read (what a row may be updated to is
--     still the server's to check, as before);
--   - its timeline (issue_events): read and written likewise.
--
-- An issue's rows stay issue permissions' alone.

-- What reads (or writes) an issue row of kind: the issue permission, and
-- for a pull request the pull request one too.
-- +goose StatementBegin
CREATE FUNCTION hagane_kind_perms(kind text, for_write boolean) RETURNS text[]
LANGUAGE sql IMMUTABLE AS $$
  SELECT CASE WHEN for_write THEN
    CASE WHEN kind = 'pull' THEN ARRAY['repo.issues.create', 'repo.pulls.create'] ELSE ARRAY['repo.issues.create'] END
  ELSE
    CASE WHEN kind = 'pull' THEN ARRAY['repo.issues.read', 'repo.pulls.read'] ELSE ARRAY['repo.issues.read'] END
  END
$$;
-- +goose StatementEnd

-- Whether the request reads issue iid's timeline: its kind's read
-- permissions, and (00104) its confidentiality. SECURITY DEFINER to read
-- its kind past issues' RLS, which needs the same.
-- +goose StatementBegin
CREATE FUNCTION hagane_request_reads_issue_events(iid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM issues i WHERE i.id = iid
    AND hagane_request_repo_perms(i.repo_id) && hagane_kind_perms(i.kind, false))
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_request_reads_issue_events(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_request_reads_issue_events(uuid) TO hagane_app;

-- 00036's, by kind. The one-argument form numbers an issue, as it did
-- (hagane_transfer_issue, 00267, calls it).
-- +goose StatementBegin
CREATE FUNCTION hagane_next_issue_number(rid uuid, kind text) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  n bigint;
BEGIN
  IF kind NOT IN ('issue', 'pull') THEN
    RAISE EXCEPTION 'no such kind: %', kind USING ERRCODE = '22023';
  END IF;
  IF NOT hagane_request_repo_perms(rid) && hagane_kind_perms(kind, true) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  INSERT INTO issue_numbers (repo_id, last) VALUES (rid, 1)
  ON CONFLICT (repo_id) DO UPDATE SET last = issue_numbers.last + 1
  RETURNING last INTO n;
  RETURN n;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_next_issue_number(uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_next_issue_number(uuid, text) TO hagane_app;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_next_issue_number(rid uuid) RETURNS bigint
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT hagane_next_issue_number(rid, 'issue')
$$;
-- +goose StatementEnd

-- 00104's, by kind.
DROP POLICY issues_read ON issues;
CREATE POLICY issues_read ON issues FOR SELECT TO hagane_app
  USING (hagane_request_repo_perms(repo_id) && hagane_kind_perms(kind, false)
    AND (NOT confidential OR hagane_request_sees_confidential(repo_id, id, author_id, on_behalf_of)));
DROP POLICY issues_update ON issues;
CREATE POLICY issues_update ON issues FOR UPDATE TO hagane_app
  USING (hagane_request_repo_perms(repo_id) && hagane_kind_perms(kind, false)
    AND (NOT confidential OR hagane_request_sees_confidential(repo_id, id, author_id, on_behalf_of)));
-- 00036's, by kind.
DROP POLICY issues_insert ON issues;
CREATE POLICY issues_insert ON issues FOR INSERT TO hagane_app
  WITH CHECK (hagane_request_repo_perms(repo_id) && hagane_kind_perms(kind, true));

-- 00156's and 00036's, by the issue's kind.
DROP POLICY issue_events_read ON issue_events;
CREATE POLICY issue_events_read ON issue_events FOR SELECT TO hagane_app
  USING (hagane_request_reads_issue_events(issue_id) AND hagane_sees_issue(issue_id)
    AND (project_id IS NULL OR 'project.read' = ANY(hagane_request_project_perms(project_id))));
DROP POLICY issue_events_insert ON issue_events;
CREATE POLICY issue_events_insert ON issue_events FOR INSERT TO hagane_app
  WITH CHECK (hagane_request_reads_issue_events(issue_id)
    AND EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.repo_id = issue_events.repo_id));

-- +goose Down
DROP POLICY issue_events_insert ON issue_events;
CREATE POLICY issue_events_insert ON issue_events FOR INSERT TO hagane_app
  WITH CHECK ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id))
    AND EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.repo_id = issue_events.repo_id));
DROP POLICY issue_events_read ON issue_events;
CREATE POLICY issue_events_read ON issue_events FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) AND hagane_sees_issue(issue_id)
    AND (project_id IS NULL OR 'project.read' = ANY(hagane_request_project_perms(project_id))));
DROP POLICY issues_insert ON issues;
CREATE POLICY issues_insert ON issues FOR INSERT TO hagane_app
  WITH CHECK ('repo.issues.create' = ANY(hagane_request_repo_perms(repo_id)));
DROP POLICY issues_update ON issues;
CREATE POLICY issues_update ON issues FOR UPDATE TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id))
    AND (NOT confidential OR hagane_request_sees_confidential(repo_id, id, author_id, on_behalf_of)));
DROP POLICY issues_read ON issues;
CREATE POLICY issues_read ON issues FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id))
    AND (NOT confidential OR hagane_request_sees_confidential(repo_id, id, author_id, on_behalf_of)));
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_next_issue_number(rid uuid) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  n bigint;
BEGIN
  IF NOT 'repo.issues.create' = ANY(hagane_request_repo_perms(rid)) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  INSERT INTO issue_numbers (repo_id, last) VALUES (rid, 1)
  ON CONFLICT (repo_id) DO UPDATE SET last = issue_numbers.last + 1
  RETURNING last INTO n;
  RETURN n;
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_next_issue_number(uuid, text);
DROP FUNCTION hagane_request_reads_issue_events(uuid);
DROP FUNCTION hagane_kind_perms(text, boolean);
