-- +goose Up
-- Org export, E2 (docs/design/org-export.md): the rest of an org. Its
-- settings for Actions, webhooks, rulesets and runners, each repo's too,
-- with environments, deploy keys, statuses and checks, agent tasks;
-- projects; channels and threads; security findings; the audit log with
-- what proves it; and the opt-ins, Actions runs with their logs, artifacts
-- and packages. Secrets go by name only, webhooks without theirs.

-- The audit log is exported up to the sequence its enterprise had reached
-- when the export's units were fixed, so it holds what the rest saw.
ALTER TABLE org_exports ADD COLUMN audit_seq bigint;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_units(xid uuid, held uuid, units_ jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE u jsonb;
BEGIN
  PERFORM hagane_worker_only();
  UPDATE org_exports x SET units = coalesce(x.units, units_),
    audit_seq = coalesce(x.audit_seq, (SELECT coalesce(max(a.seq), 0) FROM audit_log a WHERE a.enterprise_id = x.enterprise_id))
  WHERE x.id = xid AND x.lease = held AND x.state = 'running' RETURNING x.units INTO u;
  RETURN u;
END $$;

-- The org's avatar: its bytes.
CREATE FUNCTION hagane_export_avatar(oid uuid) RETURNS bytea
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN (SELECT image FROM avatars WHERE org_id = oid);
END $$;

-- Settings that an org and each of its repos have: rid NULL is the org's own.

CREATE FUNCTION hagane_export_secrets(oid uuid, rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  -- Names only: a value never leaves.
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('name', s.name, 'created_at', s.created_at, 'updated_at', s.updated_at,
    'updated_by', hagane_export_who(s.updated_by)))
  FROM actions_secrets s WHERE s.org_id = oid AND s.repo_id IS NOT DISTINCT FROM rid ORDER BY s.name;
END $$;

CREATE FUNCTION hagane_export_variables(oid uuid, rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('name', v.name, 'value', v.value, 'created_at', v.created_at,
    'updated_at', v.updated_at, 'updated_by', hagane_export_who(v.updated_by)))
  FROM actions_variables v WHERE v.org_id = oid AND v.repo_id IS NOT DISTINCT FROM rid ORDER BY v.name;
END $$;

CREATE FUNCTION hagane_export_webhooks(oid uuid, rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('url', w.url, 'events', to_jsonb(w.events), 'active', w.active,
    'format', w.format, 'confidential', w.confidential, 'has_secret', w.secret <> '',
    'created_by', hagane_export_who(w.created_by), 'created_at', w.created_at, 'updated_at', w.updated_at))
  FROM webhooks w WHERE w.org_id = oid AND w.repo_id IS NOT DISTINCT FROM rid ORDER BY w.created_at, w.url;
END $$;

CREATE FUNCTION hagane_export_rulesets(oid uuid, rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('name', r.name, 'target', r.target, 'enforcement', r.enforcement,
    'ref_include', to_jsonb(r.ref_include), 'ref_exclude', to_jsonb(r.ref_exclude),
    'repo_include', to_jsonb(r.repo_include), 'repo_exclude', to_jsonb(r.repo_exclude),
    'property_include', r.prop_include, 'property_exclude', r.prop_exclude, 'rules', r.rules, 'bypass', r.bypass,
    'created_by', hagane_export_who(r.created_by), 'created_at', r.created_at, 'updated_at', r.updated_at))
  FROM rulesets r WHERE r.org_id = oid AND r.repo_id IS NOT DISTINCT FROM rid AND r.deleted_at IS NULL ORDER BY r.created_at, r.name;
END $$;

CREATE FUNCTION hagane_export_runners(oid uuid, rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('name', r.name, 'class', r.class, 'labels', to_jsonb(r.labels),
    'version', r.version, 'ephemeral', r.ephemeral, 'registered_by', hagane_export_who(r.registered_by),
    'created_at', r.created_at, 'last_seen_at', r.last_seen_at))
  FROM runners r WHERE r.org_id = oid AND r.repo_id IS NOT DISTINCT FROM rid AND r.deleted_at IS NULL ORDER BY r.created_at, r.id;
END $$;

-- A repo's own.

CREATE FUNCTION hagane_export_environments(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('name', e.name, 'prevent_self_review', e.prevent_self_review,
    'ref_patterns', to_jsonb(e.ref_patterns), 'created_at', e.created_at, 'updated_at', e.updated_at,
    'updated_by', hagane_export_who(e.updated_by),
    'reviewers', (SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object('login', hagane_export_who(v.principal_id),
        'team', (SELECT t.slug FROM teams t WHERE t.id = v.team_id))) ORDER BY 1) FROM environment_reviewers v WHERE v.environment_id = e.id),
    'variables', (SELECT jsonb_agg(jsonb_build_object('name', i.name, 'value', i.value) ORDER BY i.name)
      FROM environment_inputs i WHERE i.environment_id = e.id AND i.kind = 'variable'),
    'secrets', (SELECT jsonb_agg(i.name ORDER BY i.name) FROM environment_inputs i WHERE i.environment_id = e.id AND i.kind = 'secret')))
  FROM environments e WHERE e.repo_id = rid ORDER BY e.name;
END $$;

CREATE FUNCTION hagane_export_deploy_keys(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_build_object('title', k.title, 'public_key', k.public_key, 'fingerprint', k.fingerprint, 'write', k.write,
    'created_by', hagane_export_who(k.created_by), 'created_at', k.created_at)
  FROM deploy_keys k WHERE k.repo_id = rid AND k.deleted_at IS NULL ORDER BY k.created_at, k.fingerprint;
END $$;

CREATE FUNCTION hagane_export_statuses(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('sha', s.sha, 'context', s.context, 'state', s.state,
    'description', nullif(s.description, ''), 'target_url', nullif(s.target_url, ''), 'creator', hagane_export_who(s.creator_id),
    'on_behalf_of', hagane_export_who(s.on_behalf_of), 'created_at', s.created_at))
  FROM commit_statuses s WHERE s.repo_id = rid ORDER BY s.seq;
END $$;

CREATE FUNCTION hagane_export_checks(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('head_sha', c.head_sha, 'name', c.name, 'status', c.status,
    'conclusion', nullif(c.conclusion, ''), 'title', nullif(c.title, ''), 'summary', nullif(c.summary, ''), 'text', nullif(c.text, ''),
    'details_url', nullif(c.details_url, ''), 'external_id', nullif(c.external_id, ''), 'creator', hagane_export_who(c.creator_id),
    'on_behalf_of', hagane_export_who(c.on_behalf_of), 'started_at', c.started_at, 'completed_at', c.completed_at,
    'created_at', c.created_at))
  FROM check_runs c WHERE c.repo_id = rid ORDER BY c.seq;
END $$;

-- Each workflow's settings: whether it's turned off, and its schedules;
-- and who may run workflows without approval.
CREATE FUNCTION hagane_export_workflows(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY WITH names AS (
    SELECT workflow FROM workflow_settings WHERE repo_id = rid UNION SELECT workflow FROM workflow_schedules WHERE repo_id = rid
  )
  SELECT jsonb_strip_nulls(jsonb_build_object('workflow', n.workflow,
    'disabled_at', (SELECT s.disabled_at FROM workflow_settings s WHERE s.repo_id = rid AND s.workflow = n.workflow),
    'disabled_by', (SELECT hagane_export_who(s.disabled_by) FROM workflow_settings s WHERE s.repo_id = rid AND s.workflow = n.workflow),
    'schedules', (SELECT jsonb_agg(c.cron ORDER BY c.cron) FROM workflow_schedules c WHERE c.repo_id = rid AND c.workflow = n.workflow)))
  FROM names n ORDER BY n.workflow;
END $$;

CREATE FUNCTION hagane_export_trusted(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_build_object('login', hagane_export_who(t.principal_id), 'by', hagane_export_who(t.granted_by), 'at', t.created_at)
  FROM actions_trust t WHERE t.repo_id = rid ORDER BY t.created_at, 1;
END $$;

CREATE FUNCTION hagane_export_agent_tasks(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('number', a.number, 'agent', hagane_export_who(a.agent_id),
    'requested_by', hagane_export_who(a.requested_by), 'source', a.source,
    'issue', (SELECT i.number FROM issues i WHERE i.id = a.issue_id AND i.deleted_at IS NULL),
    'pull', (SELECT i.number FROM issues i WHERE i.id = a.pull_id AND i.deleted_at IS NULL),
    'parent', (SELECT p.number FROM agent_tasks p WHERE p.id = a.parent_id),
    'prompt', a.prompt, 'base', a.base, 'branch', a.branch, 'state', a.state, 'reason', nullif(a.reason, ''),
    'max_cost', a.max_cost, 'cost', a.cost, 'created_at', a.created_at, 'started_at', a.started_at, 'finished_at', a.finished_at))
  FROM agent_tasks a WHERE a.repo_id = rid ORDER BY a.number;
END $$;

-- The opt-ins. Runs with their jobs; each job's tries, whose logs the
-- worker writes beside them.
CREATE FUNCTION hagane_export_runs(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('number', r.number, 'workflow', r.workflow, 'name', r.name, 'event', r.event,
    'ref', r.ref, 'sha', r.sha, 'actor', hagane_export_who(r.actor_id), 'status', r.status, 'attempt', r.attempt,
    'error', nullif(r.error, ''), 'created_at', r.created_at, 'started_at', r.started_at, 'finished_at', r.finished_at,
    'jobs', (SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object('key', j.job_key, 'name', j.name, 'status', j.status,
        'runs_on', to_jsonb(j.runs_on), 'needs', to_jsonb(j.needs), 'environment', (SELECT e.name FROM environments e WHERE e.id = j.environment_id),
        'error', nullif(j.error, ''), 'created_at', j.created_at,
        'tries', (SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object('attempt', t.attempt, 'status', t.status, 'steps', t.steps,
            'started_at', t.started_at, 'stopped_at', t.stopped_at, 'log', CASE WHEN t.log_lines > 0
              THEN 'runs/' || r.number || '/' || t.id || '.log' END)) ORDER BY t.attempt, t.id)
          FROM job_tasks t WHERE t.job_id = j.id))) ORDER BY j.created_at, j.id)
      FROM workflow_jobs j WHERE j.run_id = r.id)))
  FROM workflow_runs r WHERE r.repo_id = rid ORDER BY r.number;
END $$;

-- The tries with logs, and each's file.
CREATE FUNCTION hagane_export_run_logs(rid uuid) RETURNS TABLE (task_id bigint, path text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT t.id, 'runs/' || r.number || '/' || t.id || '.log'
  FROM job_tasks t JOIN workflow_jobs j ON j.id = t.job_id JOIN workflow_runs r ON r.id = j.run_id
  WHERE r.repo_id = rid AND t.log_lines > 0 ORDER BY r.number, t.id;
END $$;

CREATE FUNCTION hagane_export_log_lines(tid bigint) RETURNS TABLE (at timestamptz, content text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT l.at, l.content FROM job_log_lines l WHERE l.task_id = tid ORDER BY l.idx;
END $$;

-- Artifacts not expired at the export's time: each record with its
-- blocks, which make its file in order.
CREATE FUNCTION hagane_export_artifacts(rid uuid, at timestamptz) RETURNS TABLE (j jsonb, keys text[], size bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('run', r.number, 'name', a.name, 'attempt', a.attempt,
    'content_type', nullif(a.content_type, ''), 'size', a.size, 'created_at', a.created_at, 'expires_at', a.expires_at)),
    (SELECT array_agg(b.blob_key ORDER BY array_position(a.blocks, b.block_id)) FROM artifact_blocks b WHERE b.artifact_id = a.id),
    a.size
  FROM workflow_artifacts a JOIN workflow_runs r ON r.id = a.run_id
  WHERE a.repo_id = rid AND a.status = 'uploaded' AND a.expires_at > at
  ORDER BY r.number, a.name, a.attempt;
END $$;

-- Packages: each image's manifests and tags. The bytes are the registry's;
-- the worker asks it for them by digest.
CREATE FUNCTION hagane_export_packages(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_build_object('image', p.image, 'created_at', p.created_at,
    'manifests', coalesce((SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object('digest', m.digest, 'media_type', m.media_type,
        'artifact_type', nullif(m.artifact_type, ''), 'subject', nullif(m.subject, ''), 'size', m.size, 'annotations', m.annotations,
        'children', to_jsonb(m.children), 'platforms', to_jsonb(m.platforms), 'pushed_by', hagane_export_who(m.pushed_by),
        'commit_sha', nullif(m.commit_sha, ''), 'workflow', nullif(m.workflow, ''), 'created_at', m.created_at,
        'layers', (SELECT jsonb_agg(l.layer_digest ORDER BY l.layer_digest) FROM package_layers l WHERE l.package_id = p.id AND l.manifest_digest = m.digest)))
      ORDER BY m.created_at, m.digest) FROM package_manifests m WHERE m.package_id = p.id), '[]'),
    'tags', coalesce((SELECT jsonb_agg(jsonb_build_object('tag', t.tag, 'digest', t.digest, 'moved_by', hagane_export_who(t.moved_by),
        'moved_at', t.moved_at) ORDER BY t.tag) FROM package_tags t WHERE t.package_id = p.id), '[]'))
  FROM packages p WHERE p.repo_id = rid ORDER BY p.image;
END $$;

-- Projects, by number.
CREATE FUNCTION hagane_export_projects(oid uuid) RETURNS TABLE (id uuid, number bigint, j jsonb)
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

CREATE FUNCTION hagane_export_project_items(pid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('id', i.id,
    'issue', (SELECT o.login || '/' || r.name || '#' || x.number FROM issues x JOIN repos r ON r.id = x.repo_id JOIN orgs o ON o.id = r.org_id
      WHERE x.id = i.issue_id AND x.deleted_at IS NULL
        AND r.org_id = (SELECT p.org_id FROM projects p WHERE p.id = pid)),
    'draft_title', i.draft_title, 'draft_body', i.draft_body, 'rank', i.rank, 'archived_at', i.archived_at,
    'creator', hagane_export_who(i.creator_id), 'created_at', i.created_at, 'updated_at', i.updated_at,
    'values', (SELECT jsonb_object_agg(v.field_id, jsonb_strip_nulls(jsonb_build_object('text', v.text_value, 'number', v.number_value,
        'date', v.date_value, 'option', v.option_id, 'iteration', v.iteration_id))) FROM project_item_values v WHERE v.item_id = i.id)))
  FROM project_items i WHERE i.project_id = pid ORDER BY i.rank, i.id;
END $$;

CREATE FUNCTION hagane_export_project_views(pid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('number', v.number, 'name', v.name, 'layout', v.layout,
    'filter', nullif(v.filter, ''), 'group_by', nullif(v.group_by, ''), 'column_field', nullif(v.column_field, ''),
    'columns_field', v.columns_field, 'sort_by', nullif(v.sort_by, ''), 'sort_desc', v.sort_desc, 'slice_by', nullif(v.slice_by, ''),
    'fields', to_jsonb(v.fields), 'column_limits', v.column_limits, 'hidden_columns', to_jsonb(v.hidden_columns), 'position', v.position,
    'created_at', v.created_at, 'updated_at', v.updated_at,
    'ranks', (SELECT jsonb_object_agg(k.item_id, k.rank) FROM project_view_ranks k WHERE k.view_id = v.id)))
  FROM project_views v WHERE v.project_id = pid ORDER BY v.position, v.number;
END $$;

-- The org's conversations but direct ones: channels, and issues' and
-- agent tasks' threads. Direct conversations go out only through the
-- enterprise's legal-hold export (docs/design/chat.md).
CREATE FUNCTION hagane_export_conversations(oid uuid) RETURNS TABLE (id uuid, j jsonb)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT c.id, jsonb_strip_nulls(jsonb_build_object('id', c.id, 'kind', c.kind, 'name', nullif(c.name, ''),
    'topic', nullif(c.topic, ''), 'private', c.private,
    'repo', (SELECT r.name FROM repos r WHERE r.id = c.repo_id),
    'issue', (SELECT i.number FROM issues i WHERE i.id = c.issue_id),
    'agent_task', (SELECT t.number FROM agent_tasks t WHERE t.id = c.agent_task_id),
    'team', (SELECT t.slug FROM teams t WHERE t.id = c.team_id),
    'created_by', hagane_export_who(c.created_by), 'created_at', c.created_at, 'archived_at', c.archived_at,
    'members', (SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object('login', hagane_export_who(m.principal_id), 'role', m.role,
        'joined_at', m.joined_at, 'added_by', hagane_export_who(m.added_by))) ORDER BY m.joined_at, 1)
      FROM conversation_members m WHERE m.conversation_id = c.id)))
  FROM conversations c
  LEFT JOIN repos r ON r.id = c.repo_id
  WHERE c.kind <> 'direct' AND c.deleted_at IS NULL AND (c.org_id = oid OR r.org_id = oid)
    AND (c.repo_id IS NULL OR (r.deleted_at IS NULL AND NOT r.importing))
  ORDER BY c.created_at, c.id;
END $$;

CREATE FUNCTION hagane_export_messages(cid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('id', m.id, 'author', hagane_export_who(m.author_id),
    'on_behalf_of', hagane_export_who(m.on_behalf_of), 'body', m.body, 'reply_to', m.reply_to, 'notice', nullif(m.notice, false),
    'notice_data', m.notice_data, 'created_at', m.created_at, 'edited_at', m.edited_at,
    'edits', (SELECT jsonb_agg(jsonb_build_object('body', e.body, 'replaced_at', e.replaced_at) ORDER BY e.replaced_at, e.id)
      FROM chat_message_edits e WHERE e.message_id = m.id),
    'reactions', (SELECT jsonb_agg(jsonb_build_object('content', x.content, 'by', hagane_export_who(x.principal_id), 'at', x.created_at)
      ORDER BY x.created_at, x.content) FROM chat_reactions x WHERE x.message_id = m.id)))
  FROM chat_messages m WHERE m.conversation_id = cid AND m.deleted_at IS NULL ORDER BY m.pos, m.id;
END $$;

-- Files in the org's conversations, as hagane_export_files gives a repo's.
CREATE FUNCTION hagane_export_chat_files(oid uuid) RETURNS TABLE (kind text, j jsonb, blob_key text, size bigint, sha256 text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT 'attachments'::text, jsonb_strip_nulls(jsonb_build_object('id', t.id, 'conversation', t.conversation_id,
      'name', t.name, 'content_type', t.content_type, 'size', t.size, 'uploader', hagane_export_who(t.uploader_id), 'created_at', t.created_at,
      'messages', (SELECT jsonb_agg(l.chat_message_id ORDER BY l.chat_message_id) FROM attachment_links l JOIN chat_messages m ON m.id = l.chat_message_id
        WHERE l.attachment_id = t.id AND m.deleted_at IS NULL))), t.blob_key, t.size, ''::text
  FROM attachments t JOIN conversations c ON c.id = t.conversation_id LEFT JOIN repos r ON r.id = c.repo_id
  WHERE c.kind <> 'direct' AND c.deleted_at IS NULL AND (c.org_id = oid OR r.org_id = oid) AND t.unlinked_at IS NULL
    AND EXISTS (SELECT 1 FROM attachment_links l WHERE l.attachment_id = t.id AND l.chat_message_id IS NOT NULL)
  ORDER BY t.created_at, t.id;
END $$;

-- Security: the org's findings, and who is frozen in it.
CREATE FUNCTION hagane_export_findings(oid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('id', f.id, 'rule', f.rule_id, 'severity', f.severity, 'group_key', f.group_key,
    'mode', f.mode, 'who', hagane_export_who(f.principal_id), 'run', nullif(f.run, ''), 'source_ip', nullif(f.source_ip, ''),
    'first_at', f.first_at, 'last_at', f.last_at, 'count', f.count, 'evidence', f.evidence, 'response', nullif(f.response, ''),
    'state', f.state, 'decided_by', hagane_export_who(f.decided_by), 'decided_at', f.decided_at, 'note', nullif(f.note, ''),
    'raised_at', f.raised_at))
  FROM security_findings f WHERE f.org_id = oid ORDER BY f.first_at, f.id;
END $$;

CREATE FUNCTION hagane_export_freezes(oid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('who', hagane_export_who(z.principal_id), 'credential', z.credential_id IS NOT NULL,
    'frozen_at', z.frozen_at, 'frozen_by', hagane_export_who(z.frozen_by), 'finding', z.finding_id, 'reason', nullif(z.reason, '')))
  FROM org_freezes z WHERE z.org_id = oid ORDER BY z.frozen_at, z.id;
END $$;

-- The audit log: the org's records up to the export's sequence, each with
-- the text its hash is of (hagane_audit_canonical), so the copy is checked
-- without Hagane (hagane audit verify).
CREATE FUNCTION hagane_export_audit(xid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('seq', a.seq, 'at', a.at, 'event', a.event, 'operation', nullif(a.operation, ''),
    'actor', nullif(a.actor_login, ''), 'actor_kind', nullif(a.actor_kind, ''), 'on_behalf_of', nullif(a.on_behalf_login, ''),
    'resource', nullif(a.resource, ''), 'approved_by', nullif(a.approved_by_login, ''), 'source_ip', nullif(a.source_ip, ''),
    'user_agent', nullif(a.user_agent, ''), 'detail', a.detail, 'run', nullif(a.run, ''),
    'canonical', convert_from(hagane_audit_canonical(a), 'UTF8'), 'prev_hash', encode(a.prev_hash, 'hex'), 'hash', encode(a.hash, 'hex')))
  FROM audit_log a JOIN org_exports x ON x.id = xid
  WHERE a.enterprise_id = x.enterprise_id AND a.org_id = x.org_id AND a.seq <= x.audit_seq ORDER BY a.seq;
END $$;

-- What proves the copy: the enterprise's chain checked whole when the
-- export read it, and the anchors written outside Hagane.
CREATE FUNCTION hagane_export_audit_chain(xid uuid) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x org_exports; v record;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO x FROM org_exports WHERE id = xid;
  SELECT * INTO v FROM hagane_audit_verify(x.enterprise_id, 1);
  RETURN jsonb_build_object('enterprise', (SELECT e.slug FROM enterprises e WHERE e.id = x.enterprise_id), 'through_seq', x.audit_seq,
    'checked', v.checked, 'broken_at', v.broken_at, 'last_seq', v.last_seq, 'last_hash', encode(v.last_hash, 'hex'),
    'starts', coalesce((SELECT jsonb_agg(jsonb_build_object('seq', s.seq, 'hash', encode(s.hash, 'hex')) ORDER BY s.seq)
      FROM audit_chain_starts s WHERE s.enterprise_id = x.enterprise_id), '[]'),
    'anchors', coalesce((SELECT jsonb_agg(jsonb_build_object('seq', n.seq, 'hash', encode(n.hash, 'hex'), 'at', n.at, 'location', n.location)
      ORDER BY n.seq) FROM audit_anchors n WHERE n.enterprise_id = x.enterprise_id AND n.seq <= x.audit_seq), '[]'));
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_export_avatar(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_avatar(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_secrets(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_secrets(uuid, uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_variables(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_variables(uuid, uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_webhooks(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_webhooks(uuid, uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_rulesets(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_rulesets(uuid, uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_runners(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_runners(uuid, uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_environments(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_environments(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_deploy_keys(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_deploy_keys(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_statuses(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_statuses(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_checks(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_checks(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_workflows(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_workflows(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_trusted(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_trusted(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_agent_tasks(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_agent_tasks(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_runs(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_runs(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_run_logs(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_run_logs(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_log_lines(bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_log_lines(bigint) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_artifacts(uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_artifacts(uuid, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_packages(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_packages(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_projects(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_projects(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_project_items(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_project_items(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_project_views(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_project_views(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_conversations(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_conversations(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_messages(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_messages(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_chat_files(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_chat_files(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_findings(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_findings(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_freezes(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_freezes(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_audit(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_audit(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_audit_chain(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_audit_chain(uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_export_audit_chain(uuid);
DROP FUNCTION hagane_export_audit(uuid);
DROP FUNCTION hagane_export_freezes(uuid);
DROP FUNCTION hagane_export_findings(uuid);
DROP FUNCTION hagane_export_chat_files(uuid);
DROP FUNCTION hagane_export_messages(uuid);
DROP FUNCTION hagane_export_conversations(uuid);
DROP FUNCTION hagane_export_project_views(uuid);
DROP FUNCTION hagane_export_project_items(uuid);
DROP FUNCTION hagane_export_projects(uuid);
DROP FUNCTION hagane_export_packages(uuid);
DROP FUNCTION hagane_export_artifacts(uuid, timestamptz);
DROP FUNCTION hagane_export_log_lines(bigint);
DROP FUNCTION hagane_export_run_logs(uuid);
DROP FUNCTION hagane_export_runs(uuid);
DROP FUNCTION hagane_export_agent_tasks(uuid);
DROP FUNCTION hagane_export_trusted(uuid);
DROP FUNCTION hagane_export_workflows(uuid);
DROP FUNCTION hagane_export_checks(uuid);
DROP FUNCTION hagane_export_statuses(uuid);
DROP FUNCTION hagane_export_deploy_keys(uuid);
DROP FUNCTION hagane_export_environments(uuid);
DROP FUNCTION hagane_export_runners(uuid, uuid);
DROP FUNCTION hagane_export_rulesets(uuid, uuid);
DROP FUNCTION hagane_export_webhooks(uuid, uuid);
DROP FUNCTION hagane_export_variables(uuid, uuid);
DROP FUNCTION hagane_export_secrets(uuid, uuid);
DROP FUNCTION hagane_export_avatar(uuid);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_units(xid uuid, held uuid, units_ jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE u jsonb;
BEGIN
  PERFORM hagane_worker_only();
  UPDATE org_exports SET units = coalesce(units, units_) WHERE id = xid AND lease = held AND state = 'running' RETURNING units INTO u;
  RETURN u;
END $$;
-- +goose StatementEnd
ALTER TABLE org_exports DROP COLUMN audit_seq;
