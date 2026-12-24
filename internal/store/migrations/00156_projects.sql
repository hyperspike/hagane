-- +goose Up
-- Projects (docs/design/planning.md §4, PL3): GitHub's Projects, owned by
-- an org or by a user through their personal org (00078), and numbered per
-- owner.
--
-- A project has items (an issue, a pull request, or a draft), fields of its
-- own (text, number, date, single_select and iteration) with Status to
-- start with, views (table, board or roadmap), GitHub's built-in workflows
-- and Hagane's "Status sets closed", and people and teams with a role on
-- it.
--
-- Who may: project.read, project.write and project.admin, from the
-- project roles read, write and admin (SyncBuiltinRoles). A project
-- reads as public to anyone; an org's members hold the project's base role
-- (none, read or write); its owners (org.projects.admin) and a personal
-- org's user are admins; and people and teams hold the roles granted
-- them. hagane_effective_project_perms says it, and its set form says the
-- same for many projects at once.
--
-- A reader sees an item only when they read its issue too: an issue of a
-- repo whose issues (or pull requests) they read, not deleted, and seen
-- when confidential. The hidden ones aren't counted. Events, timelines and
-- webhooks follow the same rule: one about an item is read by those who
-- read the project and the issue both.
ALTER TABLE roles DROP CONSTRAINT roles_level_check;
ALTER TABLE roles ADD CONSTRAINT roles_level_check CHECK (level IN ('repo', 'org', 'team', 'enterprise', 'project'));

CREATE TABLE projects (
  id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id            uuid NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
  number            bigint NOT NULL,
  title             text NOT NULL CHECK (length(title) BETWEEN 1 AND 256 AND title = btrim(title)),
  short_description text NOT NULL DEFAULT '' CHECK (length(short_description) <= 256),
  public            boolean NOT NULL DEFAULT false,
  -- What the org's members hold on it. A personal org has no members.
  base_role         text NOT NULL DEFAULT 'read' CHECK (base_role IN ('none', 'read', 'write')),
  closed_at         timestamptz,
  creator_id        uuid REFERENCES principals(id) ON DELETE SET NULL,
  created_at        timestamptz NOT NULL,
  updated_at        timestamptz NOT NULL,
  -- At least how many items count to the limit (hagane_project_items_count):
  -- added to as items are, and counted again only when it reaches it.
  item_count        integer NOT NULL DEFAULT 0,
  UNIQUE (org_id, number)
);

-- The last number each owner gave: numbers aren't used again.
CREATE TABLE project_numbers (
  org_id uuid PRIMARY KEY REFERENCES orgs(id) ON DELETE CASCADE,
  last   bigint NOT NULL
);

CREATE TABLE project_collaborators (
  project_id   uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  principal_id uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
  role         text NOT NULL CHECK (role IN ('read', 'write', 'admin')),
  created_at   timestamptz NOT NULL,
  PRIMARY KEY (project_id, principal_id)
);
CREATE INDEX project_collaborators_principal ON project_collaborators (principal_id);

CREATE TABLE project_teams (
  project_id uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  team_id    uuid NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
  role       text NOT NULL CHECK (role IN ('read', 'write', 'admin')),
  created_at timestamptz NOT NULL,
  PRIMARY KEY (project_id, team_id)
);
CREATE INDEX project_teams_team ON project_teams (team_id);

-- options: a single_select's, as issue_fields keeps them. iteration: an
-- iteration field's {duration, start_date, iterations: [{id, title,
-- start_date, duration}]}, durations in days. A gap between two
-- iterations is a break.
CREATE TABLE project_fields (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  project_id uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  name       text NOT NULL CHECK (length(name) BETWEEN 1 AND 50 AND name = btrim(name)),
  kind       text NOT NULL CHECK (kind IN ('text', 'number', 'date', 'single_select', 'iteration')),
  options    jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(options) = 'array' AND jsonb_array_length(options) <= 50),
  iteration  jsonb CHECK (jsonb_typeof(iteration) = 'object'),
  position   integer NOT NULL DEFAULT 0,
  created_at timestamptz NOT NULL,
  updated_at timestamptz NOT NULL,
  CHECK ((kind = 'single_select') = (jsonb_array_length(options) > 0)),
  CHECK ((kind = 'iteration') = (iteration IS NOT NULL))
);
CREATE UNIQUE INDEX project_fields_name ON project_fields (project_id, lower(name));

-- An item is an issue or pull request (issue_id), or a draft (draft_title).
-- repo_id is the issue's, kept for the policies. rank is its place where a
-- view has none of its own.
CREATE TABLE project_items (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  project_id  uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  issue_id    uuid REFERENCES issues(id) ON DELETE CASCADE,
  repo_id     uuid REFERENCES repos(id) ON DELETE CASCADE,
  draft_title text CHECK (length(draft_title) BETWEEN 1 AND 256),
  draft_body  text CHECK (length(draft_body) <= 65536),
  rank        numeric NOT NULL,
  archived_at timestamptz,
  creator_id  uuid REFERENCES principals(id) ON DELETE SET NULL,
  created_at  timestamptz NOT NULL,
  updated_at  timestamptz NOT NULL,
  CHECK ((issue_id IS NULL) = (draft_title IS NOT NULL)),
  CHECK (issue_id IS NULL OR draft_body IS NULL)
);
CREATE UNIQUE INDEX project_items_issue ON project_items (project_id, issue_id) WHERE issue_id IS NOT NULL;
CREATE INDEX project_items_of_issue ON project_items (issue_id) WHERE issue_id IS NOT NULL;
CREATE INDEX project_items_rank ON project_items (project_id, rank);

-- An item's value of one of its project's fields, in the column of the
-- field's kind.
CREATE TABLE project_item_values (
  item_id      uuid NOT NULL REFERENCES project_items(id) ON DELETE CASCADE,
  field_id     uuid NOT NULL REFERENCES project_fields(id) ON DELETE CASCADE,
  project_id   uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  text_value   text CHECK (length(text_value) BETWEEN 1 AND 1024),
  number_value double precision CHECK (number_value::text NOT IN ('NaN', 'Infinity', '-Infinity')),
  date_value   date CHECK (isfinite(date_value)),
  option_id    uuid,
  iteration_id uuid,
  updated_at   timestamptz NOT NULL,
  PRIMARY KEY (item_id, field_id),
  CHECK (num_nonnulls(text_value, number_value, date_value, option_id, iteration_id) = 1)
);
CREATE INDEX project_item_values_field ON project_item_values (field_id, option_id);

-- filter: GitHub's filter language, as written, which the server reads
-- each time (an iteration's @current moves). fields:
-- the columns shown, in order: a project field's id, issue_field:<id> for
-- an issue field, or one of the issue's own (title, assignees, labels,
-- milestone, repository, type, linked_pull_requests, parent_issue,
-- sub_issues_progress, reviewers). group_by, column_field, sort_by and
-- slice_by name one of those.
CREATE TABLE project_views (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  project_id   uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  number       integer NOT NULL,
  name         text NOT NULL CHECK (length(name) BETWEEN 1 AND 100 AND name = btrim(name)),
  layout       text NOT NULL CHECK (layout IN ('table', 'board', 'roadmap')),
  filter       text NOT NULL DEFAULT '' CHECK (length(filter) <= 1024),
  group_by     text CHECK (length(group_by) <= 64),
  column_field text CHECK (length(column_field) <= 64),
  sort_by      text CHECK (length(sort_by) <= 64),
  sort_desc    boolean NOT NULL DEFAULT false,
  slice_by     text CHECK (length(slice_by) <= 64),
  fields       text[] NOT NULL DEFAULT '{}' CHECK (cardinality(fields) <= 100),
  position     integer NOT NULL DEFAULT 0,
  created_at   timestamptz NOT NULL,
  updated_at   timestamptz NOT NULL,
  UNIQUE (project_id, number)
);

-- A view's own order of an item, where it has one.
CREATE TABLE project_view_ranks (
  view_id    uuid NOT NULL REFERENCES project_views(id) ON DELETE CASCADE,
  item_id    uuid NOT NULL REFERENCES project_items(id) ON DELETE CASCADE,
  project_id uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  rank       numeric NOT NULL,
  PRIMARY KEY (view_id, item_id)
);

-- The built-in workflows, one row of each kind a project:
--   item_added, item_closed, pull_merged, item_reopened: set field_id to
--     option_id;
--   auto_add: adds the issues of repo_id that match terms as they are
--     opened or labelled;
--   auto_archive: archives the items that match terms;
--   terms is filter as the server read it (hagane_project_item_matches);
--   status_closes (Hagane's): setting field_id to one of option_ids
--     closes the issue, for those who may close it.
CREATE TABLE project_workflows (
  project_id uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  kind       text NOT NULL CHECK (kind IN ('item_added', 'item_closed', 'pull_merged', 'item_reopened', 'auto_add',
                                           'auto_archive', 'status_closes')),
  enabled    boolean NOT NULL DEFAULT false,
  field_id   uuid REFERENCES project_fields(id) ON DELETE SET NULL,
  option_id  uuid,
  option_ids uuid[] NOT NULL DEFAULT '{}' CHECK (cardinality(option_ids) <= 50),
  repo_id    uuid REFERENCES repos(id) ON DELETE SET NULL,
  filter     text NOT NULL DEFAULT '' CHECK (length(filter) <= 1024),
  terms      jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(terms) = 'array'),
  -- auto_add's issues passed over because the project was full, and when
  -- the last was: its admins see them.
  skipped    integer NOT NULL DEFAULT 0,
  skipped_at timestamptz,
  updated_at timestamptz NOT NULL,
  PRIMARY KEY (project_id, kind)
);
CREATE INDEX project_workflows_repo ON project_workflows (repo_id) WHERE kind = 'auto_add' AND enabled;

-- Timeline entries about a project (added_to_project and the rest) name
-- it, and are read only with it. Events about one name it too.
ALTER TABLE issue_events ADD COLUMN project_id uuid REFERENCES projects(id) ON DELETE CASCADE;
CREATE INDEX issue_events_project ON issue_events (project_id) WHERE project_id IS NOT NULL;
-- No reference: an event outlives its project, and is then read by no one.
ALTER TABLE events ADD COLUMN project_id uuid;
CREATE INDEX events_project ON events (project_id, enterprise_id, seq) WHERE project_id IS NOT NULL;

-- ---- permissions ----

-- What the project roles give.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_role_perms(role_ text) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT hagane_role_perms(ARRAY(SELECT r.id FROM roles r WHERE r.enterprise_id IS NULL AND r.level = 'project' AND r.name = role_))
$$;
-- +goose StatementEnd

-- What p holds on project pid itself, before any credential: read on a
-- public one; the base role as a member (or team member) of its org; admin
-- as the personal org's user, or with org.projects.admin on its org; and
-- the roles granted to p and to p's teams, and to the teams above them. An
-- agent is a member of its org, and its human's role there counts
-- (hagane_principal_org_perms).
-- +goose StatementBegin
CREATE FUNCTION hagane_own_project_perms(p uuid, pid uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH RECURSIVE pr AS (
    SELECT j.id, j.org_id, j.public, j.base_role, o.personal_principal_id AS person
    FROM projects j JOIN orgs o ON o.id = j.org_id AND o.deleted_at IS NULL WHERE j.id = pid
  ),
  live AS (SELECT id FROM principals WHERE id = p AND deleted_at IS NULL),
  tm AS (SELECT DISTINCT x.team_id FROM team_membership x JOIN pr ON x.org_id = pr.org_id JOIN live ON live.id = x.principal_id),
  above(team_id, n) AS (
    SELECT team_id, 1 FROM tm
    UNION
    SELECT t.parent_id, above.n + 1 FROM above JOIN teams t ON t.id = above.team_id
    JOIN teams pt ON pt.id = t.parent_id AND pt.deleted_at IS NULL
    WHERE above.n < 16
  ),
  member AS (
    SELECT 1 FROM org_members om JOIN pr ON om.org_id = pr.org_id JOIN live ON live.id = om.principal_id
    UNION ALL SELECT 1 FROM tm
  ),
  granted AS (
    SELECT 'read' AS role FROM pr WHERE pr.public
    UNION SELECT 'admin' FROM pr JOIN live ON live.id = pr.person
    UNION SELECT 'admin' FROM pr CROSS JOIN live
      WHERE pr.person IS NULL AND 'org.projects.admin' = ANY(hagane_principal_org_perms(live.id, pr.org_id))
    UNION SELECT pr.base_role FROM pr WHERE pr.person IS NULL AND pr.base_role <> 'none' AND EXISTS (SELECT 1 FROM member)
    UNION SELECT c.role FROM project_collaborators c JOIN live ON live.id = c.principal_id JOIN pr ON pr.id = c.project_id
    UNION SELECT g.role FROM project_teams g JOIN (SELECT DISTINCT team_id FROM above) a ON a.team_id = g.team_id
      JOIN pr ON pr.id = g.project_id
  )
  SELECT hagane_role_perms(ARRAY(SELECT r.id FROM roles r JOIN granted g ON r.enterprise_id IS NULL AND r.level = 'project' AND r.name = g.role))
$$;
-- +goose StatementEnd

-- An agent holds what it and its human both do.
-- +goose StatementBegin
CREATE FUNCTION hagane_principal_project_perms(p uuid, pid uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN pr.kind = 'agent'
    THEN hagane_intersect(hagane_own_project_perms(p, pid), hagane_own_project_perms(pr.on_behalf_of, pid))
    ELSE hagane_own_project_perms(p, pid) END
  FROM (SELECT NULL) AS one LEFT JOIN principals pr ON pr.id = p
$$;
-- +goose StatementEnd

-- What a request as p with credential c may do on project pid. A
-- credential narrows: one that doesn't exist holds nothing; a job's token,
-- and a token kept to some repos, read only what is public; an org's
-- unmet sign-on leaves only that too; and a credential's permissions are
-- the most it holds.
-- +goose StatementBegin
CREATE FUNCTION hagane_effective_project_perms(p uuid, c uuid, pid uuid) RETURNS text[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  perms text[];
  cred credentials;
  vis text[] := CASE WHEN EXISTS (SELECT 1 FROM projects j JOIN orgs o ON o.id = j.org_id AND o.deleted_at IS NULL
                                  WHERE j.id = pid AND j.public)
                THEN hagane_project_role_perms('read') ELSE '{}' END;
BEGIN
  IF c IS NULL THEN
    RETURN hagane_principal_project_perms(p, pid);
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND THEN
    RETURN '{}';
  END IF;
  IF cred.task_id IS NOT NULL OR cred.repo_ids IS NOT NULL THEN
    perms := vis;
  ELSE
    perms := hagane_principal_project_perms(p, pid);
  END IF;
  IF NOT hagane_sso_satisfied(p, c, (SELECT org_id FROM projects WHERE id = pid)) THEN
    perms := hagane_intersect(perms, vis);
  END IF;
  IF cred.permissions IS NOT NULL THEN
    perms := hagane_intersect(perms, cred.permissions);
  END IF;
  RETURN perms;
END $$;
-- +goose StatementEnd

-- The set forms: the same, for the projects pids (every project when
-- null), one row each. pgtest's CheckProjectPermsSet keeps them equal.
-- +goose StatementBegin
CREATE FUNCTION hagane_own_projects_perms(p uuid, pids uuid[]) RETURNS TABLE (project_id uuid, perms text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH RECURSIVE pr AS (
    SELECT j.id, j.org_id, j.public, j.base_role, o.personal_principal_id AS person, o.deleted_at IS NULL AS live_org
    FROM projects j JOIN orgs o ON o.id = j.org_id WHERE pids IS NULL OR j.id = ANY(pids)
  ),
  live AS (SELECT id FROM principals WHERE id = p AND deleted_at IS NULL),
  tm AS (SELECT DISTINCT x.team_id, x.org_id FROM team_membership x JOIN live ON live.id = x.principal_id
         WHERE x.org_id IN (SELECT org_id FROM pr)),
  above(team_id, n) AS (
    SELECT team_id, 1 FROM tm
    UNION
    SELECT t.parent_id, above.n + 1 FROM above JOIN teams t ON t.id = above.team_id
    JOIN teams pt ON pt.id = t.parent_id AND pt.deleted_at IS NULL
    WHERE above.n < 16
  ),
  member AS (
    SELECT om.org_id FROM org_members om JOIN live ON live.id = om.principal_id WHERE om.org_id IN (SELECT org_id FROM pr)
    UNION SELECT org_id FROM tm
  ),
  admins AS (
    SELECT o.org_id FROM (SELECT DISTINCT org_id FROM pr WHERE person IS NULL) o CROSS JOIN live
    WHERE 'org.projects.admin' = ANY(hagane_principal_org_perms(live.id, o.org_id))
  ),
  granted AS (
    SELECT pr.id, 'read' AS role FROM pr WHERE pr.public
    UNION SELECT pr.id, 'admin' FROM pr JOIN live ON live.id = pr.person
    UNION SELECT pr.id, 'admin' FROM pr JOIN admins a ON a.org_id = pr.org_id WHERE pr.person IS NULL
    UNION SELECT pr.id, pr.base_role FROM pr JOIN member m ON m.org_id = pr.org_id WHERE pr.person IS NULL AND pr.base_role <> 'none'
    UNION SELECT c.project_id, c.role FROM project_collaborators c JOIN live ON live.id = c.principal_id JOIN pr ON pr.id = c.project_id
    UNION SELECT g.project_id, g.role FROM project_teams g JOIN (SELECT DISTINCT team_id FROM above) a ON a.team_id = g.team_id
      JOIN pr ON pr.id = g.project_id
  ),
  rp AS (SELECT r.name, rp.permission FROM roles r JOIN role_permissions rp ON rp.role_id = r.id
         WHERE r.enterprise_id IS NULL AND r.level = 'project')
  SELECT pr.id, CASE WHEN NOT pr.live_org THEN '{}'::text[] ELSE ARRAY(
    SELECT DISTINCT rp.permission FROM granted g JOIN rp ON rp.name = g.role WHERE g.id = pr.id ORDER BY 1) END
  FROM pr
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_principal_projects_perms(p uuid, pids uuid[]) RETURNS TABLE (project_id uuid, perms text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH pr AS (SELECT kind, on_behalf_of FROM principals WHERE id = p),
  own AS (SELECT * FROM hagane_own_projects_perms(p, pids)),
  human AS (SELECT * FROM hagane_own_projects_perms((SELECT on_behalf_of FROM pr), pids) WHERE (SELECT kind FROM pr) = 'agent')
  SELECT own.project_id, CASE WHEN (SELECT kind FROM pr) = 'agent' THEN hagane_intersect(own.perms, coalesce(human.perms, '{}'))
    ELSE own.perms END
  FROM own LEFT JOIN human ON human.project_id = own.project_id
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_effective_projects_perms(p uuid, c uuid, pids uuid[]) RETURNS TABLE (project_id uuid, perms text[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE
  cred credentials;
  readp text[] := hagane_project_role_perms('read');
BEGIN
  IF c IS NULL THEN
    RETURN QUERY SELECT x.project_id, x.perms FROM hagane_principal_projects_perms(p, pids) x;
    RETURN;
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND THEN
    RETURN QUERY SELECT j.id, '{}'::text[] FROM projects j WHERE pids IS NULL OR j.id = ANY(pids);
    RETURN;
  END IF;
  RETURN QUERY
  WITH js AS (
    SELECT j.id, j.org_id, CASE WHEN j.public AND o.deleted_at IS NULL THEN readp ELSE '{}'::text[] END AS vis
    FROM projects j JOIN orgs o ON o.id = j.org_id WHERE pids IS NULL OR j.id = ANY(pids)
  ),
  held AS (
    SELECT js.id, js.org_id, js.vis,
      CASE WHEN cred.task_id IS NOT NULL OR cred.repo_ids IS NOT NULL THEN js.vis ELSE pp.perms END AS perms
    FROM js JOIN hagane_principal_projects_perms(p, pids) pp ON pp.project_id = js.id
  ),
  sso AS (SELECT o.org_id, hagane_sso_satisfied(p, c, o.org_id) AS ok FROM (SELECT DISTINCT org_id FROM held) o),
  capped AS (
    SELECT h.id, CASE WHEN s.ok IS FALSE THEN hagane_intersect(h.perms, h.vis) ELSE h.perms END AS perms
    FROM held h LEFT JOIN sso s ON s.org_id = h.org_id
  )
  SELECT x.id, CASE WHEN cred.permissions IS NOT NULL THEN hagane_intersect(x.perms, cred.permissions) ELSE x.perms END
  FROM capped x;
END $$;
-- +goose StatementEnd

-- What a memo of the request's is kept under: the statement (and the
-- transaction's id once it has one), the principal and the credential. A
-- policy asks for each row it checks; the memo answers the rest of the
-- statement, which sees the same rows the first answer did.
-- +goose StatementBegin
CREATE FUNCTION hagane_request_memo_key() RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT statement_timestamp()::text || '/' || coalesce(pg_current_xact_id_if_assigned()::text, '') || '/'
    || coalesce(current_setting('hagane.principal_id', true), '') || '/' || coalesce(current_setting('hagane.credential_id', true), '')
$$;
-- +goose StatementEnd

-- The request's, kept for the statement for the last project asked about:
-- a policy over a project's items works it out once.
-- +goose StatementBegin
CREATE FUNCTION hagane_request_project_perms(pid uuid) RETURNS text[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  k text := hagane_request_memo_key() || '/' || coalesce(pid::text, '');
  perms text[];
BEGIN
  IF current_setting('hagane.project_perms_key', true) = k THEN
    RETURN current_setting('hagane.project_perms')::text[];
  END IF;
  perms := coalesce(hagane_effective_project_perms(hagane_current_principal(), hagane_current_credential(), pid), '{}');
  PERFORM set_config('hagane.project_perms', perms::text, true), set_config('hagane.project_perms_key', k, true);
  RETURN perms;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_request_projects_perms(pids uuid[]) RETURNS TABLE (project_id uuid, perms text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT x.project_id, x.perms FROM hagane_effective_projects_perms(hagane_current_principal(), hagane_current_credential(), pids) x
  WHERE cardinality(x.perms) > 0
$$;
-- +goose StatementEnd

-- A project by its owner's login (an org's, or a user's for their personal
-- org) and number, with what the request may do on it (effective), what
-- its principal may (held), and the sign-on it hasn't met.
-- +goose StatementBegin
CREATE FUNCTION hagane_authorize_project(owner_login text, num bigint)
RETURNS TABLE (project_id uuid, org_id uuid, effective text[], held text[], sso text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT j.id, j.org_id,
    hagane_effective_project_perms(hagane_current_principal(), hagane_current_credential(), j.id),
    hagane_principal_project_perms(hagane_current_principal(), j.id),
    hagane_sso_unmet(hagane_current_principal(), hagane_current_credential(), j.org_id)
  FROM orgs o JOIN projects j ON j.org_id = o.id AND j.number = num
  WHERE lower(o.login) = lower(owner_login) AND o.deleted_at IS NULL
$$;
-- +goose StatementEnd

-- Whether the request reads repo rid's issues (kind issue) or pull
-- requests (pull): hagane_reads_kind, kept for the statement for up to 100
-- repos, as rid=ip; entries. An item policy asks for each item, and a
-- project's items are of a few repos.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_reads_repo(rid uuid, kind_ text) RETURNS boolean
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  k text := hagane_request_memo_key();
  m text := '';
  at_ integer;
  v text;
  perms text[];
BEGIN
  IF current_setting('hagane.project_repos_key', true) = k THEN
    m := current_setting('hagane.project_repos');
    at_ := strpos(m, rid::text || '=');
    IF at_ > 0 THEN
      v := substr(m, at_ + 37, 2);
      RETURN v = 'ip' OR (kind_ = 'issue' AND v = 'i-');
    END IF;
  END IF;
  perms := hagane_request_repo_perms(rid);
  v := CASE WHEN NOT coalesce('repo.issues.read' = ANY(perms), false) THEN '--'
    WHEN 'repo.pulls.read' = ANY(perms) THEN 'ip' ELSE 'i-' END;
  IF length(m) < 4000 THEN
    PERFORM set_config('hagane.project_repos', m || rid::text || '=' || v || ';', true), set_config('hagane.project_repos_key', k, true);
  END IF;
  RETURN hagane_reads_kind(perms, kind_);
END $$;
-- +goose StatementEnd

-- Whether the request reads issue iid as a project's item: a live issue of
-- a live repo whose issues (or, for a pull request, pull requests) it
-- reads, and seen when it is confidential.
-- +goose StatementBegin
CREATE FUNCTION hagane_reads_project_issue(iid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM issues i JOIN repos r ON r.id = i.repo_id AND r.deleted_at IS NULL
    WHERE i.id = iid AND i.deleted_at IS NULL AND hagane_project_reads_repo(i.repo_id, i.kind)
      AND (NOT i.confidential OR hagane_request_sees_confidential(i.repo_id, i.id, i.author_id, i.on_behalf_of)))
$$;
-- +goose StatementEnd

-- ---- triggers ----

-- A new project's number: one more than the owner's last.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_number() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  INSERT INTO project_numbers AS n (org_id, last) VALUES (NEW.org_id, 1)
  ON CONFLICT (org_id) DO UPDATE SET last = n.last + 1
  RETURNING last INTO NEW.number;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER projects_number BEFORE INSERT ON projects FOR EACH ROW EXECUTE FUNCTION hagane_project_number();

-- What a new project has, as on GitHub: a Status field (Todo, In
-- progress, Done), a table view, and the workflows, GitHub's on and
-- Hagane's off. Its creator is an admin of an org's.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_defaults() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  sid uuid := gen_random_uuid(); todo uuid := gen_random_uuid(); doing uuid := gen_random_uuid(); done uuid := gen_random_uuid();
  at_ timestamptz := NEW.created_at;
BEGIN
  INSERT INTO project_fields (id, project_id, name, kind, options, position, created_at, updated_at) VALUES
    (sid, NEW.id, 'Status', 'single_select', jsonb_build_array(
      jsonb_build_object('id', todo, 'name', 'Todo', 'color', 'green', 'description', 'This item hasn''t been started'),
      jsonb_build_object('id', doing, 'name', 'In progress', 'color', 'yellow', 'description', 'This is actively being worked on'),
      jsonb_build_object('id', done, 'name', 'Done', 'color', 'purple', 'description', 'This has been completed')), 0, at_, at_);
  INSERT INTO project_views (project_id, number, name, layout, fields, created_at, updated_at)
  VALUES (NEW.id, 1, 'View 1', 'table', ARRAY['title', 'assignees', sid::text], at_, at_);
  INSERT INTO project_workflows (project_id, kind, enabled, field_id, option_id, option_ids, updated_at) VALUES
    (NEW.id, 'item_added', true, sid, todo, '{}', at_),
    (NEW.id, 'item_closed', true, sid, done, '{}', at_),
    (NEW.id, 'pull_merged', true, sid, done, '{}', at_),
    (NEW.id, 'item_reopened', true, sid, doing, '{}', at_),
    (NEW.id, 'auto_add', false, NULL, NULL, '{}', at_),
    (NEW.id, 'auto_archive', false, NULL, NULL, '{}', at_),
    (NEW.id, 'status_closes', false, sid, NULL, ARRAY[done], at_);
  IF NEW.creator_id IS NOT NULL AND EXISTS (SELECT 1 FROM orgs o WHERE o.id = NEW.org_id AND o.personal_principal_id IS NULL) THEN
    INSERT INTO project_collaborators (project_id, principal_id, role, created_at) VALUES (NEW.id, NEW.creator_id, 'admin', at_);
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER projects_defaults AFTER INSERT ON projects FOR EACH ROW EXECUTE FUNCTION hagane_project_defaults();

-- Someone given a role is of the project's enterprise, and a team is of
-- its org. The team's row is held while that is checked: a team can move.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_grant_check() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE oid uuid; eid uuid;
BEGIN
  SELECT o.id, o.enterprise_id INTO oid, eid FROM projects j JOIN orgs o ON o.id = j.org_id WHERE j.id = NEW.project_id;
  IF TG_TABLE_NAME = 'project_collaborators' THEN
    IF NOT EXISTS (SELECT 1 FROM principals p WHERE p.id = NEW.principal_id AND p.enterprise_id = eid AND p.deleted_at IS NULL) THEN
      RAISE EXCEPTION 'a project''s people are of its enterprise' USING ERRCODE = 'foreign_key_violation';
    END IF;
  ELSIF NOT EXISTS (SELECT 1 FROM teams t WHERE t.id = NEW.team_id AND t.org_id = oid AND t.deleted_at IS NULL FOR SHARE) THEN
    RAISE EXCEPTION 'a project''s teams are of its org' USING ERRCODE = 'foreign_key_violation';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER project_collaborators_check BEFORE INSERT OR UPDATE ON project_collaborators FOR EACH ROW
  EXECUTE FUNCTION hagane_project_grant_check();
CREATE TRIGGER project_teams_check BEFORE INSERT OR UPDATE ON project_teams FOR EACH ROW
  EXECUTE FUNCTION hagane_project_grant_check();

-- The names a project's own field can't have: the issue's columns.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_reserved(name_ text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT lower(name_) IN ('title', 'assignees', 'labels', 'milestone', 'repository', 'type', 'linked pull requests',
    'parent issue', 'sub-issues progress', 'reviewers', 'tracks', 'tracked by')
$$;
-- +goose StatementEnd

-- A field: at most 50 a project (its row held, so two at once can't both
-- be the 51st), a name that isn't the issue's, options as an issue field's,
-- iterations with ids and lengths, and a kind that doesn't change.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_field_check() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    PERFORM 1 FROM projects WHERE id = NEW.project_id FOR UPDATE;
    IF (SELECT count(*) FROM project_fields WHERE project_id = NEW.project_id) >= 50 THEN
      RAISE EXCEPTION 'a project has at most 50 fields' USING ERRCODE = 'check_violation', CONSTRAINT = 'project_fields_limit';
    END IF;
  ELSIF NEW.kind <> OLD.kind OR NEW.project_id <> OLD.project_id THEN
    RAISE EXCEPTION 'a field''s kind doesn''t change' USING ERRCODE = 'check_violation';
  END IF;
  IF hagane_project_reserved(NEW.name) THEN
    RAISE EXCEPTION 'an issue has a column of that name' USING ERRCODE = 'unique_violation', CONSTRAINT = 'project_fields_reserved';
  END IF;
  IF EXISTS (SELECT 1 FROM jsonb_array_elements(NEW.options) o
             WHERE jsonb_typeof(o) <> 'object' OR (o->>'id') IS NULL OR (o->>'id') !~ '^[0-9a-f-]{36}$'
               OR length(btrim(coalesce(o->>'name', ''))) NOT BETWEEN 1 AND 50
               OR coalesce(o->>'color', 'gray') NOT IN ('gray', 'blue', 'green', 'yellow', 'orange', 'red', 'pink', 'purple')
               OR length(coalesce(o->>'description', '')) > 255) THEN
    RAISE EXCEPTION 'an option needs an id and a name of 1 to 50 characters' USING ERRCODE = 'check_violation';
  END IF;
  IF (SELECT count(DISTINCT lower(o->>'name')) <> count(*) OR count(DISTINCT o->>'id') <> count(*)
      FROM jsonb_array_elements(NEW.options) o) THEN
    RAISE EXCEPTION 'a field''s options have different names' USING ERRCODE = 'unique_violation', CONSTRAINT = 'project_fields_options';
  END IF;
  IF NEW.kind = 'iteration' AND (
       jsonb_typeof(NEW.iteration->'duration') IS DISTINCT FROM 'number'
       OR (NEW.iteration->>'duration')::numeric NOT BETWEEN 1 AND 365
       OR jsonb_typeof(NEW.iteration->'iterations') IS DISTINCT FROM 'array'
       OR jsonb_array_length(NEW.iteration->'iterations') > 100
       OR EXISTS (SELECT 1 FROM jsonb_array_elements(NEW.iteration->'iterations') x
                  WHERE jsonb_typeof(x) <> 'object' OR (x->>'id') IS NULL OR (x->>'id') !~ '^[0-9a-f-]{36}$'
                    OR length(btrim(coalesce(x->>'title', ''))) NOT BETWEEN 1 AND 100
                    OR coalesce(x->>'start_date', '') !~ '^\d{4}-\d{2}-\d{2}$'
                    OR jsonb_typeof(x->'duration') IS DISTINCT FROM 'number'
                    OR (x->>'duration')::numeric NOT BETWEEN 1 AND 365)
       OR (SELECT count(DISTINCT x->>'id') <> count(*) FROM jsonb_array_elements(NEW.iteration->'iterations') x)) THEN
    RAISE EXCEPTION 'an iteration needs an id, a title, a start date and a length of 1 to 365 days' USING ERRCODE = 'check_violation';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER project_fields_check BEFORE INSERT OR UPDATE ON project_fields FOR EACH ROW
  EXECUTE FUNCTION hagane_project_field_check();

-- An option or iteration taken off a field takes its values with it, and
-- comes off the workflows that set it.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_field_gone() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM project_item_values v WHERE v.field_id = NEW.id
    AND ((v.option_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements(NEW.options) o WHERE o->>'id' = v.option_id::text))
      OR (v.iteration_id IS NOT NULL AND NOT EXISTS (
        SELECT 1 FROM jsonb_array_elements(NEW.iteration->'iterations') x WHERE x->>'id' = v.iteration_id::text)));
  UPDATE project_workflows w SET
    option_id = CASE WHEN EXISTS (SELECT 1 FROM jsonb_array_elements(NEW.options) o WHERE o->>'id' = w.option_id::text) THEN w.option_id END,
    option_ids = ARRAY(SELECT x FROM unnest(w.option_ids) x
      WHERE EXISTS (SELECT 1 FROM jsonb_array_elements(NEW.options) o WHERE o->>'id' = x::text))
  WHERE w.project_id = NEW.project_id AND w.field_id = NEW.id;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER project_fields_gone AFTER UPDATE OF options, iteration ON project_fields FOR EACH ROW
  WHEN (OLD.options IS DISTINCT FROM NEW.options OR OLD.iteration IS DISTINCT FROM NEW.iteration)
  EXECUTE FUNCTION hagane_project_field_gone();

-- An item's issue must be live, and its repo_id is kept here; its row is
-- held while the item is added. A new item goes last.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_item_check() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE rid uuid;
BEGIN
  IF TG_OP = 'UPDATE' AND (NEW.project_id <> OLD.project_id OR (OLD.issue_id IS NOT NULL AND NEW.issue_id IS DISTINCT FROM OLD.issue_id)) THEN
    RAISE EXCEPTION 'an item stays in its project, and an issue''s stays the issue''s' USING ERRCODE = 'check_violation';
  END IF;
  -- The issue's row first, then the project's: the order an issue's own
  -- change (a workflow, auto-add) takes them in. Nothing here or in the
  -- workflows takes a repo's lock or the owner's relations lock (00140's
  -- hagane_lock_issue_relations), which come before any issue row; and a
  -- change to sub-issues or links never takes a project's row, so neither
  -- waits for the other in a circle.
  IF NEW.issue_id IS NULL THEN
    NEW.repo_id := NULL;
  ELSIF TG_OP = 'INSERT' OR OLD.issue_id IS NULL THEN
    SELECT i.repo_id INTO rid FROM issues i WHERE i.id = NEW.issue_id AND i.deleted_at IS NULL FOR SHARE;
    IF NOT FOUND THEN
      RAISE EXCEPTION 'no such issue' USING ERRCODE = 'foreign_key_violation';
    END IF;
    NEW.repo_id := rid;
  END IF;
  IF TG_OP = 'INSERT' AND NEW.rank IS NULL THEN
    NEW.rank := coalesce((SELECT max(rank) FROM project_items WHERE project_id = NEW.project_id), 0) + 1024;
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER project_items_check BEFORE INSERT OR UPDATE ON project_items FOR EACH ROW
  EXECUTE FUNCTION hagane_project_item_check();

-- A project has at most 50,000 items, as on GitHub: drafts and the items
-- of issues that aren't deleted. projects.item_count is at least how many
-- it has: a statement that adds items adds to it, under the project's row
-- (held, FOR NO KEY UPDATE, from there to the commit, which nothing else
-- here waits on). Only when that passes 50,000 are they counted, and the
-- count kept. Taking an item away, or deleting an issue, doesn't lock the
-- project to count down: the next count does. The refusal says nothing of
-- how many there are, as some may be items the writer can't read.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_items_count() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r record; n integer;
BEGIN
  FOR r IN SELECT x.project_id, count(*)::integer AS added FROM new_items x GROUP BY x.project_id ORDER BY x.project_id LOOP
    UPDATE projects SET item_count = item_count + r.added WHERE id = r.project_id RETURNING item_count INTO n;
    IF n > 50000 THEN
      SELECT count(*)::integer INTO n FROM project_items it LEFT JOIN issues i ON i.id = it.issue_id
      WHERE it.project_id = r.project_id AND (it.issue_id IS NULL OR i.deleted_at IS NULL);
      IF n > 50000 THEN
        RAISE EXCEPTION 'the project is full' USING ERRCODE = 'check_violation', CONSTRAINT = 'project_items_limit';
      END IF;
      UPDATE projects SET item_count = n WHERE id = r.project_id;
    END IF;
  END LOOP;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER project_items_count AFTER INSERT ON project_items REFERENCING NEW TABLE AS new_items
  FOR EACH STATEMENT EXECUTE FUNCTION hagane_project_items_count();

-- A value is of a field of the item's project, in the column of its kind,
-- and a select's or iteration's is one the field has. The field's row is
-- held: take it before the value's (as every writer here does), the order
-- a field's change takes them in.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_value_check() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE f project_fields; pid uuid;
BEGIN
  SELECT * INTO f FROM project_fields WHERE id = NEW.field_id FOR SHARE;
  SELECT project_id INTO pid FROM project_items WHERE id = NEW.item_id;
  IF f.project_id IS DISTINCT FROM pid THEN
    RAISE EXCEPTION 'a value is of a field of the item''s project' USING ERRCODE = 'foreign_key_violation';
  END IF;
  NEW.project_id := pid;
  IF NOT coalesce(CASE f.kind
      WHEN 'text' THEN NEW.text_value IS NOT NULL
      WHEN 'number' THEN NEW.number_value IS NOT NULL
      WHEN 'date' THEN NEW.date_value IS NOT NULL
      WHEN 'single_select' THEN NEW.option_id IS NOT NULL
        AND EXISTS (SELECT 1 FROM jsonb_array_elements(f.options) o WHERE o->>'id' = NEW.option_id::text)
      ELSE NEW.iteration_id IS NOT NULL
        AND EXISTS (SELECT 1 FROM jsonb_array_elements(f.iteration->'iterations') x WHERE x->>'id' = NEW.iteration_id::text) END, false) THEN
    RAISE EXCEPTION 'the value isn''t one a % field takes', f.kind USING ERRCODE = 'check_violation';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER project_item_values_check BEFORE INSERT OR UPDATE ON project_item_values FOR EACH ROW
  EXECUTE FUNCTION hagane_project_value_check();

-- A view's rank is of an item of the view's project. A view is one of at
-- most 50, numbered within its project.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_view_check() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF TG_TABLE_NAME = 'project_view_ranks' THEN
    SELECT v.project_id INTO NEW.project_id FROM project_views v JOIN project_items it ON it.project_id = v.project_id AND it.id = NEW.item_id
    WHERE v.id = NEW.view_id;
    IF NEW.project_id IS NULL THEN
      RAISE EXCEPTION 'a view orders its own project''s items' USING ERRCODE = 'foreign_key_violation';
    END IF;
    RETURN NEW;
  END IF;
  PERFORM 1 FROM projects WHERE id = NEW.project_id FOR UPDATE;
  IF (SELECT count(*) FROM project_views WHERE project_id = NEW.project_id) >= 50 THEN
    RAISE EXCEPTION 'a project has at most 50 views' USING ERRCODE = 'check_violation', CONSTRAINT = 'project_views_limit';
  END IF;
  IF NEW.number IS NULL THEN
    NEW.number := coalesce((SELECT max(number) FROM project_views WHERE project_id = NEW.project_id), 0) + 1;
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER project_views_check BEFORE INSERT ON project_views FOR EACH ROW EXECUTE FUNCTION hagane_project_view_check();
CREATE TRIGGER project_view_ranks_check BEFORE INSERT OR UPDATE ON project_view_ranks FOR EACH ROW
  EXECUTE FUNCTION hagane_project_view_check();

-- ---- filters ----
--
-- A filter is GitHub's language (status:Done -label:bug is:open), which
-- the server reads into terms: [{k, neg, v, f}], every one of which must
-- hold (or, with neg, not hold). Each lists the values any of which will
-- do: ids the server found for names, lowercased names, or for a field
-- {op: option|iteration|text|num|date, ...}. These run as the caller, so
-- under its policies, except in a workflow, which a definer runs.

-- Whether a value is one of vs. A date's ends are dates, or days from
-- today (lo_days, hi_days), as @today-2w is.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_value_in(tv text, nv float8, dv date, ov uuid, iv uuid, vs jsonb, today date) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT EXISTS (SELECT 1 FROM jsonb_array_elements(vs) v WHERE CASE v->>'op'
    WHEN 'option' THEN ov::text = v->>'id'
    WHEN 'iteration' THEN iv::text = v->>'id'
    WHEN 'text' THEN lower(tv) = v->>'s'
    WHEN 'num' THEN nv >= coalesce((v->>'lo')::float8, '-Infinity') AND nv <= coalesce((v->>'hi')::float8, 'Infinity')
    WHEN 'date' THEN dv >= coalesce((v->>'lo')::date, today + (v->>'lo_days')::integer, '-infinity')
      AND dv <= coalesce((v->>'hi')::date, today + (v->>'hi_days')::integer, 'infinity')
    ELSE false END)
$$;
-- +goose StatementEnd

-- Whether issue iid holds term t, or the draft titled dt does when iid is
-- null. Dates are UTC's, as today is. Every term is of what a reader of
-- the issue reads on it; one that names another issue (has:parent-issue)
-- holds only of one the request reads too.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_issue_term(iid uuid, dt text, t jsonb, today date) RETURNS boolean
LANGUAGE plpgsql STABLE SET search_path = public, pg_temp AS $$
-- Each term its own small query: one query of every term's would be set
-- up whole on each call, which is most of the time on a big project.
DECLARE
  i issues;
  live boolean := false;
  vs text[] := ARRAY(SELECT jsonb_array_elements_text(coalesce(t->'v', '[]')));
BEGIN
  IF iid IS NOT NULL THEN
    SELECT * INTO i FROM issues WHERE id = iid AND deleted_at IS NULL;
    live := FOUND;
  END IF;
  IF t->>'k' = 'is' THEN
    RETURN coalesce(('draft' = ANY(vs) AND iid IS NULL) OR ('issue' = ANY(vs) AND live AND i.kind = 'issue')
      OR ('pr' = ANY(vs) AND live AND i.kind = 'pull') OR ('open' = ANY(vs) AND (iid IS NULL OR (live AND i.state = 'open')))
      OR ('closed' = ANY(vs) AND live AND i.state = 'closed')
      OR ('merged' = ANY(vs) AND live AND EXISTS (SELECT 1 FROM pulls p WHERE p.issue_id = iid AND p.merged_at IS NOT NULL)), false);
  ELSIF t->>'k' = 'text' THEN
    RETURN EXISTS (SELECT 1 FROM unnest(vs) x WHERE strpos(lower(coalesce(CASE WHEN live THEN i.title END, dt, '')), x) > 0);
  ELSIF NOT live THEN
    RETURN false;
  END IF;
  RETURN coalesce(CASE t->>'k'
    WHEN 'repo' THEN i.repo_id::text = ANY(vs)
    WHEN 'author' THEN i.author_id::text = ANY(vs)
    WHEN 'assignee' THEN EXISTS (SELECT 1 FROM issue_assignees a WHERE a.issue_id = iid AND a.principal_id::text = ANY(vs))
    WHEN 'label' THEN EXISTS (SELECT 1 FROM issue_labels il JOIN labels l ON l.id = il.label_id
      WHERE il.issue_id = iid AND lower(l.name) = ANY(vs))
    WHEN 'milestone' THEN EXISTS (SELECT 1 FROM milestones m WHERE m.id = i.milestone_id AND lower(m.title) = ANY(vs))
    WHEN 'type' THEN EXISTS (SELECT 1 FROM issue_types y WHERE y.id = i.type_id AND lower(y.name) = ANY(vs))
    WHEN 'parent' THEN i.parent_id::text = ANY(vs)
    WHEN 'ifield' THEN EXISTS (SELECT 1 FROM issue_field_values fv WHERE fv.issue_id = iid AND fv.field_id::text = t->>'f'
      AND hagane_project_value_in(fv.text_value, fv.number_value, fv.date_value, fv.option_id, NULL, t->'v', today))
    WHEN 'updated' THEN hagane_project_value_in(NULL, NULL, (i.updated_at AT TIME ZONE 'UTC')::date, NULL, NULL, t->'v', today)
    WHEN 'created' THEN hagane_project_value_in(NULL, NULL, (i.created_at AT TIME ZONE 'UTC')::date, NULL, NULL, t->'v', today)
    WHEN 'has' THEN CASE t->>'f'
      WHEN 'assignee' THEN EXISTS (SELECT 1 FROM issue_assignees a WHERE a.issue_id = iid)
      WHEN 'label' THEN EXISTS (SELECT 1 FROM issue_labels il WHERE il.issue_id = iid)
      WHEN 'milestone' THEN i.milestone_id IS NOT NULL
      WHEN 'type' THEN i.type_id IS NOT NULL
      -- A parent the request doesn't read is none; a worker, which reads
      -- nothing, goes by whether it is live.
      WHEN 'parent-issue' THEN i.parent_id IS NOT NULL AND CASE WHEN hagane_current_principal() IS NULL
        THEN EXISTS (SELECT 1 FROM issues x WHERE x.id = i.parent_id AND x.deleted_at IS NULL) ELSE hagane_reads_issue(i.parent_id) END
      ELSE EXISTS (SELECT 1 FROM issue_field_values fv WHERE fv.issue_id = iid AND 'ifield:' || fv.field_id::text = t->>'f') END
    ELSE false END, false);
END
$$;
-- +goose StatementEnd

-- Whether issue iid holds every term: auto-add's test, of an issue not in
-- the project yet.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_issue_matches(iid uuid, terms jsonb, today date) RETURNS boolean
LANGUAGE plpgsql STABLE SET search_path = public, pg_temp AS $$
BEGIN
  RETURN (SELECT NOT EXISTS (SELECT 1 FROM jsonb_array_elements(terms) t
    WHERE hagane_project_issue_term(iid, NULL, t, today) = coalesce((t->>'neg')::boolean, false)));
END
$$;
-- +goose StatementEnd

-- Whether item item holds every term, its project's fields among them.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_item_matches(item uuid, terms jsonb, today date) RETURNS boolean
LANGUAGE plpgsql STABLE SET search_path = public, pg_temp AS $$
DECLARE it project_items; t jsonb; ok boolean;
BEGIN
  SELECT * INTO it FROM project_items WHERE id = item;
  IF NOT FOUND THEN
    RETURN true;
  END IF;
  FOR n IN 0 .. jsonb_array_length(terms) - 1 LOOP
    t := terms->n;
    IF t->>'k' = 'pfield' THEN
      ok := EXISTS (SELECT 1 FROM project_item_values v WHERE v.item_id = item AND v.field_id::text = t->>'f'
        AND hagane_project_value_in(v.text_value, v.number_value, v.date_value, v.option_id, v.iteration_id, t->'v', today));
    ELSIF t->>'k' = 'has' AND t->>'f' LIKE 'pfield:%' THEN
      ok := EXISTS (SELECT 1 FROM project_item_values v WHERE v.item_id = item AND 'pfield:' || v.field_id::text = t->>'f');
    ELSIF t->>'k' IN ('updated', 'created') AND it.issue_id IS NULL THEN
      ok := hagane_project_value_in(NULL, NULL,
        (CASE t->>'k' WHEN 'updated' THEN it.updated_at ELSE it.created_at END AT TIME ZONE 'UTC')::date, NULL, NULL, t->'v', today);
    ELSE
      ok := hagane_project_issue_term(it.issue_id, it.draft_title, t, today);
    END IF;
    IF coalesce((t->>'neg')::boolean, false) = ok THEN
      RETURN false;
    END IF;
  END LOOP;
  RETURN true;
END
$$;
-- +goose StatementEnd

-- An item's sort keys by a column: a number (a date as days, a select's
-- option or an iteration by its place) or text. Each column has one.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_item_num(item uuid, key text) RETURNS float8
LANGUAGE sql STABLE SET search_path = public, pg_temp AS $$
  SELECT CASE
    WHEN key = 'number' THEN (SELECT i.number::float8 FROM issues i WHERE i.id = it.issue_id)
    WHEN key IN ('created', 'updated') THEN extract(epoch FROM coalesce(
      (SELECT CASE key WHEN 'created' THEN i.created_at ELSE i.updated_at END FROM issues i WHERE i.id = it.issue_id),
      CASE key WHEN 'created' THEN it.created_at ELSE it.updated_at END))::float8
    WHEN key LIKE 'issue\_field:%' AND it.issue_id IS NOT NULL THEN hagane_issue_field_key(it.issue_id, substr(key, 13)::uuid)
    WHEN key ~ '^[0-9a-f-]{36}$' THEN (
      SELECT coalesce(v.number_value, (v.date_value - DATE '2000-01-01')::float8,
        (SELECT o.n::float8 FROM jsonb_array_elements(f.options) WITH ORDINALITY o(x, n) WHERE o.x->>'id' = v.option_id::text),
        (SELECT o.n::float8 FROM jsonb_array_elements(f.iteration->'iterations') WITH ORDINALITY o(x, n) WHERE o.x->>'id' = v.iteration_id::text))
      FROM project_item_values v JOIN project_fields f ON f.id = v.field_id WHERE v.item_id = it.id AND v.field_id = key::uuid)
    END
  FROM project_items it WHERE it.id = item
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_project_item_text(item uuid, key text) RETURNS text
LANGUAGE sql STABLE SET search_path = public, pg_temp AS $$
  SELECT CASE
    WHEN key = 'title' THEN lower(coalesce((SELECT i.title FROM issues i WHERE i.id = it.issue_id), it.draft_title))
    WHEN key = 'repository' THEN (SELECT lower(o.login || '/' || r.name) FROM repos r JOIN orgs o ON o.id = r.org_id WHERE r.id = it.repo_id)
    WHEN key = 'milestone' THEN (SELECT lower(m.title) FROM issues i JOIN milestones m ON m.id = i.milestone_id WHERE i.id = it.issue_id)
    WHEN key = 'type' THEN (SELECT lower(y.name) FROM issues i JOIN issue_types y ON y.id = i.type_id WHERE i.id = it.issue_id)
    WHEN key = 'assignees' THEN (SELECT min(lower(p.login)) FROM issue_assignees a JOIN principals p ON p.id = a.principal_id
      WHERE a.issue_id = it.issue_id)
    WHEN key = 'labels' THEN (SELECT min(lower(l.name)) FROM issue_labels il JOIN labels l ON l.id = il.label_id WHERE il.issue_id = it.issue_id)
    WHEN key LIKE 'issue\_field:%' AND it.issue_id IS NOT NULL THEN hagane_issue_field_text(it.issue_id, substr(key, 13)::uuid)
    WHEN key ~ '^[0-9a-f-]{36}$' THEN (SELECT lower(v.text_value) FROM project_item_values v WHERE v.item_id = it.id AND v.field_id = key::uuid)
    END
  FROM project_items it WHERE it.id = item
$$;
-- +goose StatementEnd

-- ---- workflows ----

-- Sets item it's value of field f to option o, as a workflow does, after
-- the field's row and before the value's. The issue's timeline says so
-- when the field is Status and note is set.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_workflow_set(it project_items, f uuid, o uuid, note boolean, at_ timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE fld project_fields; was uuid; me uuid := hagane_current_principal(); pj projects;
BEGIN
  SELECT * INTO fld FROM project_fields WHERE id = f AND project_id = it.project_id AND kind = 'single_select' FOR SHARE;
  IF NOT FOUND OR NOT EXISTS (SELECT 1 FROM jsonb_array_elements(fld.options) x WHERE x->>'id' = o::text) THEN
    RETURN;
  END IF;
  SELECT v.option_id INTO was FROM project_item_values v WHERE v.item_id = it.id AND v.field_id = f;
  IF was IS NOT DISTINCT FROM o THEN
    RETURN;
  END IF;
  INSERT INTO project_item_values (item_id, field_id, project_id, option_id, updated_at) VALUES (it.id, f, it.project_id, o, at_)
  ON CONFLICT (item_id, field_id) DO UPDATE SET text_value = NULL, number_value = NULL, date_value = NULL, iteration_id = NULL,
    option_id = excluded.option_id, updated_at = excluded.updated_at;
  IF note AND it.issue_id IS NOT NULL AND lower(fld.name) = 'status' THEN
    SELECT * INTO pj FROM projects WHERE id = it.project_id;
    INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, on_behalf_of, data, at, project_id)
    SELECT it.issue_id, it.repo_id, 'project_status_changed', me, (SELECT p.on_behalf_of FROM principals p WHERE p.id = me),
      jsonb_strip_nulls(jsonb_build_object('project', jsonb_build_object('owner', ow.login, 'number', pj.number, 'title', pj.title),
        'field', fld.name, 'from', (SELECT x->>'name' FROM jsonb_array_elements(fld.options) x WHERE x->>'id' = was::text),
        'to', (SELECT x->>'name' FROM jsonb_array_elements(fld.options) x WHERE x->>'id' = o::text), 'workflow', true)),
      at_, it.project_id
    FROM orgs ow WHERE ow.id = pj.org_id;
  END IF;
END $$;
-- +goose StatementEnd

-- An item added: item_added sets its value, unless it has one.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_item_added() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w project_workflows;
BEGIN
  SELECT * INTO w FROM project_workflows WHERE project_id = NEW.project_id AND kind = 'item_added' AND enabled AND field_id IS NOT NULL;
  IF FOUND AND w.option_id IS NOT NULL
     AND NOT EXISTS (SELECT 1 FROM project_item_values v WHERE v.item_id = NEW.id AND v.field_id = w.field_id) THEN
    PERFORM hagane_project_workflow_set(NEW, w.field_id, w.option_id, false, NEW.created_at);
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER project_items_added AFTER INSERT ON project_items FOR EACH ROW EXECUTE FUNCTION hagane_project_item_added();

-- An issue or pull request closed (item_closed), reopened
-- (item_reopened) or merged (pull_merged): its items take the value their
-- project's workflow sets. An item at an option that Status sets closed
-- closes with stays at it. The issue's row is the caller's already.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_issue_moved() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r record;
  iid uuid;
  kind_ text;
  at_ timestamptz;
BEGIN
  -- NEW is an issues row or a pulls row: each field only as its table has it.
  IF TG_TABLE_NAME = 'pulls' THEN
    iid := NEW.issue_id;
    kind_ := 'pull_merged';
  ELSE
    iid := NEW.id;
    kind_ := CASE WHEN NEW.state = 'closed' THEN 'item_closed' ELSE 'item_reopened' END;
  END IF;
  at_ := coalesce((SELECT i.updated_at FROM issues i WHERE i.id = iid), now());
  FOR r IN SELECT it AS item, w.field_id, w.option_id FROM project_items it
    JOIN project_workflows w ON w.project_id = it.project_id AND w.kind = kind_ AND w.enabled AND w.field_id IS NOT NULL AND w.option_id IS NOT NULL
    WHERE it.issue_id = iid
      AND NOT (kind_ <> 'item_reopened' AND EXISTS (SELECT 1 FROM project_workflows c
        JOIN project_item_values v ON v.item_id = it.id AND v.field_id = c.field_id AND v.option_id = ANY(c.option_ids)
        WHERE c.project_id = it.project_id AND c.kind = 'status_closes' AND c.enabled))
    ORDER BY it.project_id
  LOOP
    PERFORM hagane_project_workflow_set(r.item, r.field_id, r.option_id, true, at_);
  END LOOP;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER issues_project_workflows AFTER UPDATE OF state ON issues FOR EACH ROW
  WHEN (OLD.state IS DISTINCT FROM NEW.state AND NEW.deleted_at IS NULL) EXECUTE FUNCTION hagane_project_issue_moved();
CREATE TRIGGER pulls_project_workflows AFTER UPDATE OF merged_at ON pulls FOR EACH ROW
  WHEN (OLD.merged_at IS NULL AND NEW.merged_at IS NOT NULL) EXECUTE FUNCTION hagane_project_issue_moved();

-- An issue opened, or labelled, in a repo a project's auto_add watches,
-- that matches its filter, is added to it, and its timeline says so (an
-- entry hagane_apply_issue_template lets be). The repo must be the
-- project's owner's. A project that has it already is passed over, and
-- one that is full too, which the workflow's skipped counts.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_auto_add() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  w record;
  iid uuid;
  i issues;
  me uuid := hagane_current_principal();
  cn text;
BEGIN
  IF TG_TABLE_NAME = 'issues' THEN
    iid := NEW.id;
  ELSE
    iid := NEW.issue_id;
  END IF;
  SELECT * INTO i FROM issues WHERE id = iid AND deleted_at IS NULL;
  IF NOT FOUND THEN
    RETURN NULL;
  END IF;
  FOR w IN SELECT x.project_id, x.terms, j.number, j.title, o.login FROM project_workflows x
    JOIN projects j ON j.id = x.project_id
    JOIN repos r ON r.id = i.repo_id AND r.org_id = j.org_id
    JOIN orgs o ON o.id = j.org_id
    WHERE x.kind = 'auto_add' AND x.enabled AND x.repo_id = i.repo_id
      AND NOT EXISTS (SELECT 1 FROM project_items it WHERE it.project_id = x.project_id AND it.issue_id = iid)
    ORDER BY x.project_id
  LOOP
    IF hagane_project_issue_matches(iid, w.terms, (i.updated_at AT TIME ZONE 'UTC')::date) THEN
      BEGIN
        INSERT INTO project_items (project_id, issue_id, creator_id, created_at, updated_at)
        VALUES (w.project_id, iid, NULL, i.updated_at, i.updated_at);
        INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, on_behalf_of, data, at, project_id)
        VALUES (iid, i.repo_id, 'added_to_project', me, (SELECT p.on_behalf_of FROM principals p WHERE p.id = me),
          jsonb_build_object('project', jsonb_build_object('owner', w.login, 'number', w.number, 'title', w.title), 'workflow', true),
          i.updated_at, w.project_id);
      EXCEPTION WHEN check_violation OR unique_violation THEN
        GET STACKED DIAGNOSTICS cn = CONSTRAINT_NAME;
        IF cn = 'project_items_limit' THEN
          UPDATE project_workflows SET skipped = skipped + 1, skipped_at = i.updated_at
          WHERE project_id = w.project_id AND kind = 'auto_add';
        END IF;
      END;
    END IF;
  END LOOP;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER issues_project_auto_add AFTER INSERT ON issues FOR EACH ROW EXECUTE FUNCTION hagane_project_auto_add();
CREATE TRIGGER issue_labels_project_auto_add AFTER INSERT ON issue_labels FOR EACH ROW EXECUTE FUNCTION hagane_project_auto_add();

-- auto_archive, as a worker runs it: archives up to lim items after item
-- after_ (in id order: from the start when null) that match their
-- project's filter, and says how many and the last. The next batch starts
-- after it, so a run asks of each item once. Today is UTC's.
-- +goose StatementBegin
CREATE FUNCTION hagane_projects_auto_archive(now_at timestamptz, after_ uuid, lim integer)
RETURNS TABLE (archived integer, last_id uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  WITH due AS (
    SELECT it.id FROM project_items it
    JOIN project_workflows w ON w.project_id = it.project_id AND w.kind = 'auto_archive' AND w.enabled AND jsonb_array_length(w.terms) > 0
    WHERE it.archived_at IS NULL AND (after_ IS NULL OR it.id > after_)
      AND hagane_project_item_matches(it.id, w.terms, (now_at AT TIME ZONE 'UTC')::date)
    ORDER BY it.id
    LIMIT lim
    FOR UPDATE OF it SKIP LOCKED
  ),
  done AS (UPDATE project_items it SET archived_at = now_at, updated_at = now_at FROM due WHERE it.id = due.id RETURNING it.id)
  SELECT count(*)::integer, (array_agg(d.id ORDER BY d.id DESC))[1] FROM done d;
END $$;
-- +goose StatementEnd

-- ---- lists ----

-- The items of project pid that the request reads, archived or not, that
-- hold every term: a list's rows, for the lot at once. project.read is
-- asked once, and which of the items' repos the request reads in one go
-- (hagane_request_repos_perms); only a confidential issue is asked about
-- alone. The terms then run as the definer, on these items only, and read
-- only what a reader of the item's issue does.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_items_readable(pid uuid, archived_ boolean, terms jsonb, today date)
RETURNS TABLE (id uuid, rank numeric)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE iss uuid[]; pls uuid[];
BEGIN
  IF NOT coalesce('project.read' = ANY(hagane_request_project_perms(pid)), false) THEN
    RETURN;
  END IF;
  SELECT coalesce(array_agg(rp.repo_id) FILTER (WHERE 'repo.issues.read' = ANY(rp.perms)), '{}'),
    coalesce(array_agg(rp.repo_id) FILTER (WHERE 'repo.issues.read' = ANY(rp.perms) AND 'repo.pulls.read' = ANY(rp.perms)), '{}')
  INTO iss, pls
  FROM hagane_request_repos_perms(ARRAY(SELECT DISTINCT i.repo_id FROM project_items x JOIN issues i ON i.id = x.issue_id
    WHERE x.project_id = pid)) rp
  JOIN repos r ON r.id = rp.repo_id AND r.deleted_at IS NULL;
  RETURN QUERY
  SELECT it.id, it.rank FROM project_items it LEFT JOIN issues i ON i.id = it.issue_id
  WHERE it.project_id = pid AND (it.archived_at IS NOT NULL) = archived_
    AND (it.issue_id IS NULL OR (i.deleted_at IS NULL AND i.repo_id = ANY(CASE WHEN i.kind = 'issue' THEN iss ELSE pls END)
      AND (NOT i.confidential OR hagane_request_sees_confidential(i.repo_id, i.id, i.author_id, i.on_behalf_of))))
    AND (jsonb_array_length(terms) = 0 OR hagane_project_item_matches(it.id, terms, today));
END $$;
-- +goose StatementEnd

-- A page of them, in the order asked for: by the sort key (a number
-- first, then text: each worked out once an item), then the view's rank,
-- or the project's. total is how many there are, when counted_.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_items_page(pid uuid, archived_ boolean, terms jsonb, today date, view_ uuid, sort_key text,
  descending_ boolean, off_ integer, lim_ integer, counted_ boolean)
RETURNS TABLE (item_id uuid, ord bigint, total integer)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
BEGIN
  RETURN QUERY
  WITH r AS MATERIALIZED (SELECT * FROM hagane_project_items_readable(pid, archived_, terms, today)),
  k AS (
    SELECT r.id, coalesce(vr.rank, r.rank) AS rank,
      CASE WHEN sort_key <> '' THEN hagane_project_item_num(r.id, sort_key) END AS nk,
      CASE WHEN sort_key <> '' THEN hagane_project_item_text(r.id, sort_key) END AS tk
    FROM r LEFT JOIN project_view_ranks vr ON vr.view_id = view_ AND vr.item_id = r.id
  ),
  o AS (
    SELECT k.id, row_number() OVER (ORDER BY
        CASE WHEN NOT descending_ THEN k.nk END ASC NULLS LAST, CASE WHEN descending_ THEN k.nk END DESC NULLS LAST,
        CASE WHEN NOT descending_ THEN k.tk END ASC NULLS LAST, CASE WHEN descending_ THEN k.tk END DESC NULLS LAST,
        k.rank, k.id) AS ord,
      CASE WHEN counted_ THEN (count(*) OVER ())::integer END AS total
    FROM k
  )
  SELECT o.id, o.ord, o.total FROM o WHERE o.ord > off_ ORDER BY o.ord LIMIT lim_;
END $$;
-- +goose StatementEnd

-- How many of the same items have each value of field field_ (an
-- option's or iteration's id), and how many none (null): a board's
-- columns, in one go.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_items_counts(pid uuid, archived_ boolean, terms jsonb, today date, field_ uuid)
RETURNS TABLE (value_id uuid, n integer)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(v.option_id, v.iteration_id), count(*)::integer
  FROM hagane_project_items_readable(pid, archived_, terms, today) r
  LEFT JOIN project_item_values v ON v.item_id = r.id AND v.field_id = field_
  GROUP BY 1
$$;
-- +goose StatementEnd

-- Ranks that have run out of room between two items get room again: the
-- project's (view_ null) or a view's, every item's, 1024 apart in the
-- order they are in, the hidden ones' too. The project's row is shared
-- first, then every item's taken in id order, so two of these, or this
-- and a deletion of the project, wait for each other in turn.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_respace(pid uuid, view_ uuid) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT coalesce('project.write' = ANY(hagane_request_project_perms(pid)), false) THEN
    RAISE EXCEPTION 'project.write is needed' USING ERRCODE = 'insufficient_privilege';
  END IF;
  PERFORM 1 FROM projects WHERE id = pid FOR SHARE;
  PERFORM 1 FROM project_items WHERE project_id = pid ORDER BY id FOR UPDATE;
  IF view_ IS NULL THEN
    UPDATE project_items it SET rank = x.n * 1024
    FROM (SELECT y.id, row_number() OVER (ORDER BY y.rank, y.id) AS n FROM project_items y WHERE y.project_id = pid) x
    WHERE it.id = x.id AND it.rank <> x.n * 1024;
  ELSE
    INSERT INTO project_view_ranks (view_id, item_id, project_id, rank)
    SELECT view_, it.id, pid, 1024 * row_number() OVER (ORDER BY coalesce(vr.rank, it.rank), it.id)
    FROM project_items it LEFT JOIN project_view_ranks vr ON vr.view_id = view_ AND vr.item_id = it.id
    WHERE it.project_id = pid AND EXISTS (SELECT 1 FROM project_views v WHERE v.id = view_ AND v.project_id = pid)
    ON CONFLICT (view_id, item_id) DO UPDATE SET rank = excluded.rank;
  END IF;
END $$;
-- +goose StatementEnd

-- ---- issue templates ----

-- 00105's, letting be a project's entries on the timeline: auto_add writes
-- one as the issue is opened, before its template is applied.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_apply_issue_template(iid uuid, label_ids uuid[], assignee_ids uuid[]) RETURNS uuid[]
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE rid uuid; secret boolean; assigned uuid[];
BEGIN
  SELECT i.repo_id, i.confidential INTO rid, secret FROM issues i
   WHERE i.id = iid AND i.kind = 'issue' AND i.author_id = hagane_current_principal()
     AND 'repo.issues.create' = ANY(hagane_request_repo_perms(i.repo_id))
     AND NOT EXISTS (SELECT 1 FROM issue_events e WHERE e.issue_id = i.id AND e.project_id IS NULL);
  IF rid IS NULL THEN
    RAISE EXCEPTION 'not an issue the caller has just opened' USING ERRCODE = 'insufficient_privilege';
  END IF;
  INSERT INTO issue_labels (issue_id, label_id)
  SELECT iid, l.id FROM labels l WHERE l.id = ANY(label_ids) AND l.repo_id = rid
  ON CONFLICT DO NOTHING;
  WITH added AS (INSERT INTO issue_assignees (issue_id, principal_id)
  SELECT iid, p.id FROM principals p
   WHERE p.id = ANY(assignee_ids) AND p.deleted_at IS NULL
     AND p.enterprise_id = (SELECT r.enterprise_id FROM repos r WHERE r.id = rid)
     AND ARRAY['repo.issues.read', CASE WHEN secret THEN 'repo.issues.confidential.read' ELSE 'repo.issues.read' END]
         <@ hagane_effective_repo_perms(p.id, NULL, rid)
  ON CONFLICT DO NOTHING RETURNING principal_id)
  SELECT coalesce(array_agg(principal_id), '{}') INTO assigned FROM added;
  RETURN assigned;
END
$$;
-- +goose StatementEnd

-- ---- policies ----

-- A project is read with project.read, made with org.projects.create in
-- its owner (a user in their personal org: hagane_request_planning_perms),
-- and changed and deleted by its admins.
ALTER TABLE projects ENABLE ROW LEVEL SECURITY;
CREATE POLICY projects_read ON projects FOR SELECT TO hagane_app
  USING ('project.read' = ANY(hagane_request_project_perms(id)));
CREATE POLICY projects_insert ON projects FOR INSERT TO hagane_app
  WITH CHECK ('org.projects.create' = ANY(hagane_request_planning_perms(org_id)) AND creator_id = hagane_current_principal());
CREATE POLICY projects_update ON projects FOR UPDATE TO hagane_app
  USING ('project.admin' = ANY(hagane_request_project_perms(id)))
  WITH CHECK ('project.admin' = ANY(hagane_request_project_perms(id)));
CREATE POLICY projects_delete ON projects FOR DELETE TO hagane_app
  USING ('project.admin' = ANY(hagane_request_project_perms(id)));
GRANT SELECT, INSERT, UPDATE, DELETE ON projects TO hagane_app;

-- Who has a role on one: its admins see and change that.
ALTER TABLE project_collaborators ENABLE ROW LEVEL SECURITY;
CREATE POLICY project_collaborators_all ON project_collaborators FOR ALL TO hagane_app
  USING ('project.admin' = ANY(hagane_request_project_perms(project_id)))
  WITH CHECK ('project.admin' = ANY(hagane_request_project_perms(project_id)));
GRANT SELECT, INSERT, UPDATE, DELETE ON project_collaborators TO hagane_app;
ALTER TABLE project_teams ENABLE ROW LEVEL SECURITY;
CREATE POLICY project_teams_all ON project_teams FOR ALL TO hagane_app
  USING ('project.admin' = ANY(hagane_request_project_perms(project_id)))
  WITH CHECK ('project.admin' = ANY(hagane_request_project_perms(project_id)));
GRANT SELECT, INSERT, UPDATE, DELETE ON project_teams TO hagane_app;

-- Fields and views: read with the project, written with project.write.
ALTER TABLE project_fields ENABLE ROW LEVEL SECURITY;
CREATE POLICY project_fields_read ON project_fields FOR SELECT TO hagane_app
  USING ('project.read' = ANY(hagane_request_project_perms(project_id)));
CREATE POLICY project_fields_write ON project_fields FOR ALL TO hagane_app
  USING ('project.write' = ANY(hagane_request_project_perms(project_id)))
  WITH CHECK ('project.write' = ANY(hagane_request_project_perms(project_id)));
GRANT SELECT, INSERT, UPDATE, DELETE ON project_fields TO hagane_app;
ALTER TABLE project_views ENABLE ROW LEVEL SECURITY;
CREATE POLICY project_views_read ON project_views FOR SELECT TO hagane_app
  USING ('project.read' = ANY(hagane_request_project_perms(project_id)));
CREATE POLICY project_views_write ON project_views FOR ALL TO hagane_app
  USING ('project.write' = ANY(hagane_request_project_perms(project_id)))
  WITH CHECK ('project.write' = ANY(hagane_request_project_perms(project_id)));
GRANT SELECT, INSERT, UPDATE, DELETE ON project_views TO hagane_app;

-- An item is read, and written, only by those who read its issue too.
ALTER TABLE project_items ENABLE ROW LEVEL SECURITY;
CREATE POLICY project_items_read ON project_items FOR SELECT TO hagane_app
  USING ('project.read' = ANY(hagane_request_project_perms(project_id))
    AND (issue_id IS NULL OR hagane_reads_project_issue(issue_id)));
CREATE POLICY project_items_write ON project_items FOR ALL TO hagane_app
  USING ('project.write' = ANY(hagane_request_project_perms(project_id))
    AND (issue_id IS NULL OR hagane_reads_project_issue(issue_id)))
  WITH CHECK ('project.write' = ANY(hagane_request_project_perms(project_id))
    AND (issue_id IS NULL OR hagane_reads_project_issue(issue_id)));
GRANT SELECT, INSERT, UPDATE, DELETE ON project_items TO hagane_app;

-- An item's values and ranks, as the item is (its policy is in the
-- subquery's).
ALTER TABLE project_item_values ENABLE ROW LEVEL SECURITY;
CREATE POLICY project_item_values_read ON project_item_values FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM project_items it WHERE it.id = item_id));
CREATE POLICY project_item_values_write ON project_item_values FOR ALL TO hagane_app
  USING ('project.write' = ANY(hagane_request_project_perms(project_id)) AND EXISTS (SELECT 1 FROM project_items it WHERE it.id = item_id))
  WITH CHECK ('project.write' = ANY(hagane_request_project_perms(project_id)) AND EXISTS (SELECT 1 FROM project_items it WHERE it.id = item_id));
GRANT SELECT, INSERT, UPDATE, DELETE ON project_item_values TO hagane_app;
ALTER TABLE project_view_ranks ENABLE ROW LEVEL SECURITY;
CREATE POLICY project_view_ranks_read ON project_view_ranks FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM project_items it WHERE it.id = item_id));
CREATE POLICY project_view_ranks_write ON project_view_ranks FOR ALL TO hagane_app
  USING ('project.write' = ANY(hagane_request_project_perms(project_id)) AND EXISTS (SELECT 1 FROM project_items it WHERE it.id = item_id))
  WITH CHECK ('project.write' = ANY(hagane_request_project_perms(project_id)) AND EXISTS (SELECT 1 FROM project_items it WHERE it.id = item_id));
GRANT SELECT, INSERT, UPDATE, DELETE ON project_view_ranks TO hagane_app;

-- Workflows: read with the project, changed by its admins. Every project
-- has its rows from the start, so they are only updated.
ALTER TABLE project_workflows ENABLE ROW LEVEL SECURITY;
CREATE POLICY project_workflows_read ON project_workflows FOR SELECT TO hagane_app
  USING ('project.read' = ANY(hagane_request_project_perms(project_id)));
CREATE POLICY project_workflows_update ON project_workflows FOR UPDATE TO hagane_app
  USING ('project.admin' = ANY(hagane_request_project_perms(project_id)))
  WITH CHECK ('project.admin' = ANY(hagane_request_project_perms(project_id)));
GRANT SELECT, UPDATE ON project_workflows TO hagane_app;

-- A timeline entry that names a project is read with it.
DROP POLICY issue_events_read ON issue_events;
CREATE POLICY issue_events_read ON issue_events FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) AND hagane_sees_issue(issue_id)
    AND (project_id IS NULL OR 'project.read' = ANY(hagane_request_project_perms(project_id))));

-- An event about a project (project_id) is read with project.read: one
-- about an item of an issue (repo_id) also with the event's permission on
-- the issue's repo, and one about the project or a draft with project.read
-- alone. hagane_activity reads none of them (hagane_activity_type).
DROP POLICY events_read ON events;
CREATE POLICY events_read ON events FOR SELECT TO hagane_app
  USING (repo_id IS NOT NULL AND perm = ANY(hagane_request_repo_perms(repo_id))
    AND (project_id IS NULL OR 'project.read' = ANY(hagane_request_project_perms(project_id))));
DROP POLICY events_read_org ON events;
CREATE POLICY events_read_org ON events FOR SELECT TO hagane_app
  USING (repo_id IS NULL AND project_id IS NULL AND org_id IS NOT NULL AND perm = ANY(hagane_request_org_perms(org_id)));
CREATE POLICY events_read_project ON events FOR SELECT TO hagane_app
  USING (repo_id IS NULL AND project_id IS NOT NULL AND perm = 'project.read'
    AND 'project.read' = ANY(hagane_request_project_perms(project_id)));

-- ---- webhooks ----

-- As in 00141, and GitHub's projects_v2 and projects_v2_item.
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
      'pull_review_comment.deleted', 'issue.parent_changed', 'issue.sub_issues_changed', 'issue.links_changed',
      'issue.typed', 'issue.untyped',
      'project.created', 'project.edited', 'project.closed', 'project.reopened', 'project.deleted',
      'project_item.created', 'project_item.edited', 'project_item.archived', 'project_item.restored',
      'project_item.deleted', 'project_item.converted', 'project_item.reordered')
$$;
-- +goose StatementEnd

-- +goose StatementBegin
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
      -- A project's event reaches the org's hooks only, and only those whose
      -- creator reads the project, and the item's issue.
      AND (e.project_id IS NULL OR (h.org_id IS NOT NULL
        AND 'project.read' = ANY(hagane_effective_project_perms(h.created_by, NULL, e.project_id))))
      AND e.perm = ANY(CASE WHEN e.repo_id IS NOT NULL THEN hagane_effective_repo_perms(h.created_by, NULL, e.repo_id)
        WHEN e.project_id IS NOT NULL THEN hagane_effective_project_perms(h.created_by, NULL, e.project_id)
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
  -- Nor is a project's that its hook's creator no longer reads.
  UPDATE webhook_deliveries d SET state = 'failed', last_error = 'not sent: the hook''s creator no longer reads the project'
  FROM webhooks h, events e
  WHERE hagane_current_principal() IS NULL AND d.state = 'pending' AND d.next_attempt_at <= now_at AND h.id = d.webhook_id
    AND e.enterprise_id = d.enterprise_id AND e.seq = d.event_seq AND e.project_id IS NOT NULL
    AND NOT ('project.read' = ANY(hagane_effective_project_perms(h.created_by, NULL, e.project_id))
      AND (e.repo_id IS NULL OR e.perm = ANY(hagane_effective_repo_perms(h.created_by, NULL, e.repo_id))));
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
  IF by_ IS NULL THEN
    RETURN NULL;
  END IF;
  -- A project's event: its hook's creator still reads the project. One
  -- about the project, or a draft, has no repo.
  IF e.project_id IS NOT NULL AND NOT 'project.read' = ANY(hagane_effective_project_perms(by_, NULL, e.project_id)) THEN
    RETURN NULL;
  END IF;
  IF e.repo_id IS NULL THEN
    RETURN CASE WHEN e.type LIKE 'project.%' OR e.type LIKE 'project\_item.%' THEN jsonb_build_object('project', true) END;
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

-- +goose StatementEnd

-- Search gains project:owner/n, of a project the request reads. Each
-- item counts only as its issue does. 00141's, with project_.
DROP FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[], boolean, uuid, boolean, boolean, boolean, text[], jsonb);
-- +goose StatementBegin
CREATE FUNCTION hagane_search_issues(text_ text, kind_ text, state_ text, merged_ boolean, draft_ boolean,
  repos_ text[], orgs_ text[], author_ uuid, assignee_ uuid, labels_ text[], sort_ text, descending_ boolean,
  off_ integer, lim_ integer, only_ uuid[], confidential_ boolean, parent_ uuid, has_sub_ boolean, blocked_ boolean,
  blocking_ boolean, types_ text[], fields_ jsonb, project_ uuid)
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
  IF cardinality(ids) = 0 OR (project_ IS NOT NULL AND NOT 'project.read' = ANY(hagane_request_project_perms(project_))) THEN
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
      AND (cardinality($21) = 0 OR EXISTS (SELECT 1 FROM issue_types t WHERE t.id = i.type_id AND lower(t.name) = ANY($21)))
      AND ($22 IS NULL OR hagane_issue_fields_match(i.id, $22))
      AND ($23 IS NULL OR EXISTS (SELECT 1 FROM project_items pi WHERE pi.project_id = $23 AND pi.issue_id = i.id))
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
    confidential_, parent_, coalesce(has_sub_, false), coalesce(blocked_, false), coalesce(blocking_, false),
    coalesce(types_, '{}'), fields_, project_;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[], boolean, uuid, boolean, boolean, boolean, text[], jsonb, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[], boolean, uuid, boolean, boolean, boolean, text[], jsonb, uuid) TO hagane_app;

REVOKE ALL ON FUNCTION hagane_project_role_perms(text), hagane_own_project_perms(uuid, uuid), hagane_principal_project_perms(uuid, uuid),
  hagane_effective_project_perms(uuid, uuid, uuid), hagane_own_projects_perms(uuid, uuid[]), hagane_principal_projects_perms(uuid, uuid[]),
  hagane_effective_projects_perms(uuid, uuid, uuid[]), hagane_request_memo_key(), hagane_request_project_perms(uuid),
  hagane_request_projects_perms(uuid[]), hagane_authorize_project(text, bigint), hagane_project_reads_repo(uuid, text),
  hagane_reads_project_issue(uuid), hagane_project_number(), hagane_project_defaults(), hagane_project_items_count(),
  hagane_project_grant_check(), hagane_project_reserved(text), hagane_project_field_check(), hagane_project_field_gone(),
  hagane_project_item_check(), hagane_project_value_check(), hagane_project_view_check(),
  hagane_project_value_in(text, float8, date, uuid, uuid, jsonb, date), hagane_project_issue_term(uuid, text, jsonb, date),
  hagane_project_issue_matches(uuid, jsonb, date), hagane_project_item_matches(uuid, jsonb, date),
  hagane_project_item_num(uuid, text), hagane_project_item_text(uuid, text),
  hagane_project_workflow_set(project_items, uuid, uuid, boolean, timestamptz), hagane_project_item_added(),
  hagane_project_issue_moved(), hagane_project_auto_add(), hagane_projects_auto_archive(timestamptz, uuid, integer),
  hagane_project_items_readable(uuid, boolean, jsonb, date),
  hagane_project_items_page(uuid, boolean, jsonb, date, uuid, text, boolean, integer, integer, boolean),
  hagane_project_items_counts(uuid, boolean, jsonb, date, uuid), hagane_project_respace(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_request_project_perms(uuid), hagane_request_projects_perms(uuid[]), hagane_authorize_project(text, bigint),
  hagane_reads_project_issue(uuid), hagane_project_value_in(text, float8, date, uuid, uuid, jsonb, date),
  hagane_project_issue_term(uuid, text, jsonb, date), hagane_project_item_matches(uuid, jsonb, date),
  hagane_project_item_num(uuid, text), hagane_project_item_text(uuid, text), hagane_projects_auto_archive(timestamptz, uuid, integer),
  hagane_project_items_page(uuid, boolean, jsonb, date, uuid, text, boolean, integer, integer, boolean),
  hagane_project_items_counts(uuid, boolean, jsonb, date, uuid), hagane_project_respace(uuid, uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[], boolean, uuid, boolean, boolean, boolean, text[], jsonb, uuid);
-- +goose StatementBegin
CREATE FUNCTION hagane_search_issues(text_ text, kind_ text, state_ text, merged_ boolean, draft_ boolean,
  repos_ text[], orgs_ text[], author_ uuid, assignee_ uuid, labels_ text[], sort_ text, descending_ boolean,
  off_ integer, lim_ integer, only_ uuid[], confidential_ boolean, parent_ uuid, has_sub_ boolean, blocked_ boolean,
  blocking_ boolean, types_ text[], fields_ jsonb)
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
      AND (cardinality($21) = 0 OR EXISTS (SELECT 1 FROM issue_types t WHERE t.id = i.type_id AND lower(t.name) = ANY($21)))
      AND ($22 IS NULL OR hagane_issue_fields_match(i.id, $22))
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
    confidential_, parent_, coalesce(has_sub_, false), coalesce(blocked_, false), coalesce(blocking_, false),
    coalesce(types_, '{}'), fields_;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[], boolean, uuid, boolean, boolean, boolean, text[], jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[], boolean, uuid, boolean, boolean, boolean, text[], jsonb) TO hagane_app;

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
      'pull_review_comment.deleted', 'issue.parent_changed', 'issue.sub_issues_changed', 'issue.links_changed',
      'issue.typed', 'issue.untyped')
$$;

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

-- +goose StatementEnd
DROP POLICY events_read_project ON events;
DROP POLICY events_read_org ON events;
CREATE POLICY events_read_org ON events FOR SELECT TO hagane_app
  USING (repo_id IS NULL AND org_id IS NOT NULL AND perm = ANY(hagane_request_org_perms(org_id)));
DROP POLICY events_read ON events;
CREATE POLICY events_read ON events FOR SELECT TO hagane_app
  USING (repo_id IS NOT NULL AND perm = ANY(hagane_request_repo_perms(repo_id)));
DROP POLICY issue_events_read ON issue_events;
CREATE POLICY issue_events_read ON issue_events FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) AND hagane_sees_issue(issue_id));
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_apply_issue_template(iid uuid, label_ids uuid[], assignee_ids uuid[]) RETURNS uuid[]
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE rid uuid; secret boolean; assigned uuid[];
BEGIN
  SELECT i.repo_id, i.confidential INTO rid, secret FROM issues i
   WHERE i.id = iid AND i.kind = 'issue' AND i.author_id = hagane_current_principal()
     AND 'repo.issues.create' = ANY(hagane_request_repo_perms(i.repo_id))
     AND NOT EXISTS (SELECT 1 FROM issue_events e WHERE e.issue_id = i.id);
  IF rid IS NULL THEN
    RAISE EXCEPTION 'not an issue the caller has just opened' USING ERRCODE = 'insufficient_privilege';
  END IF;
  INSERT INTO issue_labels (issue_id, label_id)
  SELECT iid, l.id FROM labels l WHERE l.id = ANY(label_ids) AND l.repo_id = rid
  ON CONFLICT DO NOTHING;
  WITH added AS (INSERT INTO issue_assignees (issue_id, principal_id)
  SELECT iid, p.id FROM principals p
   WHERE p.id = ANY(assignee_ids) AND p.deleted_at IS NULL
     AND p.enterprise_id = (SELECT r.enterprise_id FROM repos r WHERE r.id = rid)
     AND ARRAY['repo.issues.read', CASE WHEN secret THEN 'repo.issues.confidential.read' ELSE 'repo.issues.read' END]
         <@ hagane_effective_repo_perms(p.id, NULL, rid)
  ON CONFLICT DO NOTHING RETURNING principal_id)
  SELECT coalesce(array_agg(principal_id), '{}') INTO assigned FROM added;
  RETURN assigned;
END
$$;
-- +goose StatementEnd
DROP TRIGGER issue_labels_project_auto_add ON issue_labels;
DROP TRIGGER issues_project_auto_add ON issues;
DROP TRIGGER pulls_project_workflows ON pulls;
DROP TRIGGER issues_project_workflows ON issues;
DELETE FROM events WHERE project_id IS NOT NULL;
DROP INDEX events_project;
ALTER TABLE events DROP COLUMN project_id;
DELETE FROM issue_events WHERE project_id IS NOT NULL;
DROP INDEX issue_events_project;
ALTER TABLE issue_events DROP COLUMN project_id;
DROP FUNCTION hagane_project_workflow_set(project_items, uuid, uuid, boolean, timestamptz);
DROP TABLE project_workflows;
DROP TABLE project_view_ranks;
DROP TABLE project_views;
DROP TABLE project_item_values;
DROP TABLE project_items;
DROP TABLE project_fields;
DROP TABLE project_teams;
DROP TABLE project_collaborators;
DROP TABLE project_numbers;
DROP TABLE projects;
DROP FUNCTION hagane_project_respace(uuid, uuid);
DROP FUNCTION hagane_project_items_counts(uuid, boolean, jsonb, date, uuid);
DROP FUNCTION hagane_project_items_page(uuid, boolean, jsonb, date, uuid, text, boolean, integer, integer, boolean);
DROP FUNCTION hagane_project_items_readable(uuid, boolean, jsonb, date);
DROP FUNCTION hagane_projects_auto_archive(timestamptz, uuid, integer);
DROP FUNCTION hagane_project_items_count();
DROP FUNCTION hagane_project_auto_add();
DROP FUNCTION hagane_project_issue_moved();
DROP FUNCTION hagane_project_item_added();
DROP FUNCTION hagane_project_item_text(uuid, text);
DROP FUNCTION hagane_project_item_num(uuid, text);
DROP FUNCTION hagane_project_item_matches(uuid, jsonb, date);
DROP FUNCTION hagane_project_issue_matches(uuid, jsonb, date);
DROP FUNCTION hagane_project_issue_term(uuid, text, jsonb, date);
DROP FUNCTION hagane_project_value_in(text, float8, date, uuid, uuid, jsonb, date);
DROP FUNCTION hagane_project_view_check();
DROP FUNCTION hagane_project_value_check();
DROP FUNCTION hagane_project_item_check();
DROP FUNCTION hagane_project_field_gone();
DROP FUNCTION hagane_project_field_check();
DROP FUNCTION hagane_project_reserved(text);
DROP FUNCTION hagane_project_grant_check();
DROP FUNCTION hagane_project_defaults();
DROP FUNCTION hagane_project_number();
DROP FUNCTION hagane_reads_project_issue(uuid);
DROP FUNCTION hagane_project_reads_repo(uuid, text);
DROP FUNCTION hagane_authorize_project(text, bigint);
DROP FUNCTION hagane_request_projects_perms(uuid[]);
DROP FUNCTION hagane_request_project_perms(uuid);
DROP FUNCTION hagane_request_memo_key();
DROP FUNCTION hagane_effective_projects_perms(uuid, uuid, uuid[]);
DROP FUNCTION hagane_principal_projects_perms(uuid, uuid[]);
DROP FUNCTION hagane_own_projects_perms(uuid, uuid[]);
DROP FUNCTION hagane_effective_project_perms(uuid, uuid, uuid);
DROP FUNCTION hagane_principal_project_perms(uuid, uuid);
DROP FUNCTION hagane_own_project_perms(uuid, uuid);
DROP FUNCTION hagane_project_role_perms(text);
DELETE FROM roles WHERE level = 'project';
ALTER TABLE roles DROP CONSTRAINT roles_level_check;
ALTER TABLE roles ADD CONSTRAINT roles_level_check CHECK (level IN ('repo', 'org', 'team', 'enterprise'));
