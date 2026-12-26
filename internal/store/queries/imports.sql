-- Importing from other forges (00111).

-- name: ImportConnections :many
SELECT c.id::uuid AS id, c.name::text AS name, c.kind::text AS kind, c.host::text AS host, c.auth::text AS auth,
  c.account::text AS account, coalesce(c.app_id, 0)::bigint AS app_id, c.app_url::text AS app_url, c.orgs::text[] AS orgs,
  c.created_at::timestamptz AS created_at, coalesce(c.expires_at, 'epoch')::timestamptz AS expires_at,
  c.checked_at::timestamptz AS checked_at, c.check_error::text AS check_error,
  coalesce(c.last_used_at, 'epoch')::timestamptz AS last_used_at, c.in_use::boolean AS in_use
FROM hagane_import_connections(sqlc.arg(enterprise_id)::uuid, sqlc.narg(id)::uuid) AS c;

-- name: GrantImportConnection :one
SELECT hagane_import_connection_grant(sqlc.arg(enterprise_id)::uuid, sqlc.arg(id)::uuid, sqlc.arg(orgs)::text[])::text AS unknown;

-- name: CreateImportConnection :exec
SELECT hagane_create_import_connection(sqlc.arg(enterprise_id)::uuid, sqlc.arg(id)::uuid, sqlc.arg(name)::text, sqlc.arg(kind)::text,
  sqlc.arg(host)::text, sqlc.arg(auth)::text, sqlc.arg(account)::text, sqlc.narg(app_id)::bigint, sqlc.arg(app_url)::text,
  sqlc.arg(sealed)::text, sqlc.narg(expires_at)::timestamptz, sqlc.arg(now)::timestamptz);

-- name: UpdateImportConnection :exec
SELECT hagane_update_import_connection(sqlc.arg(enterprise_id)::uuid, sqlc.arg(id)::uuid, sqlc.narg(name)::text,
  sqlc.narg(sealed)::text, sqlc.arg(account)::text, sqlc.narg(expires_at)::timestamptz, sqlc.arg(now)::timestamptz);

-- name: DeleteImportConnection :one
SELECT hagane_delete_import_connection(sqlc.arg(enterprise_id)::uuid, sqlc.arg(id)::uuid)::boolean AS deleted;

-- name: UseImportConnection :many
SELECT c.kind::text AS kind, c.host::text AS host, c.auth::text AS auth, c.app_id::bigint AS app_id, c.secret::text AS secret
FROM hagane_import_connection_use(sqlc.arg(id)::uuid, sqlc.narg(org_id)::uuid) AS c;

-- name: ImportConnectionChecked :exec
SELECT hagane_import_connection_checked(sqlc.arg(id)::uuid, sqlc.arg(account)::text, sqlc.narg(expires_at)::timestamptz,
  sqlc.arg(err)::text, sqlc.arg(now)::timestamptz);

-- name: BeginImportApp :exec
SELECT hagane_import_app_begin(sqlc.arg(enterprise_id)::uuid, sqlc.arg(state_hash)::bytea, sqlc.arg(kind)::text, sqlc.arg(name)::text,
  sqlc.arg(host)::text, sqlc.arg(sealed)::text, sqlc.arg(expires_at)::timestamptz, sqlc.arg(now)::timestamptz);

-- name: TakeImportApp :many
SELECT f.name::text AS name, f.host::text AS host, f.secret::text AS secret
FROM hagane_import_app_take(sqlc.arg(enterprise_id)::uuid, sqlc.arg(state_hash)::bytea, sqlc.arg(kind)::text, sqlc.arg(now)::timestamptz) AS f;

-- name: HoldImportOauth :many
SELECT h.secret::text AS secret, h.in_use_until::timestamptz AS in_use_until FROM hagane_import_oauth_hold(sqlc.arg(id)::uuid) AS h;

-- name: SetImportOauth :exec
SELECT hagane_import_oauth_set(sqlc.arg(id)::uuid, sqlc.narg(sealed)::text, sqlc.arg(in_use)::timestamptz, sqlc.narg(err)::text,
  sqlc.arg(now)::timestamptz);

-- name: OrgImportConnections :many
SELECT c.id::uuid AS id, c.name::text AS name, c.kind::text AS kind, c.host::text AS host, c.account::text AS account,
  c.problem::text AS problem
FROM hagane_org_import_connections(sqlc.arg(org_id)::uuid) AS c;

-- name: CreateImport :one
SELECT coalesce(hagane_create_import(sqlc.arg(id)::uuid, sqlc.arg(org_id)::uuid, sqlc.arg(connection_id)::uuid, sqlc.arg(repos)::jsonb,
  sqlc.arg(now)::timestamptz), '00000000-0000-0000-0000-000000000000')::uuid AS id;

-- name: Imports :many
-- Times that aren't set are the epoch.
SELECT i.id::uuid AS id, i.connection::text AS connection, i.kind::text AS kind,
  i.host::text AS host, i.state::text AS state, i.accept_missing_lfs::boolean AS accept_missing_lfs, coalesce(i.created_by, '00000000-0000-0000-0000-000000000000')::uuid AS created_by,
  i.created_at::timestamptz AS created_at, coalesce(i.started_at, 'epoch')::timestamptz AS started_at,
  coalesce(i.finished_at, 'epoch')::timestamptz AS finished_at, coalesce(i.cancelled_at, 'epoch')::timestamptz AS cancelled_at,
  i.repos::int AS repos, i.done::int AS done, i.failed::int AS failed
FROM hagane_imports(sqlc.arg(org_id)::uuid, sqlc.narg(id)::uuid, sqlc.narg(before_at)::timestamptz, sqlc.narg(before_id)::uuid,
  sqlc.arg(lim)::int) AS i;

-- name: ImportRepos :many
SELECT r.id::uuid AS id, r.source::text AS source, r.name::text AS name, r.visibility::text AS visibility, r.state::text AS state,
  r.phase::text AS phase, r.description::text AS description, r.default_branch::text AS default_branch, r.has_lfs::boolean AS has_lfs,
  r.plan::jsonb AS plan, r.report::jsonb AS report, coalesce(r.repo_id, '00000000-0000-0000-0000-000000000000')::uuid AS repo_id,
  r.gitdb_id::bigint AS gitdb_id, r.last_error::text AS last_error, r.not_before::timestamptz AS not_before,
  r.updated_at::timestamptz AS updated_at
FROM hagane_import_repos(sqlc.arg(org_id)::uuid, sqlc.arg(import_id)::uuid) AS r;

-- name: UpdateImport :exec
SELECT hagane_update_import(sqlc.arg(org_id)::uuid, sqlc.arg(id)::uuid, sqlc.narg(accept_missing_lfs)::boolean, sqlc.arg(repos)::jsonb,
  sqlc.arg(now)::timestamptz);

-- name: GoImport :one
SELECT hagane_import_go(sqlc.arg(org_id)::uuid, sqlc.arg(id)::uuid, sqlc.arg(again)::boolean, sqlc.arg(now)::timestamptz)::int AS queued;

-- name: OpenImportRepo :exec
SELECT hagane_import_open(sqlc.arg(org_id)::uuid, sqlc.arg(import_id)::uuid, sqlc.arg(id)::uuid, sqlc.arg(tip)::text,
  sqlc.arg(now)::timestamptz);

-- name: CancelImport :many
SELECT c.repo_id::uuid AS repo_id, c.gitdb_id::bigint AS gitdb_id
FROM hagane_import_cancel(sqlc.arg(org_id)::uuid, sqlc.arg(id)::uuid, sqlc.arg(now)::timestamptz) AS c;

-- name: ImportIdentities :many
-- Whom each is mapped to is the nil UUID for nobody.
SELECT i.id::uuid AS id, i.host::text AS host, i.source_id::text AS source_id, i.login::text AS login, i.url::text AS url,
  coalesce(i.mapped_to, '00000000-0000-0000-0000-000000000000')::uuid AS mapped_to,
  coalesce(i.mapped_by, '00000000-0000-0000-0000-000000000000')::uuid AS mapped_by, coalesce(i.mapped_at, 'epoch')::timestamptz AS mapped_at,
  i.applying::boolean AS applying, i.wrote::int AS wrote, i.confidential::int AS confidential
FROM hagane_import_identities(sqlc.arg(enterprise_id)::uuid, sqlc.arg(search)::text, sqlc.arg(host)::text, sqlc.narg(mapped)::boolean,
  sqlc.arg(after_login)::text, sqlc.narg(after_id)::uuid, sqlc.arg(lim)::int) AS i;

-- name: MapImportIdentities :many
SELECT m.id::uuid AS id, m.host::text AS host, m.source_id::text AS source_id, m.login::text AS login,
  coalesce(m.was, '00000000-0000-0000-0000-000000000000')::uuid AS was, coalesce(m.person, '00000000-0000-0000-0000-000000000000')::uuid AS person,
  m.confidential::int AS confidential, m.problem::text AS problem
FROM hagane_import_map(sqlc.arg(enterprise_id)::uuid, sqlc.arg(changes)::jsonb, sqlc.arg(write)::boolean, sqlc.arg(now)::timestamptz) AS m;

-- The worker's, as no one.

-- name: ApplyImportMapping :one
SELECT hagane_import_apply(sqlc.arg(lim)::int, sqlc.arg(now)::timestamptz)::boolean AS worked;

-- name: ImportClaim :many
SELECT c.id::uuid AS id, c.lease::uuid AS lease, c.import_id::uuid AS import_id, c.org_id::uuid AS org_id, c.org::text AS org,
  c.gitdb_org::text AS gitdb_org, coalesce(c.connection_id, '00000000-0000-0000-0000-000000000000')::uuid AS connection_id,
  c.host::text AS host, c.auth::text AS auth, c.app_id::bigint AS app_id, c.secret::text AS secret, c.granted::boolean AS granted,
  c.source::text AS source, c.name::text AS name, c.visibility::text AS visibility, c.state::text AS state, c.phase::text AS phase,
  c.description::text AS description, c.default_branch::text AS default_branch, c.topics::text[] AS topics,
  c.accept_missing_lfs::boolean AS accept_missing_lfs, coalesce(c.repo_id, '00000000-0000-0000-0000-000000000000')::uuid AS repo_id,
  c.gitdb_id::bigint AS gitdb_id, c.generation::bigint AS generation, c.attempts::int AS attempts, c.credential::text AS credential, c.kind::text AS kind
FROM hagane_import_claim(sqlc.arg(now)::timestamptz, sqlc.arg(lasts)::interval) AS c;

-- name: ImportRenew :one
SELECT hagane_import_renew(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(until)::timestamptz)::boolean AS held;

-- name: ImportPlanned :one
SELECT hagane_import_planned(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(description)::text, sqlc.arg(default_branch)::text,
  sqlc.arg(topics)::text[], sqlc.arg(archived)::boolean, sqlc.arg(has_lfs)::boolean, sqlc.arg(plan)::jsonb,
  sqlc.arg(now)::timestamptz)::boolean AS held;

-- name: ImportSiblings :many
SELECT s.source::text AS source, s.name::text AS name FROM hagane_import_siblings(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid) AS s;

-- name: ImportFiles :many
SELECT f.oid::text AS oid, f.size::bigint AS size FROM hagane_import_files(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid) AS f;

-- name: ImportEnterprise :one
SELECT coalesce(hagane_import_enterprise(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid), '00000000-0000-0000-0000-000000000000')::uuid AS enterprise_id;

-- name: ImportNameTaken :one
SELECT hagane_import_name_taken(sqlc.arg(org_id)::uuid, sqlc.arg(name)::text)::boolean AS taken;

-- name: ImportMakeRepo :one
SELECT coalesce(hagane_import_make_repo(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(now)::timestamptz),
  '00000000-0000-0000-0000-000000000000')::uuid AS repo_id;

-- name: ImportMade :one
SELECT hagane_import_made(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(gitdb_id)::bigint)::boolean AS held;

-- name: ImportCredential :one
SELECT hagane_import_credential(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(was)::text, sqlc.arg(name)::text)::boolean AS held;

-- name: ImportPhase :one
SELECT hagane_import_phase(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(phase)::text, sqlc.arg(generation)::bigint, sqlc.arg(branch)::text,
  sqlc.arg(report)::jsonb, sqlc.arg(now)::timestamptz)::boolean AS held;

-- name: ImportArrived :one
SELECT hagane_import_arrived(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(report)::jsonb, sqlc.arg(now)::timestamptz)::boolean AS held;

-- name: ImportRelease :exec
SELECT hagane_import_release(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(err)::text, sqlc.narg(again_at)::timestamptz,
  sqlc.arg(counts)::boolean, sqlc.arg(now)::timestamptz);

-- name: ImportConnectionDue :many
SELECT c.id::uuid AS id, c.kind::text AS kind, c.host::text AS host, c.auth::text AS auth, c.app_id::bigint AS app_id, c.secret::text AS secret
FROM hagane_import_connection_due(sqlc.arg(now)::timestamptz) AS c;

-- Issues, under the lease (00113). Rows are JSON, as the functions say.

-- name: ImportProgress :many
SELECT p.cursor_::text AS cursor, p.seen::int AS seen, p.seen_pulls::int AS seen_pulls, p.issues::int AS issues, p.pulls::int AS pulls,
  p.comments_source::int AS comments_source, p.comments::int AS comments, p.reviews_source::int AS reviews_source, p.reviews::int AS reviews,
  p.lines_source::int AS lines_source, p.lines::int AS lines, p.reactions_source::int AS reactions_source, p.reactions::int AS reactions
FROM hagane_import_progress(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid) p;

-- name: ImportLastNumber :one
SELECT hagane_import_last_number(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(n)::bigint)::boolean AS held;

-- name: ImportLabels :one
SELECT hagane_import_labels(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(rows)::jsonb, sqlc.arg(now)::timestamptz)::int AS n;

-- name: ImportMilestones :one
SELECT hagane_import_milestones(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(rows)::jsonb, sqlc.arg(now)::timestamptz)::int AS n;

-- name: ImportIssues :one
SELECT hagane_import_issues(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(rows)::jsonb, sqlc.arg(cursor)::text, sqlc.arg(now)::timestamptz)::boolean AS held;

-- name: ImportUnseen :many
SELECT u.source_id::text AS source_id, u.number::bigint AS number FROM hagane_import_unseen(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid) u;

-- name: ImportGone :one
SELECT hagane_import_gone(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(source_id)::text, sqlc.arg(now)::timestamptz)::boolean AS held;

-- name: ImportComments :one
SELECT hagane_import_comments(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(rows)::jsonb, sqlc.arg(cursor)::text, sqlc.arg(now)::timestamptz)::boolean AS held;

-- name: ImportUneven :many
SELECT u.number::bigint AS number FROM hagane_import_uneven(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(lim)::int) u;

-- name: ImportEven :one
SELECT hagane_import_even(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(number)::bigint, sqlc.arg(ids)::text[], sqlc.arg(now)::timestamptz)::boolean AS held;

-- name: ImportReacted :many
SELECT r.key::text AS key, r.node::text AS node FROM hagane_import_reacted(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(after)::text, sqlc.arg(lim)::int) r;

-- name: ImportReactions :one
SELECT hagane_import_reactions(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(rows)::jsonb, sqlc.arg(cursor)::text, sqlc.arg(now)::timestamptz)::boolean AS held;

-- name: ImportUnlinked :many
SELECT u.key::text AS key, u.number::bigint AS number, u.body::text AS body FROM hagane_import_unlinked(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(lim)::int) u;

-- name: ImportNumbers :one
SELECT hagane_import_numbers(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(numbers)::bigint[])::bigint[] AS here;

-- name: ImportLink :one
SELECT hagane_import_link(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(rows)::jsonb, sqlc.arg(now)::timestamptz)::boolean AS held;

-- Pull requests, and timelines (00118).

-- name: ImportNodes :many
SELECT n.key::text AS key, n.number::bigint AS number, n.node::text AS node
FROM hagane_import_nodes(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(only_pulls)::boolean, sqlc.arg(after)::bigint, sqlc.arg(lim)::int) n;

-- name: ImportPulls :one
SELECT hagane_import_pulls(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(rows)::jsonb, sqlc.arg(cursor)::text, sqlc.arg(now)::timestamptz)::boolean AS held;

-- name: ImportEvents :one
SELECT hagane_import_events(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(rows)::jsonb, sqlc.arg(cursor)::text, sqlc.arg(now)::timestamptz)::boolean AS held;

-- name: ImportOpenPulls :one
SELECT hagane_import_open_pulls(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid)::bigint[] AS numbers;

-- GitLab's old numbers, and the ones here (00131).

-- name: ImportNumber :one
SELECT hagane_import_number(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(rows)::jsonb, sqlc.arg(done)::boolean)::boolean AS held;

-- name: ImportUnnumbered :one
SELECT hagane_import_unnumbered(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid)::boolean AS waits;

-- name: ImportLookup :many
SELECT l.ord::bigint AS ord, l.own::boolean AS own, l.name::text AS name, l.number::bigint AS number
FROM hagane_import_lookup(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(sources)::text[], sqlc.arg(merges)::boolean[], sqlc.arg(iids)::bigint[]) l;

-- name: ImportWas :many
SELECT w.merge::boolean AS merge, w.iid::bigint AS iid, w.epic::boolean AS epic
FROM hagane_import_was(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(number)::bigint) w;

-- GitLab's epics (00203).

-- name: ImportTakesEpics :one
SELECT hagane_import_takes_epics(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid)::boolean AS takes;

-- name: ImportEpics :many
SELECT e.iid::bigint AS iid, e.number::bigint AS number FROM hagane_import_epics(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid) e;

-- name: ImportByID :many
SELECT b.source_id::text AS source_id, b.number::bigint AS number FROM hagane_import_by_id(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(ids)::text[]) b;

-- name: ImportMerges :many
SELECT m.iid::bigint AS iid, m.number::bigint AS number
FROM hagane_import_merges(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(after)::bigint, sqlc.arg(lim)::int) m;

-- name: ImportWithheld :one
SELECT hagane_import_withheld(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(number)::bigint, sqlc.arg(n)::int)::bigint AS total;

-- name: ImportedFrom :many
SELECT f.host::text AS host, f.source::text AS source, f.finished_at::timestamptz AS finished_at FROM hagane_imported_from(sqlc.arg(repo_id)::uuid) f;

-- name: ImportedNumbers :many
SELECT n.iid::bigint AS iid, n.number::bigint AS number FROM hagane_imported_numbers(sqlc.arg(repo_id)::uuid, sqlc.arg(merge)::boolean, sqlc.arg(iids)::bigint[]) n;

-- Planning: sub-issues and links, types and fields, projects (00157).

-- name: ImportStage :one
SELECT hagane_import_stage(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(rows)::jsonb)::boolean AS held;

-- name: ImportKinds :one
SELECT hagane_import_kinds(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(fields)::jsonb, sqlc.arg(now)::timestamptz)::boolean AS held;

-- name: ImportValues :one
SELECT hagane_import_values(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(after)::bigint, sqlc.arg(lim)::int, sqlc.arg(now)::timestamptz)::bigint AS last;

-- name: ImportRelated :many
SELECT r.number::bigint AS number, r.children::boolean AS children, r.blockers::boolean AS blockers
FROM hagane_import_related(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(after)::bigint, sqlc.arg(lim)::int) r;

-- name: ImportRelations :one
SELECT hagane_import_relations(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(rows)::jsonb, sqlc.arg(cursor)::text, sqlc.arg(now)::timestamptz)::boolean AS held;

-- name: ImportResolve :one
SELECT hagane_import_resolve(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(now)::timestamptz)::int AS resolved;

-- name: ImportProject :one
SELECT hagane_import_project(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(project)::jsonb, sqlc.arg(now)::timestamptz)::jsonb AS made;

-- name: ImportProjectLink :one
-- The source links the project to the repo: so does Hagane, within one owner,
-- when the import's starter may (00173): lost, ok or no_permission.
SELECT hagane_import_project_link(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(project_id)::uuid, sqlc.arg(now)::timestamptz)::text AS outcome;

-- name: ImportProjectItems :one
SELECT hagane_import_project_items(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(project_id)::uuid, sqlc.arg(made)::boolean,
  sqlc.arg(rows)::jsonb, sqlc.arg(now)::timestamptz)::jsonb AS counts;

-- name: ImportProjectDone :one
SELECT hagane_import_project_done(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(project_id)::uuid, sqlc.arg(since)::timestamptz,
  sqlc.arg(key)::text, sqlc.arg(counts)::jsonb, sqlc.arg(now)::timestamptz)::boolean AS held;

-- name: ImportTallied :one
SELECT hagane_import_tallied(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid)::jsonb AS tally;

-- name: ImportTally :one
SELECT hagane_import_tally(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(key)::text, sqlc.arg(counts)::jsonb, sqlc.arg(now)::timestamptz)::boolean AS held;

-- GitHub's security advisories (00204).

-- name: ImportSpare :many
SELECT s.source_id::text AS source_id, s.number::bigint AS number FROM hagane_import_spare(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(ids)::text[]) s;

-- name: ImportAdvisory :one
SELECT hagane_import_advisory(sqlc.arg(id)::uuid, sqlc.arg(lease)::uuid, sqlc.arg(number)::bigint)::text AS source_id;
