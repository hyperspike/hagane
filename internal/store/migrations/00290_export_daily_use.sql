-- +goose Up
-- Org export, E5 (docs/design/org-export.md): the everyday tables
-- (docs/design/everyday.md, D4–D11) in the export and back in an import.
-- The org's labels, cadences and autolinks are files of the org's; a repo
-- gains its pins, edit history, transfers' forwards, time tracking,
-- mirrors (without their credentials), autolinks, its wiki's bundle, and
-- its releases' download counts. Saved replies, follows and release
-- notifications are a person's, and stay out, as watch settings do.

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_repo(rid uuid) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN (SELECT jsonb_build_object('name', r.name, 'description', r.description, 'visibility', r.visibility,
    'default_branch', r.default_branch, 'object_format', r.object_format, 'archived', r.archived, 'template', r.is_template,
    'topics', to_jsonb(r.topics), 'properties', r.properties, 'created_at', r.created_at,
    'fork_of', (SELECT o.login || '/' || f.name FROM repos f JOIN orgs o ON o.id = f.org_id WHERE f.id = r.fork_of),
    'wiki_enabled', r.wiki_enabled,
    'last_number', coalesce((SELECT n.last FROM issue_numbers n WHERE n.repo_id = r.id), 0),
    'grants', coalesce((SELECT jsonb_agg(jsonb_build_object('login', p.login, 'role', rl.name) ORDER BY lower(p.login))
      FROM repo_grants g JOIN principals p ON p.id = g.principal_id JOIN roles rl ON rl.id = g.role_id
      WHERE g.repo_id = r.id AND p.purged_at IS NULL), '[]'))
  FROM repos r WHERE r.id = rid);
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_labels(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_build_object('name', l.name, 'color', l.color, 'description', l.description, 'exclusive', l.exclusive,
    'archived_at', l.archived_at, 'org_label', l.org_label_id IS NOT NULL, 'created_at', l.created_at)
  FROM labels l WHERE l.repo_id = rid ORDER BY l.created_at, l.name;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_releases(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('tag', r.tag, 'target', r.target, 'title', r.title, 'body', r.body,
    'draft', r.draft, 'prerelease', r.prerelease, 'latest', r.latest, 'commit_sha', nullif(r.commit_sha, ''),
    'author', hagane_export_who(r.author_id), 'created_at', r.created_at, 'updated_at', r.updated_at, 'published_at', r.published_at,
    'downloads', (SELECT jsonb_agg(jsonb_build_object('what', d.what, 'archive', d.archive, 'day', d.day, 'count', d.count)
      ORDER BY d.archive, d.what, d.day) FROM release_downloads d WHERE d.release_id = r.id)))
  FROM releases r WHERE r.repo_id = rid ORDER BY r.created_at, r.tag;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_projects(oid uuid) RETURNS TABLE (id uuid, number bigint, j jsonb)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT p.id, p.number, jsonb_strip_nulls(jsonb_build_object('number', p.number, 'title', p.title,
    'short_description', p.short_description, 'public', p.public, 'base_role', p.base_role, 'closed_at', p.closed_at,
    'creator', hagane_export_who(p.creator_id), 'created_at', p.created_at, 'updated_at', p.updated_at,
    'repos', (SELECT jsonb_agg(r.name ORDER BY lower(r.name)) FROM project_repos x JOIN repos r ON r.id = x.repo_id
      WHERE x.project_id = p.id AND r.deleted_at IS NULL),
    'collaborators', (SELECT jsonb_agg(jsonb_build_object('login', hagane_export_who(c.principal_id), 'role', c.role) ORDER BY 1)
      FROM project_collaborators c WHERE c.project_id = p.id),
    'teams', (SELECT jsonb_agg(jsonb_build_object('team', t.slug, 'role', x.role) ORDER BY t.slug)
      FROM project_teams x JOIN teams t ON t.id = x.team_id WHERE x.project_id = p.id),
    'fields', (SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object('id', f.id, 'name', f.name, 'kind', f.kind, 'options', f.options,
        'iteration', f.iteration, 'cadence', f.cadence_id, 'position', f.position)) ORDER BY f.position, f.name) FROM project_fields f WHERE f.project_id = p.id),
    'workflows', (SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object('kind', w.kind, 'enabled', w.enabled, 'field', w.field_id,
        'option', w.option_id, 'options', to_jsonb(w.option_ids), 'repo', (SELECT r.name FROM repos r WHERE r.id = w.repo_id),
        'filter', nullif(w.filter, ''), 'terms', w.terms)) ORDER BY w.kind) FROM project_workflows w WHERE w.project_id = p.id)))
  FROM projects p WHERE p.org_id = oid ORDER BY p.number;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_webhooks(oid uuid, rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('url', CASE WHEN w.format <> 'slack' THEN w.url END, 'events', to_jsonb(w.events), 'active', w.active,
    'format', w.format, 'confidential', w.confidential, 'has_secret', w.secret <> '',
    'created_by', hagane_export_who(w.created_by), 'created_at', w.created_at, 'updated_at', w.updated_at))
  FROM webhooks w WHERE CASE WHEN rid IS NULL THEN w.org_id = oid AND w.repo_id IS NULL ELSE w.repo_id = rid END ORDER BY w.created_at, w.url;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_org_import_labels(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  -- The new repo was given the org's labels as it was made (00249): the
  -- export's own copies take their place, as they were.
  DELETE FROM labels l WHERE l.repo_id = rid AND l.org_label_id IS NOT NULL
    AND lower(l.name) IN (SELECT lower(x->>'name') FROM jsonb_array_elements(hagane_org_import_arr(recs)) x);
  INSERT INTO labels (repo_id, name, color, description, exclusive, archived_at, created_at, updated_at, org_label_id)
  SELECT rid, x->>'name', x->>'color', coalesce(x->>'description', ''), coalesce((x->>'exclusive')::boolean, false),
    (x->>'archived_at')::timestamptz, (x->>'created_at')::timestamptz, (x->>'created_at')::timestamptz,
    CASE WHEN coalesce((x->>'org_label')::boolean, false) THEN
      (SELECT o.id FROM org_labels o JOIN org_imports i ON i.org_id = o.org_id WHERE i.id = iid AND lower(o.name) = lower(x->>'name')) END
  FROM jsonb_array_elements(hagane_org_import_arr(recs)) x ON CONFLICT DO NOTHING;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_org_import_releases(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x jsonb; rl uuid;
BEGIN
  PERFORM hagane_worker_only();
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v LOOP
    INSERT INTO releases (repo_id, tag, target, title, body, draft, prerelease, latest, commit_sha, author_id, created_at, updated_at, published_at)
    VALUES (rid, x->>'tag', coalesce(x->>'target', ''), coalesce(x->>'title', ''), coalesce(x->>'body', ''), coalesce((x->>'draft')::boolean, false),
      coalesce((x->>'prerelease')::boolean, false), coalesce((x->>'latest')::boolean, false), x->>'commit_sha',
      hagane_org_import_must(iid, x->>'author'), (x->>'created_at')::timestamptz, (x->>'updated_at')::timestamptz, (x->>'published_at')::timestamptz)
    RETURNING id INTO rl;
    -- Its download counts (00251), by day.
    INSERT INTO release_downloads (release_id, what, archive, day, count)
    SELECT rl, d->>'what', coalesce((d->>'archive')::boolean, false), (d->>'day')::date, (d->>'count')::bigint
    FROM jsonb_array_elements(hagane_org_import_arr(x->'downloads')) d ON CONFLICT DO NOTHING;
  END LOOP;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_org_import_webhooks(iid uuid, rid uuid, recs jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; x jsonb; had boolean; n bigint := 0; slack bigint := 0;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO i FROM org_imports WHERE id = iid;
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v LOOP
    -- A Slack hook's URL is its secret (00259): it isn't in the export.
    IF x->>'format' = 'slack' OR x->>'url' IS NULL THEN
      slack := slack + 1;
      CONTINUE;
    END IF;
    had := coalesce((x->>'has_secret')::boolean, false);
    INSERT INTO webhooks (enterprise_id, org_id, repo_id, url, secret, events, active, format, confidential, created_by, created_at, updated_at)
    VALUES (i.enterprise_id, CASE WHEN rid IS NULL THEN i.org_id END, rid, x->>'url', 'hgs1:', hagane_org_import_texts(x->'events'),
      coalesce((x->>'active')::boolean, true) AND NOT had, coalesce(x->>'format', 'hagane'), coalesce((x->>'confidential')::boolean, false),
      hagane_org_import_who(iid, x->>'created_by'), (x->>'created_at')::timestamptz, (x->>'updated_at')::timestamptz);
    IF had THEN n := n + 1; END IF;
  END LOOP;
  RETURN hagane_org_import_left('webhooks', n, 'a webhook''s secret never leaves Hagane: it came over inactive; give it a new secret, then turn it on')
    || hagane_org_import_left('slack_webhooks', slack, 'a Slack webhook''s URL is its secret and never leaves Hagane; add the webhook again');
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_org_import_project(iid uuid, j jsonb) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; pid uuid; f jsonb; c jsonb; at_ timestamptz := (j->>'created_at')::timestamptz; p uuid;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO i FROM org_imports WHERE id = iid;
  pid := hagane_org_import_new(iid, 'project', j->>'number');
  INSERT INTO projects (id, org_id, number, title, short_description, public, base_role, closed_at, creator_id, created_at, updated_at)
  VALUES (pid, i.org_id, (j->>'number')::bigint, j->>'title', coalesce(j->>'short_description', ''), coalesce((j->>'public')::boolean, false),
    coalesce(j->>'base_role', 'read'), (j->>'closed_at')::timestamptz, hagane_org_import_who(iid, j->>'creator'), at_,
    (j->>'updated_at')::timestamptz);
  -- Its number as it was, which the insert's trigger gave the next of.
  UPDATE projects SET number = (j->>'number')::bigint WHERE id = pid;
  UPDATE project_numbers SET last = greatest(last, (j->>'number')::bigint) WHERE org_id = i.org_id;
  -- What a new project starts with, in place of the export's.
  DELETE FROM project_views WHERE project_id = pid;
  DELETE FROM project_workflows WHERE project_id = pid;
  DELETE FROM project_collaborators WHERE project_id = pid;
  DELETE FROM project_fields WHERE project_id = pid;
  FOR f IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(j->'fields')) v LOOP
    -- A field that follows one of the org's cadences (00257) keeps its
    -- iterations' ids as the cadence's new id derives them
    -- (hagane_org_import_cadences); another's are given new ones.
    INSERT INTO project_fields (id, project_id, name, kind, options, iteration, position, created_at, updated_at, cadence_id)
    VALUES (hagane_org_import_new(iid, 'project_field', f->>'id'), pid, f->>'name', f->>'kind',
      coalesce(hagane_org_import_fresh(iid, 'project_option', hagane_org_import_arr(f->'options')), '[]'),
      CASE WHEN hagane_org_import_id(iid, 'cadence', f->>'cadence') IS NOT NULL
        THEN hagane_org_import_map(iid, ARRAY['cadence', 'project_option'], f->'iteration')
        ELSE hagane_org_import_fresh(iid, 'project_option', f->'iteration') END,
      coalesce((f->>'position')::int, 0), at_, at_, hagane_org_import_id(iid, 'cadence', f->>'cadence'));
  END LOOP;
  FOR c IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(j->'collaborators')) v LOOP
    p := hagane_org_import_who(iid, c->>'login');
    IF p IS NOT NULL THEN
      INSERT INTO project_collaborators (project_id, principal_id, role, created_at) VALUES (pid, p, c->>'role', at_) ON CONFLICT DO NOTHING;
    END IF;
  END LOOP;
  INSERT INTO project_teams (project_id, team_id, role, created_at)
  SELECT pid, t.id, x->>'role', at_ FROM jsonb_array_elements(hagane_org_import_arr(j->'teams')) x
  JOIN teams t ON t.org_id = i.org_id AND t.slug = x->>'team' AND t.deleted_at IS NULL ON CONFLICT DO NOTHING;
  INSERT INTO project_repos (project_id, repo_id, linked_at)
  SELECT pid, r.repo_id, at_ FROM jsonb_array_elements_text(hagane_org_import_arr(j->'repos')) n
  JOIN org_import_repos r ON r.import_id = iid AND r.name = n ON CONFLICT DO NOTHING;
  RETURN pid;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_org_import_finish(iid uuid, held uuid, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; w org_import_pending; l jsonb; r jsonb; src text; t uuid; rid uuid; rl uuid; a record; lost bigint := 0;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO i FROM org_imports WHERE id = iid AND lease = held AND state = 'running' FOR UPDATE;
  IF NOT FOUND THEN RETURN false; END IF;
  src := i.manifest->>'org';
  -- An issue named as <org>/<repo>#<n>: the export's own org is this one.
  FOR w IN SELECT * FROM org_import_pending WHERE import_id = iid ORDER BY seq LOOP
    IF w.kind = 'links' THEN
      FOR l IN SELECT v FROM jsonb_array_elements(w.j->'links') v LOOP
        t := hagane_org_import_target(iid, src, l->>'repo', (l->>'number')::bigint);
        CONTINUE WHEN t IS NULL;
        INSERT INTO issue_links (source_id, target_id, kind, created_at, created_by)
        VALUES ((w.j->>'issue')::uuid, t, l->>'kind', (l->>'at')::timestamptz, hagane_org_import_who(iid, l->>'by')) ON CONFLICT DO NOTHING;
      END LOOP;
    ELSIF w.kind = 'refs' THEN
      t := hagane_org_import_target(iid, src, split_part(w.j->>'target', '#', 1), split_part(w.j->>'target', '#', 2)::bigint);
      CONTINUE WHEN t IS NULL OR w.j->>'source' IS NULL;
      INSERT INTO issue_refs (source_issue, source_comment, source_review, source_line, target_issue, actor_id, import_actor_id, closes, at)
      VALUES ((w.j->>'source')::uuid, (w.j->>'comment')::uuid, (w.j->>'review')::uuid, (w.j->>'review_comment')::uuid, t,
        hagane_org_import_who(iid, w.j->>'actor'), hagane_org_import_was(iid, w.j->>'actor', w.j->'actor_was'),
        coalesce((w.j->>'closes')::boolean, false), (w.j->>'at')::timestamptz);
    ELSIF w.kind = 'team_repos' THEN
      FOR r IN SELECT v FROM jsonb_array_elements(w.j->'repos') v LOOP
        SELECT x.repo_id INTO rid FROM org_import_repos x WHERE x.import_id = iid AND x.name = r->>'repo';
        rl := hagane_org_import_role(iid, 'repo', r->>'role');
        CONTINUE WHEN rid IS NULL OR rl IS NULL;
        INSERT INTO team_repo_grants (team_id, repo_id, role_id)
        SELECT tm.id, rid, rl FROM teams tm WHERE tm.org_id = i.org_id AND tm.slug = w.j->>'slug' AND tm.deleted_at IS NULL ON CONFLICT DO NOTHING;
      END LOOP;
    ELSIF w.kind = 'forwards' THEN
      -- Where an issue was transferred to (00250): as a link's target,
      -- in the import or, for an export of this enterprise's, its own.
      t := hagane_org_import_target(iid, src, split_part(w.j->>'issue', '#', 1), nullif(split_part(w.j->>'issue', '#', 2), '')::bigint);
      IF t IS NULL THEN
        lost := lost + 1;
        CONTINUE;
      END IF;
      INSERT INTO issue_forwards (repo_id, number, issue_id, at)
      VALUES ((w.j->>'repo_id')::uuid, (w.j->>'number')::bigint, t, (w.j->>'at')::timestamptz) ON CONFLICT DO NOTHING;
    END IF;
  END LOOP;
  DELETE FROM org_import_pending WHERE import_id = iid;
  IF lost > 0 THEN
    UPDATE org_imports SET left_out = left_out || jsonb_build_object('forwards', jsonb_build_object('count', lost,
      'why', 'the issue it was transferred to isn''t in the export, or is another org''s that this import doesn''t reach'))
    WHERE id = iid;
  END IF;
  -- Rewriting a body below isn't an edit: no version of it is kept (00247).
  PERFORM set_config('hagane.import_rewrite', 'on', true);
  -- Attachments are linked from text by id, which is new here.
  FOR a IN SELECT old, new FROM org_import_ids WHERE import_id = iid AND kind = 'attachment' LOOP
    UPDATE issues SET body = replace(body, '/attachments/' || a.old, '/attachments/' || a.new)
    WHERE repo_id IN (SELECT repo_id FROM org_import_repos WHERE import_id = iid) AND strpos(body, a.old) > 0;
    UPDATE issue_comments SET body = replace(body, '/attachments/' || a.old, '/attachments/' || a.new)
    WHERE repo_id IN (SELECT repo_id FROM org_import_repos WHERE import_id = iid) AND strpos(body, a.old) > 0;
    UPDATE pull_reviews SET body = replace(body, '/attachments/' || a.old, '/attachments/' || a.new)
    WHERE repo_id IN (SELECT repo_id FROM org_import_repos WHERE import_id = iid) AND strpos(body, a.old) > 0;
    UPDATE pull_review_comments SET body = replace(body, '/attachments/' || a.old, '/attachments/' || a.new)
    WHERE repo_id IN (SELECT repo_id FROM org_import_repos WHERE import_id = iid) AND strpos(body, a.old) > 0;
    UPDATE issue_edits SET body = replace(body, '/attachments/' || a.old, '/attachments/' || a.new)
    WHERE repo_id IN (SELECT repo_id FROM org_import_repos WHERE import_id = iid) AND strpos(body, a.old) > 0;
    UPDATE chat_messages SET body = replace(body, '/attachments/' || a.old, '/attachments/' || a.new)
    WHERE conversation_id IN (SELECT new FROM org_import_ids WHERE import_id = iid AND kind = 'conversation') AND strpos(body, a.old) > 0;
    UPDATE chat_message_edits e SET body = replace(e.body, '/attachments/' || a.old, '/attachments/' || a.new)
    FROM org_import_ids m WHERE m.import_id = iid AND m.kind = 'message' AND e.message_id = m.new AND strpos(e.body, a.old) > 0;
  END LOOP;
  PERFORM set_config('hagane.import_rewrite', '', true);
  -- A message's text changed tells no one.
  DELETE FROM chat_notify_queue WHERE message_id IN (SELECT new FROM org_import_ids WHERE import_id = iid AND kind = 'message');
  UPDATE repos p SET importing = false, import_generation = x.generation, updated_at = now_at, version = p.version + 1
  FROM org_import_repos x WHERE x.import_id = iid AND p.id = x.repo_id AND p.importing;
  UPDATE org_imports SET state = 'finished', finished_at = now_at, lease = NULL, leased_until = NULL, error = '' WHERE id = iid;
  RETURN true;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_gitdb_importing(grid bigint) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM repos WHERE (gitdb_id = grid OR wiki_gitdb_id = grid) AND importing AND deleted_at IS NULL)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_issue_body_edited() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  -- An org import's rewriting of its own links (hagane_org_import_finish).
  IF NEW.body IS NOT DISTINCT FROM OLD.body OR current_setting('hagane.import_rewrite', true) = 'on' THEN
    RETURN NEW;
  END IF;
  IF TG_TABLE_NAME = 'issues' THEN
    INSERT INTO issue_edits (repo_id, issue_id, body, edited_by, at)
    VALUES (OLD.repo_id, OLD.id, OLD.body, hagane_current_principal(), now());
  ELSE
    INSERT INTO issue_edits (repo_id, issue_id, comment_id, body, edited_by, at)
    VALUES (OLD.repo_id, OLD.issue_id, OLD.id, OLD.body, hagane_current_principal(), now());
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin

-- --- Readers ---

-- The org's labels (00249), which each repo holds a copy of.
CREATE FUNCTION hagane_export_org_labels(oid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_build_object('name', l.name, 'color', l.color, 'description', l.description, 'exclusive', l.exclusive,
    'created_at', l.created_at, 'updated_at', l.updated_at)
  FROM org_labels l WHERE l.org_id = oid ORDER BY l.created_at, lower(l.name);
END $$;

-- The org's iteration cadences (00257).
CREATE FUNCTION hagane_export_cadences(oid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_build_object('id', c.id, 'title', c.title, 'start_date', c.start_date, 'weeks', c.weeks, 'ahead', c.ahead,
    'created_at', c.created_at, 'updated_at', c.updated_at)
  FROM org_cadences c WHERE c.org_id = oid ORDER BY c.created_at, c.title;
END $$;

-- Autolinks (00259): the org's (rid NULL) or a repo's.
CREATE FUNCTION hagane_export_autolinks(oid uuid, rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('key_prefix', a.key_prefix, 'url_template', a.url_template,
    'alphanumeric', a.alphanumeric, 'created_by', hagane_export_who(a.created_by), 'created_at', a.created_at))
  FROM autolinks a WHERE CASE WHEN rid IS NULL THEN a.org_id = oid ELSE a.repo_id = rid END ORDER BY lower(a.key_prefix);
END $$;

-- The edit history of issues' and comments' bodies (00247), of the issues
-- and comments the export has.
CREATE FUNCTION hagane_export_edits(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('issue', i.number, 'comment', e.comment_id, 'body', e.body,
    'edited_by', hagane_export_who(e.edited_by), 'at', e.at, 'deleted_at', e.deleted_at, 'deleted_by', hagane_export_who(e.deleted_by)))
  FROM issue_edits e JOIN issues i ON i.id = e.issue_id LEFT JOIN issue_comments c ON c.id = e.comment_id
  WHERE e.repo_id = rid AND i.repo_id = rid AND i.deleted_at IS NULL AND (e.comment_id IS NULL OR c.deleted_at IS NULL)
  ORDER BY i.number, c.pos NULLS FIRST, e.at, e.body;
END $$;

-- Issues pinned to the top of the repo's list (00247), in order.
CREATE FUNCTION hagane_export_pins(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('issue', i.number, 'position', p.position,
    'pinned_by', hagane_export_who(p.pinned_by), 'at', p.at))
  FROM issue_pins p JOIN issues i ON i.id = p.issue_id WHERE p.repo_id = rid AND i.deleted_at IS NULL ORDER BY p.position;
END $$;

-- Where the repo's issues were transferred to (00250): each old number,
-- and the issue it leads to now, as <org>/<repo>#<n>.
CREATE FUNCTION hagane_export_forwards(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_build_object('number', f.number, 'issue', o.login || '/' || r.name || '#' || i.number, 'at', f.at)
  FROM issue_forwards f JOIN issues i ON i.id = f.issue_id JOIN repos r ON r.id = i.repo_id JOIN orgs o ON o.id = r.org_id
  WHERE f.repo_id = rid AND i.deleted_at IS NULL AND r.deleted_at IS NULL ORDER BY f.number;
END $$;

-- Issues' estimates (00258).
CREATE FUNCTION hagane_export_estimates(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('issue', i.number, 'minutes', e.minutes, 'set_by', hagane_export_who(e.set_by), 'at', e.at))
  FROM issue_estimates e JOIN issues i ON i.id = e.issue_id WHERE e.repo_id = rid AND i.repo_id = rid AND i.deleted_at IS NULL ORDER BY i.number;
END $$;

-- Time spent (00258), in the order it was recorded.
CREATE FUNCTION hagane_export_time_entries(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('issue', i.number, 'by', hagane_export_who(e.principal_id), 'minutes', e.minutes,
    'spent_on', e.spent_on, 'note', nullif(e.note, ''), 'comment', CASE WHEN c.deleted_at IS NULL THEN c.id END, 'created_at', e.created_at))
  FROM issue_time_entries e JOIN issues i ON i.id = e.issue_id LEFT JOIN issue_comments c ON c.id = e.comment_id
  WHERE e.repo_id = rid AND i.repo_id = rid AND i.deleted_at IS NULL ORDER BY e.seq;
END $$;

-- Mirrors (00255), without their secret: whether there is one.
CREATE FUNCTION hagane_export_mirrors(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('direction', m.direction, 'url', m.url, 'username', nullif(m.username, ''),
    'has_secret', m.secret <> '', 'known_hosts', to_jsonb(m.known_hosts), 'every_seconds', extract(epoch FROM m.every)::bigint,
    'prune', m.prune, 'enabled', m.enabled, 'created_by', hagane_export_who(m.created_by), 'created_at', m.created_at))
  FROM repo_mirrors m WHERE m.repo_id = rid ORDER BY m.direction, m.created_at, m.url;
END $$;

-- The repo's wiki in gitdb (00253), or NULL: its bundle is the export's.
CREATE FUNCTION hagane_export_wiki(rid uuid) RETURNS bigint
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN (SELECT r.wiki_gitdb_id FROM repos r WHERE r.id = rid);
END $$;

-- What an org has that its export leaves out, and why, as an import's
-- left_out: integrations bound to another service's credentials (00260,
-- 00261). A Slack workspace installs into one org only, so it can't be in
-- two; neither is any use without its secret.
CREATE FUNCTION hagane_export_left_out(oid uuid) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN hagane_org_import_left('slack_workspaces', (SELECT count(*) FROM slack_workspaces w WHERE w.org_id = oid),
      'a Slack workspace is installed for one org, with its bot''s token, which never leaves Hagane: connect Slack again in the new org')
    || hagane_org_import_left('jira_connections', (SELECT count(*) FROM jira_connections c WHERE c.org_id = oid),
      'a Jira connection holds its OAuth secret, which never leaves Hagane: connect Jira again in the new org');
END $$;

-- --- Writers ---

CREATE FUNCTION hagane_org_import_org_labels(iid uuid, recs jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  -- Before any repo: each repo made after takes its copies (00249).
  INSERT INTO org_labels (org_id, name, color, description, exclusive, created_at, updated_at)
  SELECT i.org_id, x->>'name', x->>'color', coalesce(x->>'description', ''), coalesce((x->>'exclusive')::boolean, false),
    (x->>'created_at')::timestamptz, coalesce((x->>'updated_at')::timestamptz, (x->>'created_at')::timestamptz)
  FROM org_imports i, jsonb_array_elements(hagane_org_import_arr(recs)) x WHERE i.id = iid
  ON CONFLICT DO NOTHING;
  RETURN '{}';
END $$;

-- Cadences, each with a new id. Their iterations' ids derive from it
-- (hagane_cadence_iteration_id), so each old one is recorded as the new
-- one, as a project's options are, for the projects' fields, values and
-- views to name: through as many as the cadence has made by now.
CREATE FUNCTION hagane_org_import_cadences(iid uuid, recs jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; x jsonb; cid uuid; was uuid; upto int;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO i FROM org_imports WHERE id = iid;
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v LOOP
    was := (x->>'id')::uuid;
    cid := hagane_org_import_new(iid, 'cadence', x->>'id');
    INSERT INTO org_cadences (id, org_id, title, start_date, weeks, ahead, created_at, updated_at)
    VALUES (cid, i.org_id, x->>'title', (x->>'start_date')::date, (x->>'weeks')::int, coalesce((x->>'ahead')::int, 3),
      (x->>'created_at')::timestamptz, coalesce((x->>'updated_at')::timestamptz, (x->>'created_at')::timestamptz));
    upto := greatest(0, (current_date - (x->>'start_date')::date) / ((x->>'weeks')::int * 7)) + 1 + coalesce((x->>'ahead')::int, 3) + 12;
    INSERT INTO org_import_ids (import_id, kind, old, new)
    SELECT iid, 'project_option', hagane_cadence_iteration_id(was, n)::text, hagane_cadence_iteration_id(cid, n)
    FROM generate_series(1, upto) n
    ON CONFLICT (import_id, kind, old) DO UPDATE SET new = excluded.new;
  END LOOP;
  RETURN '{}';
END $$;

CREATE FUNCTION hagane_org_import_autolinks(iid uuid, rid uuid, recs jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO autolinks (org_id, repo_id, key_prefix, url_template, alphanumeric, created_by, created_at)
  SELECT CASE WHEN rid IS NULL THEN i.org_id END, rid, x->>'key_prefix', x->>'url_template', coalesce((x->>'alphanumeric')::boolean, true),
    hagane_org_import_who(iid, x->>'created_by'), (x->>'created_at')::timestamptz
  FROM org_imports i, jsonb_array_elements(hagane_org_import_arr(recs)) x WHERE i.id = iid
  ON CONFLICT DO NOTHING;
  RETURN '{}';
END $$;

-- Edit history, in order, of the import's own issues and comments.
CREATE FUNCTION hagane_org_import_edits(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO issue_edits (repo_id, issue_id, comment_id, body, edited_by, at, deleted_at, deleted_by)
  SELECT rid, s, c, CASE WHEN x ? 'deleted_at' THEN NULL ELSE coalesce(x->>'body', '') END, hagane_org_import_who(iid, x->>'edited_by'),
    (x->>'at')::timestamptz, (x->>'deleted_at')::timestamptz, hagane_org_import_who(iid, x->>'deleted_by')
  FROM jsonb_array_elements(hagane_org_import_arr(recs)) WITH ORDINALITY AS t(x, o),
    hagane_org_import_issue(rid, (x->>'issue')::bigint) s, hagane_org_import_id(iid, 'comment', x->>'comment') c
  WHERE s IS NOT NULL AND (x->>'comment' IS NULL OR c IS NOT NULL) ORDER BY o;
END $$;

-- Pins: of an issue a pin may be on (00247), as the repo's list showed.
CREATE FUNCTION hagane_org_import_pins(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO issue_pins (issue_id, repo_id, position, pinned_by, at)
  SELECT s.id, rid, (x->>'position')::smallint, hagane_org_import_who(iid, x->>'pinned_by'), (x->>'at')::timestamptz
  FROM jsonb_array_elements(hagane_org_import_arr(recs)) x
  JOIN issues s ON s.repo_id = rid AND s.number = (x->>'issue')::bigint AND s.kind = 'issue' AND NOT s.confidential AND s.deleted_at IS NULL
  -- (repo_id, position) is deferrable, so no ON CONFLICT: a pin once.
  WHERE NOT EXISTS (SELECT 1 FROM issue_pins q WHERE q.issue_id = s.id OR (q.repo_id = rid AND q.position = (x->>'position')::smallint));
END $$;

-- Forwards wait for every repo: their issue may be in one not here yet.
CREATE FUNCTION hagane_org_import_forwards(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO org_import_pending (import_id, kind, j)
  SELECT iid, 'forwards', x || jsonb_build_object('repo_id', rid) FROM jsonb_array_elements(hagane_org_import_arr(recs)) x;
END $$;

CREATE FUNCTION hagane_org_import_estimates(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO issue_estimates (issue_id, repo_id, minutes, set_by, at)
  SELECT s, rid, (x->>'minutes')::int, hagane_org_import_who(iid, x->>'set_by'), (x->>'at')::timestamptz
  FROM jsonb_array_elements(hagane_org_import_arr(recs)) x, hagane_org_import_issue(rid, (x->>'issue')::bigint) s
  WHERE s IS NOT NULL ON CONFLICT DO NOTHING;
END $$;

-- Time spent, in the file's order, which is the order it was recorded.
CREATE FUNCTION hagane_org_import_time_entries(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x jsonb; s uuid;
BEGIN
  PERFORM hagane_worker_only();
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) WITH ORDINALITY AS t(v, o) ORDER BY o LOOP
    s := hagane_org_import_issue(rid, (x->>'issue')::bigint);
    CONTINUE WHEN s IS NULL;
    INSERT INTO issue_time_entries (issue_id, repo_id, principal_id, minutes, spent_on, note, comment_id, created_at)
    VALUES (s, rid, hagane_org_import_who(iid, x->>'by'), (x->>'minutes')::int, (x->>'spent_on')::date, coalesce(x->>'note', ''),
      hagane_org_import_id(iid, 'comment', x->>'comment'), (x->>'created_at')::timestamptz);
  END LOOP;
END $$;

-- Mirrors come in turned off, and without a secret: theirs never leaves
-- Hagane, and its seal is bound to the mirror's id (repo_mirrors/secret/).
CREATE FUNCTION hagane_org_import_mirrors(iid uuid, rid uuid, recs jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x jsonb; n bigint := 0;
BEGIN
  PERFORM hagane_worker_only();
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v LOOP
    INSERT INTO repo_mirrors (repo_id, direction, url, username, secret, known_hosts, every, prune, enabled, created_by, created_at, next_at)
    VALUES (rid, x->>'direction', x->>'url', coalesce(x->>'username', ''), '', hagane_org_import_texts(x->'known_hosts'),
      coalesce(make_interval(secs => (x->>'every_seconds')::double precision), interval '8 hours'), coalesce((x->>'prune')::boolean, true),
      false, hagane_org_import_who(iid, x->>'created_by'), (x->>'created_at')::timestamptz, now())
    ON CONFLICT DO NOTHING;
    IF coalesce((x->>'enabled')::boolean, true) OR coalesce((x->>'has_secret')::boolean, false) THEN
      n := n + 1;
    END IF;
  END LOOP;
  RETURN hagane_org_import_left('mirrors', n,
    'a mirror comes in turned off and without its credential, which never leaves Hagane: set the credential again, then turn the mirror on');
END $$;

-- The repo's wiki in gitdb, made for the import; or NULL.
CREATE FUNCTION hagane_org_import_wiki(iid uuid, rid uuid) RETURNS bigint
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN (SELECT r.wiki_gitdb_id FROM repos r JOIN org_import_repos x ON x.repo_id = r.id WHERE x.import_id = iid AND r.id = rid);
END $$;

-- The wiki gitdb made, closed until the repo opens (hagane_gitdb_importing).
CREATE FUNCTION hagane_org_import_wiki_made(iid uuid, rid uuid, gid bigint) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE repos r SET wiki_gitdb_id = gid FROM org_import_repos x
  WHERE x.import_id = iid AND x.repo_id = r.id AND r.id = rid AND r.importing AND r.wiki_gitdb_id IS NULL;
END $$;

-- The repo's settings the everyday tables added: whether its wiki is on.
CREATE FUNCTION hagane_org_import_repo_settings(iid uuid, rid uuid, j jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE repos r SET wiki_enabled = coalesce((j->>'wiki_enabled')::boolean, true) FROM org_import_repos x
  WHERE x.import_id = iid AND x.repo_id = r.id AND r.id = rid AND r.importing;
END $$;

-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_export_org_labels(uuid), hagane_export_cadences(uuid), hagane_export_autolinks(uuid, uuid),
  hagane_export_edits(uuid), hagane_export_pins(uuid), hagane_export_forwards(uuid), hagane_export_estimates(uuid),
  hagane_export_time_entries(uuid), hagane_export_mirrors(uuid), hagane_export_wiki(uuid), hagane_export_left_out(uuid),
  hagane_org_import_org_labels(uuid, jsonb), hagane_org_import_cadences(uuid, jsonb), hagane_org_import_autolinks(uuid, uuid, jsonb),
  hagane_org_import_edits(uuid, uuid, jsonb), hagane_org_import_pins(uuid, uuid, jsonb), hagane_org_import_forwards(uuid, uuid, jsonb),
  hagane_org_import_estimates(uuid, uuid, jsonb), hagane_org_import_time_entries(uuid, uuid, jsonb), hagane_org_import_mirrors(uuid, uuid, jsonb),
  hagane_org_import_wiki(uuid, uuid), hagane_org_import_wiki_made(uuid, uuid, bigint), hagane_org_import_repo_settings(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_org_labels(uuid), hagane_export_cadences(uuid), hagane_export_autolinks(uuid, uuid),
  hagane_export_edits(uuid), hagane_export_pins(uuid), hagane_export_forwards(uuid), hagane_export_estimates(uuid),
  hagane_export_time_entries(uuid), hagane_export_mirrors(uuid), hagane_export_wiki(uuid), hagane_export_left_out(uuid),
  hagane_org_import_org_labels(uuid, jsonb), hagane_org_import_cadences(uuid, jsonb), hagane_org_import_autolinks(uuid, uuid, jsonb),
  hagane_org_import_edits(uuid, uuid, jsonb), hagane_org_import_pins(uuid, uuid, jsonb), hagane_org_import_forwards(uuid, uuid, jsonb),
  hagane_org_import_estimates(uuid, uuid, jsonb), hagane_org_import_time_entries(uuid, uuid, jsonb), hagane_org_import_mirrors(uuid, uuid, jsonb),
  hagane_org_import_wiki(uuid, uuid), hagane_org_import_wiki_made(uuid, uuid, bigint), hagane_org_import_repo_settings(uuid, uuid, jsonb) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_org_import_repo_settings(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_wiki_made(uuid, uuid, bigint);
DROP FUNCTION hagane_org_import_wiki(uuid, uuid);
DROP FUNCTION hagane_org_import_mirrors(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_time_entries(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_estimates(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_forwards(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_pins(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_edits(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_autolinks(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_cadences(uuid, jsonb);
DROP FUNCTION hagane_org_import_org_labels(uuid, jsonb);
DROP FUNCTION hagane_export_left_out(uuid);
DROP FUNCTION hagane_export_wiki(uuid);
DROP FUNCTION hagane_export_mirrors(uuid);
DROP FUNCTION hagane_export_time_entries(uuid);
DROP FUNCTION hagane_export_estimates(uuid);
DROP FUNCTION hagane_export_forwards(uuid);
DROP FUNCTION hagane_export_pins(uuid);
DROP FUNCTION hagane_export_edits(uuid);
DROP FUNCTION hagane_export_autolinks(uuid, uuid);
DROP FUNCTION hagane_export_cadences(uuid);
DROP FUNCTION hagane_export_org_labels(uuid);
DELETE FROM org_import_pending WHERE kind = 'forwards';

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_repo(rid uuid) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN (SELECT jsonb_build_object('name', r.name, 'description', r.description, 'visibility', r.visibility,
    'default_branch', r.default_branch, 'object_format', r.object_format, 'archived', r.archived, 'template', r.is_template,
    'topics', to_jsonb(r.topics), 'properties', r.properties, 'created_at', r.created_at,
    'fork_of', (SELECT o.login || '/' || f.name FROM repos f JOIN orgs o ON o.id = f.org_id WHERE f.id = r.fork_of),
    'last_number', coalesce((SELECT n.last FROM issue_numbers n WHERE n.repo_id = r.id), 0),
    'grants', coalesce((SELECT jsonb_agg(jsonb_build_object('login', p.login, 'role', rl.name) ORDER BY lower(p.login))
      FROM repo_grants g JOIN principals p ON p.id = g.principal_id JOIN roles rl ON rl.id = g.role_id
      WHERE g.repo_id = r.id AND p.purged_at IS NULL), '[]'))
  FROM repos r WHERE r.id = rid);
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_labels(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_build_object('name', l.name, 'color', l.color, 'description', l.description, 'exclusive', l.exclusive,
    'archived_at', l.archived_at, 'created_at', l.created_at)
  FROM labels l WHERE l.repo_id = rid ORDER BY l.created_at, l.name;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_releases(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('tag', r.tag, 'target', r.target, 'title', r.title, 'body', r.body,
    'draft', r.draft, 'prerelease', r.prerelease, 'latest', r.latest, 'commit_sha', nullif(r.commit_sha, ''),
    'author', hagane_export_who(r.author_id), 'created_at', r.created_at, 'updated_at', r.updated_at, 'published_at', r.published_at))
  FROM releases r WHERE r.repo_id = rid ORDER BY r.created_at, r.tag;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_projects(oid uuid) RETURNS TABLE (id uuid, number bigint, j jsonb)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT p.id, p.number, jsonb_strip_nulls(jsonb_build_object('number', p.number, 'title', p.title,
    'short_description', p.short_description, 'public', p.public, 'base_role', p.base_role, 'closed_at', p.closed_at,
    'creator', hagane_export_who(p.creator_id), 'created_at', p.created_at, 'updated_at', p.updated_at,
    'repos', (SELECT jsonb_agg(r.name ORDER BY lower(r.name)) FROM project_repos x JOIN repos r ON r.id = x.repo_id
      WHERE x.project_id = p.id AND r.deleted_at IS NULL),
    'collaborators', (SELECT jsonb_agg(jsonb_build_object('login', hagane_export_who(c.principal_id), 'role', c.role) ORDER BY 1)
      FROM project_collaborators c WHERE c.project_id = p.id),
    'teams', (SELECT jsonb_agg(jsonb_build_object('team', t.slug, 'role', x.role) ORDER BY t.slug)
      FROM project_teams x JOIN teams t ON t.id = x.team_id WHERE x.project_id = p.id),
    'fields', (SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object('id', f.id, 'name', f.name, 'kind', f.kind, 'options', f.options,
        'iteration', f.iteration, 'position', f.position)) ORDER BY f.position, f.name) FROM project_fields f WHERE f.project_id = p.id),
    'workflows', (SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object('kind', w.kind, 'enabled', w.enabled, 'field', w.field_id,
        'option', w.option_id, 'options', to_jsonb(w.option_ids), 'repo', (SELECT r.name FROM repos r WHERE r.id = w.repo_id),
        'filter', nullif(w.filter, ''), 'terms', w.terms)) ORDER BY w.kind) FROM project_workflows w WHERE w.project_id = p.id)))
  FROM projects p WHERE p.org_id = oid ORDER BY p.number;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_webhooks(oid uuid, rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('url', w.url, 'events', to_jsonb(w.events), 'active', w.active,
    'format', w.format, 'confidential', w.confidential, 'has_secret', w.secret <> '',
    'created_by', hagane_export_who(w.created_by), 'created_at', w.created_at, 'updated_at', w.updated_at))
  FROM webhooks w WHERE CASE WHEN rid IS NULL THEN w.org_id = oid AND w.repo_id IS NULL ELSE w.repo_id = rid END ORDER BY w.created_at, w.url;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_org_import_labels(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO labels (repo_id, name, color, description, exclusive, archived_at, created_at, updated_at)
  SELECT rid, x->>'name', x->>'color', coalesce(x->>'description', ''), coalesce((x->>'exclusive')::boolean, false),
    (x->>'archived_at')::timestamptz, (x->>'created_at')::timestamptz, (x->>'created_at')::timestamptz
  FROM jsonb_array_elements(recs) x ON CONFLICT DO NOTHING;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_org_import_releases(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO releases (repo_id, tag, target, title, body, draft, prerelease, latest, commit_sha, author_id, created_at, updated_at, published_at)
  SELECT rid, x->>'tag', coalesce(x->>'target', ''), coalesce(x->>'title', ''), coalesce(x->>'body', ''), coalesce((x->>'draft')::boolean, false),
    coalesce((x->>'prerelease')::boolean, false), coalesce((x->>'latest')::boolean, false), x->>'commit_sha',
    hagane_org_import_must(iid, x->>'author'), (x->>'created_at')::timestamptz, (x->>'updated_at')::timestamptz, (x->>'published_at')::timestamptz
  FROM jsonb_array_elements(recs) x;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_org_import_webhooks(iid uuid, rid uuid, recs jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; x jsonb; had boolean; n bigint := 0;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO i FROM org_imports WHERE id = iid;
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v LOOP
    had := coalesce((x->>'has_secret')::boolean, false);
    INSERT INTO webhooks (enterprise_id, org_id, repo_id, url, secret, events, active, format, confidential, created_by, created_at, updated_at)
    VALUES (i.enterprise_id, CASE WHEN rid IS NULL THEN i.org_id END, rid, x->>'url', 'hgs1:', hagane_org_import_texts(x->'events'),
      coalesce((x->>'active')::boolean, true) AND NOT had, coalesce(x->>'format', 'hagane'), coalesce((x->>'confidential')::boolean, false),
      hagane_org_import_who(iid, x->>'created_by'), (x->>'created_at')::timestamptz, (x->>'updated_at')::timestamptz);
    IF had THEN n := n + 1; END IF;
  END LOOP;
  RETURN hagane_org_import_left('webhooks', n, 'a webhook''s secret never leaves Hagane: it came over inactive; give it a new secret, then turn it on');
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_org_import_project(iid uuid, j jsonb) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; pid uuid; f jsonb; c jsonb; at_ timestamptz := (j->>'created_at')::timestamptz; p uuid;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO i FROM org_imports WHERE id = iid;
  pid := hagane_org_import_new(iid, 'project', j->>'number');
  INSERT INTO projects (id, org_id, number, title, short_description, public, base_role, closed_at, creator_id, created_at, updated_at)
  VALUES (pid, i.org_id, (j->>'number')::bigint, j->>'title', coalesce(j->>'short_description', ''), coalesce((j->>'public')::boolean, false),
    coalesce(j->>'base_role', 'read'), (j->>'closed_at')::timestamptz, hagane_org_import_who(iid, j->>'creator'), at_,
    (j->>'updated_at')::timestamptz);
  -- Its number as it was, which the insert's trigger gave the next of.
  UPDATE projects SET number = (j->>'number')::bigint WHERE id = pid;
  UPDATE project_numbers SET last = greatest(last, (j->>'number')::bigint) WHERE org_id = i.org_id;
  -- What a new project starts with, in place of the export's.
  DELETE FROM project_views WHERE project_id = pid;
  DELETE FROM project_workflows WHERE project_id = pid;
  DELETE FROM project_collaborators WHERE project_id = pid;
  DELETE FROM project_fields WHERE project_id = pid;
  FOR f IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(j->'fields')) v LOOP
    INSERT INTO project_fields (id, project_id, name, kind, options, iteration, position, created_at, updated_at)
    VALUES (hagane_org_import_new(iid, 'project_field', f->>'id'), pid, f->>'name', f->>'kind',
      coalesce(hagane_org_import_fresh(iid, 'project_option', hagane_org_import_arr(f->'options')), '[]'),
      hagane_org_import_fresh(iid, 'project_option', f->'iteration'), coalesce((f->>'position')::int, 0), at_, at_);
  END LOOP;
  FOR c IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(j->'collaborators')) v LOOP
    p := hagane_org_import_who(iid, c->>'login');
    IF p IS NOT NULL THEN
      INSERT INTO project_collaborators (project_id, principal_id, role, created_at) VALUES (pid, p, c->>'role', at_) ON CONFLICT DO NOTHING;
    END IF;
  END LOOP;
  INSERT INTO project_teams (project_id, team_id, role, created_at)
  SELECT pid, t.id, x->>'role', at_ FROM jsonb_array_elements(hagane_org_import_arr(j->'teams')) x
  JOIN teams t ON t.org_id = i.org_id AND t.slug = x->>'team' AND t.deleted_at IS NULL ON CONFLICT DO NOTHING;
  INSERT INTO project_repos (project_id, repo_id, linked_at)
  SELECT pid, r.repo_id, at_ FROM jsonb_array_elements_text(hagane_org_import_arr(j->'repos')) n
  JOIN org_import_repos r ON r.import_id = iid AND r.name = n ON CONFLICT DO NOTHING;
  RETURN pid;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_org_import_finish(iid uuid, held uuid, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; w org_import_pending; l jsonb; r jsonb; src text; t uuid; rid uuid; rl uuid; a record;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO i FROM org_imports WHERE id = iid AND lease = held AND state = 'running' FOR UPDATE;
  IF NOT FOUND THEN RETURN false; END IF;
  src := i.manifest->>'org';
  -- An issue named as <org>/<repo>#<n>: the export's own org is this one.
  FOR w IN SELECT * FROM org_import_pending WHERE import_id = iid ORDER BY seq LOOP
    IF w.kind = 'links' THEN
      FOR l IN SELECT v FROM jsonb_array_elements(w.j->'links') v LOOP
        t := hagane_org_import_target(iid, src, l->>'repo', (l->>'number')::bigint);
        CONTINUE WHEN t IS NULL;
        INSERT INTO issue_links (source_id, target_id, kind, created_at, created_by)
        VALUES ((w.j->>'issue')::uuid, t, l->>'kind', (l->>'at')::timestamptz, hagane_org_import_who(iid, l->>'by')) ON CONFLICT DO NOTHING;
      END LOOP;
    ELSIF w.kind = 'refs' THEN
      t := hagane_org_import_target(iid, src, split_part(w.j->>'target', '#', 1), split_part(w.j->>'target', '#', 2)::bigint);
      CONTINUE WHEN t IS NULL OR w.j->>'source' IS NULL;
      INSERT INTO issue_refs (source_issue, source_comment, source_review, source_line, target_issue, actor_id, import_actor_id, closes, at)
      VALUES ((w.j->>'source')::uuid, (w.j->>'comment')::uuid, (w.j->>'review')::uuid, (w.j->>'review_comment')::uuid, t,
        hagane_org_import_who(iid, w.j->>'actor'), hagane_org_import_was(iid, w.j->>'actor', w.j->'actor_was'),
        coalesce((w.j->>'closes')::boolean, false), (w.j->>'at')::timestamptz);
    ELSIF w.kind = 'team_repos' THEN
      FOR r IN SELECT v FROM jsonb_array_elements(w.j->'repos') v LOOP
        SELECT x.repo_id INTO rid FROM org_import_repos x WHERE x.import_id = iid AND x.name = r->>'repo';
        rl := hagane_org_import_role(iid, 'repo', r->>'role');
        CONTINUE WHEN rid IS NULL OR rl IS NULL;
        INSERT INTO team_repo_grants (team_id, repo_id, role_id)
        SELECT tm.id, rid, rl FROM teams tm WHERE tm.org_id = i.org_id AND tm.slug = w.j->>'slug' AND tm.deleted_at IS NULL ON CONFLICT DO NOTHING;
      END LOOP;
    END IF;
  END LOOP;
  DELETE FROM org_import_pending WHERE import_id = iid;
  -- Attachments are linked from text by id, which is new here.
  FOR a IN SELECT old, new FROM org_import_ids WHERE import_id = iid AND kind = 'attachment' LOOP
    UPDATE issues SET body = replace(body, '/attachments/' || a.old, '/attachments/' || a.new)
    WHERE repo_id IN (SELECT repo_id FROM org_import_repos WHERE import_id = iid) AND strpos(body, a.old) > 0;
    UPDATE issue_comments SET body = replace(body, '/attachments/' || a.old, '/attachments/' || a.new)
    WHERE repo_id IN (SELECT repo_id FROM org_import_repos WHERE import_id = iid) AND strpos(body, a.old) > 0;
    UPDATE pull_reviews SET body = replace(body, '/attachments/' || a.old, '/attachments/' || a.new)
    WHERE repo_id IN (SELECT repo_id FROM org_import_repos WHERE import_id = iid) AND strpos(body, a.old) > 0;
    UPDATE pull_review_comments SET body = replace(body, '/attachments/' || a.old, '/attachments/' || a.new)
    WHERE repo_id IN (SELECT repo_id FROM org_import_repos WHERE import_id = iid) AND strpos(body, a.old) > 0;
    UPDATE chat_messages SET body = replace(body, '/attachments/' || a.old, '/attachments/' || a.new)
    WHERE conversation_id IN (SELECT new FROM org_import_ids WHERE import_id = iid AND kind = 'conversation') AND strpos(body, a.old) > 0;
    UPDATE chat_message_edits e SET body = replace(e.body, '/attachments/' || a.old, '/attachments/' || a.new)
    FROM org_import_ids m WHERE m.import_id = iid AND m.kind = 'message' AND e.message_id = m.new AND strpos(e.body, a.old) > 0;
  END LOOP;
  -- A message's text changed tells no one.
  DELETE FROM chat_notify_queue WHERE message_id IN (SELECT new FROM org_import_ids WHERE import_id = iid AND kind = 'message');
  UPDATE repos p SET importing = false, import_generation = x.generation, updated_at = now_at, version = p.version + 1
  FROM org_import_repos x WHERE x.import_id = iid AND p.id = x.repo_id AND p.importing;
  UPDATE org_imports SET state = 'finished', finished_at = now_at, lease = NULL, leased_until = NULL, error = '' WHERE id = iid;
  RETURN true;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_gitdb_importing(grid bigint) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM repos WHERE gitdb_id = grid AND importing AND deleted_at IS NULL)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_issue_body_edited() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.body IS NOT DISTINCT FROM OLD.body THEN
    RETURN NEW;
  END IF;
  IF TG_TABLE_NAME = 'issues' THEN
    INSERT INTO issue_edits (repo_id, issue_id, body, edited_by, at)
    VALUES (OLD.repo_id, OLD.id, OLD.body, hagane_current_principal(), now());
  ELSE
    INSERT INTO issue_edits (repo_id, issue_id, comment_id, body, edited_by, at)
    VALUES (OLD.repo_id, OLD.issue_id, OLD.id, OLD.body, hagane_current_principal(), now());
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
