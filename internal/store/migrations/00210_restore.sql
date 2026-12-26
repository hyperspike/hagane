-- +goose Up
-- Restore and reconcile (docs/design/backup-restore.md §3, §4; #11 slice 2).
--
-- hagane restore save-tail reads the damaged database through the
-- hagane_restore_tail_* functions; hagane restore reconcile, after the
-- databases are back at a cut, reads every place where one store names
-- another's data through the rest, and settles each disagreement. Every
-- one of them is the worker's: no request can reach them.
--
-- backup_restores records each restore: the cut it landed on, and the
-- newest cut it made unreachable (superseded_through), so that a server
-- starting on a database restored but not reconciled finds a manifest in
-- the anchor bucket newer than anything the database knows, and refuses to
-- serve (hagane_restore_gate).

-- A repo Hagane has and gitdb doesn't (only when gitdb lost replicas and
-- its bundles are older): its page says so.
ALTER TABLE repos ADD COLUMN restore_incomplete_at timestamptz;
-- A pull request whose head or base commit gitdb doesn't have: it needs a
-- push; its author is told.
ALTER TABLE pulls ADD COLUMN restore_missing_at timestamptz;

CREATE TABLE backup_restores (
  id                 bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  cut                text NOT NULL,
  started_at         timestamptz NOT NULL,
  reconciled_at      timestamptz,
  superseded_through timestamptz,
  tail               text NOT NULL DEFAULT '',
  report             jsonb NOT NULL DEFAULT '{}'
);
ALTER TABLE backup_restores ENABLE ROW LEVEL SECURITY; -- no policies: only definers reach it

-- The audit records written at or after since, every enterprise's, as
-- JSON, in chain order. since is the cut's time less a margin: reconcile
-- keeps only those past the restored chain's head.
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_tail_audit(since timestamptz) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT to_jsonb(a) FROM audit_log a WHERE a.at >= since ORDER BY a.enterprise_id, a.seq;
END $$;
-- +goose StatementEnd

-- What has been handed out: each repo's last issue and pull request number.
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_tail_numbers() RETURNS TABLE (repo_id uuid, last bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT n.repo_id, n.last FROM issue_numbers n;
END $$;
-- +goose StatementEnd

-- And every sequence's last value.
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_tail_sequences() RETURNS TABLE (name text, last bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT s.sequencename::text, coalesce(s.last_value, 0) FROM pg_sequences s
    WHERE s.schemaname = 'public' ORDER BY 1;
END $$;
-- +goose StatementEnd

-- Every enterprise's chain head: where the restored chain ends.
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_heads() RETURNS TABLE (enterprise_id uuid, slug text, seq bigint, hash bytea)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT e.id, e.slug, coalesce(h.seq, 0), h.hash FROM enterprises e
    LEFT JOIN LATERAL (SELECT a.seq, a.hash FROM audit_log a WHERE a.enterprise_id = e.id ORDER BY a.seq DESC LIMIT 1) h ON true
    ORDER BY e.slug;
END $$;
-- +goose StatementEnd

-- Repos, with their gitdb ids and paths, deleted ones too.
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_repos() RETURNS TABLE (id uuid, gitdb_id bigint, owner text, name text, deleted boolean, incomplete boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT r.id, r.gitdb_id, o.login::text, r.name::text, r.deleted_at IS NOT NULL, r.restore_incomplete_at IS NOT NULL
    FROM repos r JOIN orgs o ON o.id = r.org_id WHERE r.gitdb_id IS NOT NULL ORDER BY o.login, r.name;
END $$;
-- +goose StatementEnd

-- The namespaces Hagane knows: gitdb's orgs of those names are Hagane's.
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_namespaces() RETURNS SETOF text
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT n.name FROM namespaces n ORDER BY 1;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_restore_mark_repo(rid uuid, at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE repos SET restore_incomplete_at = coalesce(restore_incomplete_at, at) WHERE id = rid;
END $$;
-- +goose StatementEnd

-- Open pull requests, with what gitdb must have for them.
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_pulls() RETURNS TABLE (issue_id uuid, repo_id uuid, gitdb_id bigint, number bigint,
  head_sha text, base_sha text, marked boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT p.issue_id, p.repo_id, r.gitdb_id, i.number, p.head_sha, p.base_sha, p.restore_missing_at IS NOT NULL
    FROM pulls p JOIN issues i ON i.id = p.issue_id JOIN repos r ON r.id = p.repo_id
    WHERE i.state = 'open' AND i.deleted_at IS NULL AND r.deleted_at IS NULL AND r.gitdb_id IS NOT NULL
    ORDER BY p.repo_id, i.number;
END $$;
-- +goose StatementEnd

-- Marks a pull request as needing a push and tells its author, in their
-- notifications. Returns false if it was marked already.
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_mark_pull(iid uuid, at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE author uuid;
BEGIN
  PERFORM hagane_worker_only();
  UPDATE pulls SET restore_missing_at = at WHERE issue_id = iid AND restore_missing_at IS NULL;
  IF NOT FOUND THEN
    RETURN false;
  END IF;
  SELECT i.author_id INTO author FROM issues i WHERE i.id = iid;
  IF author IS NOT NULL THEN
    INSERT INTO notifications (principal_id, issue_id, reason, state, event, updated_at)
    VALUES (author, iid, 'author', 'unread', 'pull.restore_missing', at)
    ON CONFLICT (principal_id, issue_id) DO UPDATE SET state = 'unread', event = excluded.event,
      actor_id = NULL, part = '', part_id = NULL, updated_at = excluded.updated_at;
  END IF;
  RETURN true;
END $$;
-- +goose StatementEnd

-- Every blob key a row names (garbage false), and those waiting in
-- blob_garbage (true). A table that keeps blobs in the blob store belongs
-- here; chat's attachments are attachments' rows.
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_blob_keys() RETURNS TABLE (key text, garbage boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
    SELECT x.blob_key, false FROM attachments x
    UNION SELECT x.blob_key, false FROM release_assets x
    UNION SELECT x.blob_key, false FROM lfs_objects x
    UNION SELECT x.blob_key, false FROM lfs_uploads x
    UNION SELECT x.blob_key, false FROM artifact_blocks x
    UNION SELECT x.blob_key, false FROM cache_chunks x
    UNION SELECT g.key, true FROM blob_garbage g;
END $$;
-- +goose StatementEnd

-- Queues keys no row names for deletion, after the window like any other.
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_garbage(keys text[], at timestamptz) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n bigint;
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO blob_garbage (key, at) SELECT k, at FROM unnest(keys) k ON CONFLICT DO NOTHING;
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n;
END $$;
-- +goose StatementEnd

-- Queues a graph build of a branch at commit ('' drops its graph).
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_graph(rid uuid, branch_ text, commit_ text, at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO graph_builds AS g (repo_id, branch, commit_id, queued_at, not_before)
  VALUES (rid, branch_, commit_, at, at)
  ON CONFLICT (repo_id, branch) DO UPDATE SET commit_id = excluded.commit_id, queued_at = excluded.queued_at,
    not_before = excluded.not_before, leased_until = NULL, attempts = 0, last_error = '';
END $$;
-- +goose StatementEnd

-- Every search replica builds afresh: the change log counts as trimmed up
-- to now.
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_search() RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE search_index SET trimmed = pg_current_xact_id();
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_restore_begin(cut_ text, superseded timestamptz, tail_ text, at timestamptz) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE id_ bigint;
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO backup_restores (cut, started_at, superseded_through, tail) VALUES (cut_, at, superseded, tail_)
  RETURNING id INTO id_;
  RETURN id_;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- A reconcile with a step that failed records its report, and isn't
-- reconciled: the gate stays shut until one is.
CREATE FUNCTION hagane_restore_done(rid bigint, report_ jsonb, at timestamptz, ok boolean) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE backup_restores SET reconciled_at = CASE WHEN ok THEN at END, report = report_ WHERE id = rid;
END $$;
-- +goose StatementEnd

-- What a starting server compares with the anchor bucket's manifests: the
-- newest cut this database knows, and the newest a reconciled restore made
-- unreachable.
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_gate(OUT newest_cut timestamptz, OUT superseded timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  SELECT max(c.slot) INTO newest_cut FROM backup_cuts c;
  SELECT max(r.superseded_through) INTO superseded FROM backup_restores r WHERE r.reconciled_at IS NOT NULL;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
DO $$
DECLARE f text;
BEGIN
  FOREACH f IN ARRAY ARRAY['hagane_restore_tail_audit(timestamptz)', 'hagane_restore_tail_numbers()',
    'hagane_restore_tail_sequences()', 'hagane_restore_heads()', 'hagane_restore_repos()', 'hagane_restore_namespaces()',
    'hagane_restore_mark_repo(uuid, timestamptz)', 'hagane_restore_pulls()', 'hagane_restore_mark_pull(uuid, timestamptz)',
    'hagane_restore_blob_keys()', 'hagane_restore_garbage(text[], timestamptz)',
    'hagane_restore_graph(uuid, text, text, timestamptz)', 'hagane_restore_search()',
    'hagane_restore_begin(text, timestamptz, text, timestamptz)', 'hagane_restore_done(bigint, jsonb, timestamptz, boolean)',
    'hagane_restore_gate()'] LOOP
    EXECUTE 'REVOKE ALL ON FUNCTION ' || f || ' FROM PUBLIC';
    EXECUTE 'GRANT EXECUTE ON FUNCTION ' || f || ' TO hagane_app';
  END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION hagane_restore_gate();
DROP FUNCTION hagane_restore_done(bigint, jsonb, timestamptz, boolean);
DROP FUNCTION hagane_restore_begin(text, timestamptz, text, timestamptz);
DROP FUNCTION hagane_restore_search();
DROP FUNCTION hagane_restore_graph(uuid, text, text, timestamptz);
DROP FUNCTION hagane_restore_garbage(text[], timestamptz);
DROP FUNCTION hagane_restore_blob_keys();
DROP FUNCTION hagane_restore_mark_pull(uuid, timestamptz);
DROP FUNCTION hagane_restore_pulls();
DROP FUNCTION hagane_restore_mark_repo(uuid, timestamptz);
DROP FUNCTION hagane_restore_namespaces();
DROP FUNCTION hagane_restore_repos();
DROP FUNCTION hagane_restore_heads();
DROP FUNCTION hagane_restore_tail_sequences();
DROP FUNCTION hagane_restore_tail_numbers();
DROP FUNCTION hagane_restore_tail_audit(timestamptz);
DROP TABLE backup_restores;
ALTER TABLE pulls DROP COLUMN restore_missing_at;
ALTER TABLE repos DROP COLUMN restore_incomplete_at;
