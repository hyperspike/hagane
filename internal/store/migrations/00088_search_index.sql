-- +goose Up
-- The distributed issue index (docs/design/search.md, P5;
-- internal/searchidx): Bleve shards on Hagane's own nodes. Postgres holds
-- the truth and says who holds what: a shard's replicas are claimed here
-- by compare-and-swap on an epoch, and each indexes for itself from the
-- change log. Nothing here is a request's: every function but
-- hagane_search_scope is a worker's.

-- The index's shape, fixed when the first node starts. id names this
-- database's index, so a node never serves files built from another's.
CREATE TABLE search_index (
  singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
  id        uuid NOT NULL DEFAULT gen_random_uuid(),
  shards    integer NOT NULL CHECK (shards BETWEEN 1 AND 1024),
  replicas  integer NOT NULL CHECK (replicas BETWEEN 1 AND 5),
  -- Changes by transactions up to this one may have been trimmed.
  trimmed   xid8 NOT NULL DEFAULT '0'
);
CREATE TABLE search_nodes (
  id       text PRIMARY KEY CHECK (length(id) BETWEEN 1 AND 255),
  instance uuid NOT NULL, -- the process: a restarted node is another
  addr     text NOT NULL,
  seen_at  timestamptz NOT NULL
);
CREATE TABLE search_replicas (
  shard      integer NOT NULL,
  slot       integer NOT NULL,
  node       text REFERENCES search_nodes(id) ON DELETE SET NULL,
  epoch      bigint NOT NULL DEFAULT 0,
  ready      boolean NOT NULL DEFAULT false, -- caught up, so searchable
  PRIMARY KEY (shard, slot)
);
-- Which issues changed, in what transaction. A reader takes rows of
-- transactions older than every one still running, in (xid, seq) order, so
-- one that commits late is never skipped, and writers take no lock.
CREATE TABLE search_changes (
  xid      xid8 NOT NULL DEFAULT pg_current_xact_id(),
  seq      bigint GENERATED ALWAYS AS IDENTITY,
  issue_id uuid NOT NULL,
  repo_id  uuid NOT NULL,
  at       timestamptz NOT NULL DEFAULT clock_timestamp(),
  PRIMARY KEY (xid, seq)
);
CREATE INDEX search_changes_at ON search_changes (at);
ALTER TABLE search_index ENABLE ROW LEVEL SECURITY;
ALTER TABLE search_nodes ENABLE ROW LEVEL SECURITY;
ALTER TABLE search_replicas ENABLE ROW LEVEL SECURITY;
ALTER TABLE search_changes ENABLE ROW LEVEL SECURITY;

-- +goose StatementBegin
-- The shard a repo's issues are in. searchidx.ShardOf is the same in Go.
CREATE FUNCTION hagane_search_shard(repo uuid, shards integer) RETURNS integer
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
  SELECT ('x' || left(md5(repo::text), 7))::bit(28)::integer % shards
$$;

-- Logs a changed issue, once there is an index to keep up to date.
CREATE FUNCTION hagane_search_changed() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM search_index) THEN
    RETURN NULL;
  END IF;
  IF TG_TABLE_NAME = 'issues' THEN
    IF TG_OP <> 'INSERT' THEN
      INSERT INTO search_changes (issue_id, repo_id) VALUES (OLD.id, OLD.repo_id);
    END IF;
    IF TG_OP = 'INSERT' OR (TG_OP = 'UPDATE' AND NEW.repo_id <> OLD.repo_id) THEN
      INSERT INTO search_changes (issue_id, repo_id) VALUES (NEW.id, NEW.repo_id);
    END IF;
  ELSIF TG_TABLE_NAME = 'labels' THEN -- renamed: every issue with it
    INSERT INTO search_changes (issue_id, repo_id)
    SELECT il.issue_id, i.repo_id FROM issue_labels il JOIN issues i ON i.id = il.issue_id WHERE il.label_id = NEW.id;
  ELSIF TG_TABLE_NAME IN ('issue_comments', 'pulls') THEN
    IF TG_OP = 'DELETE' THEN
      INSERT INTO search_changes (issue_id, repo_id) VALUES (OLD.issue_id, OLD.repo_id);
    ELSE
      INSERT INTO search_changes (issue_id, repo_id) VALUES (NEW.issue_id, NEW.repo_id);
    END IF;
  ELSIF TG_OP = 'DELETE' THEN -- none when the issue went too: its own row says so
    INSERT INTO search_changes (issue_id, repo_id) SELECT i.id, i.repo_id FROM issues i WHERE i.id = OLD.issue_id;
  ELSE
    INSERT INTO search_changes (issue_id, repo_id) SELECT i.id, i.repo_id FROM issues i WHERE i.id = NEW.issue_id;
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER search_changed AFTER INSERT OR UPDATE OR DELETE ON issues FOR EACH ROW EXECUTE FUNCTION hagane_search_changed();
CREATE TRIGGER search_changed AFTER INSERT OR UPDATE OR DELETE ON issue_comments FOR EACH ROW EXECUTE FUNCTION hagane_search_changed();
CREATE TRIGGER search_changed AFTER INSERT OR DELETE ON issue_labels FOR EACH ROW EXECUTE FUNCTION hagane_search_changed();
CREATE TRIGGER search_changed AFTER INSERT OR DELETE ON issue_assignees FOR EACH ROW EXECUTE FUNCTION hagane_search_changed();
CREATE TRIGGER search_changed AFTER INSERT OR UPDATE OR DELETE ON pulls FOR EACH ROW EXECUTE FUNCTION hagane_search_changed();
CREATE TRIGGER search_changed AFTER UPDATE OF name ON labels FOR EACH ROW EXECUTE FUNCTION hagane_search_changed();

-- +goose StatementBegin
-- The index's shape, made with the one given when there is none.
CREATE FUNCTION hagane_search_init(shards_ integer, replicas_ integer)
RETURNS TABLE (id uuid, shards integer, replicas integer)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO search_index (shards, replicas) VALUES (shards_, replicas_) ON CONFLICT DO NOTHING;
  IF FOUND THEN
    INSERT INTO search_replicas (shard, slot)
    SELECT s, r FROM generate_series(0, shards_ - 1) s, generate_series(0, replicas_ - 1) r;
  END IF;
  RETURN QUERY SELECT x.id, x.shards, x.replicas FROM search_index x;
END $$;

-- Says a node is alive. False when another process has taken its name:
-- this one must stop serving.
CREATE FUNCTION hagane_search_heartbeat(node_ text, instance_ uuid, addr_ text, starting boolean) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  IF starting THEN
    INSERT INTO search_nodes (id, instance, addr, seen_at) VALUES (node_, instance_, addr_, clock_timestamp())
    ON CONFLICT (id) DO UPDATE SET instance = EXCLUDED.instance, addr = EXCLUDED.addr, seen_at = EXCLUDED.seen_at;
    RETURN true;
  END IF;
  UPDATE search_nodes SET seen_at = clock_timestamp() WHERE id = node_ AND instance = instance_;
  RETURN FOUND;
END $$;

-- Every replica, and whether its node is alive (seen within ttl).
CREATE FUNCTION hagane_search_placement(ttl interval)
RETURNS TABLE (shard integer, slot integer, node text, addr text, epoch bigint, ready boolean, live boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  SELECT r.shard, r.slot, coalesce(r.node, ''), coalesce(n.addr, ''), r.epoch, r.ready,
         coalesce(n.seen_at > clock_timestamp() - ttl, false)
  FROM search_replicas r LEFT JOIN search_nodes n ON n.id = r.node ORDER BY r.shard, r.slot;
END $$;

CREATE FUNCTION hagane_search_live_nodes(ttl interval) RETURNS SETOF text
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT n.id FROM search_nodes n WHERE n.seen_at > clock_timestamp() - ttl;
END $$;

-- Takes a replica at the epoch the node saw, if it's free, its node is
-- dead, or it's the node's own from an earlier process. The new epoch, or
-- 0 when another node took it first or holds the shard's other replica.
CREATE FUNCTION hagane_search_claim(shard_ integer, slot_ integer, epoch_ bigint, node_ text, instance_ uuid, ttl interval) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE won bigint;
BEGIN
  PERFORM hagane_worker_only();
  UPDATE search_replicas r SET node = node_, epoch = r.epoch + 1, ready = false
  WHERE r.shard = shard_ AND r.slot = slot_ AND r.epoch = epoch_
    AND EXISTS (SELECT 1 FROM search_nodes n WHERE n.id = node_ AND n.instance = instance_)
    AND (r.node IS NULL OR r.node = node_
      OR NOT EXISTS (SELECT 1 FROM search_nodes n WHERE n.id = r.node AND n.seen_at > clock_timestamp() - ttl))
    AND NOT EXISTS (SELECT 1 FROM search_replicas o WHERE o.shard = shard_ AND o.slot <> slot_ AND o.node = node_)
  RETURNING r.epoch INTO won;
  RETURN coalesce(won, 0);
END $$;

-- Marks a replica searchable, or not. False when it's no longer the node's.
CREATE FUNCTION hagane_search_set_ready(shard_ integer, slot_ integer, epoch_ bigint, node_ text, ready_ boolean) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE search_replicas SET ready = ready_ WHERE shard = shard_ AND slot = slot_ AND epoch = epoch_ AND node = node_;
  RETURN FOUND;
END $$;

-- Gives a replica up for another node to take, if the shard has another
-- one searchable on a live node. The shard's rows are locked, so two
-- nodes can't each give up theirs relying on the other's.
CREATE FUNCTION hagane_search_release(shard_ integer, slot_ integer, epoch_ bigint, node_ text, ttl interval) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  PERFORM 1 FROM search_replicas WHERE shard = shard_ ORDER BY slot FOR UPDATE;
  UPDATE search_replicas SET node = NULL, ready = false, epoch = epoch + 1
  WHERE shard = shard_ AND slot = slot_ AND epoch = epoch_ AND node = node_
    AND EXISTS (SELECT 1 FROM search_replicas o JOIN search_nodes n ON n.id = o.node
                WHERE o.shard = shard_ AND o.slot <> slot_ AND o.ready AND n.seen_at > clock_timestamp() - ttl);
  RETURN FOUND;
END $$;

-- Where the log is: every transaction before oldest is over, none from
-- next on has begun, and changes up to trimmed may be gone.
CREATE FUNCTION hagane_search_horizon() RETURNS TABLE (oldest bigint, next bigint, trimmed bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT pg_snapshot_xmin(pg_current_snapshot())::text::bigint, pg_snapshot_xmax(pg_current_snapshot())::text::bigint,
    (SELECT x.trimmed::text::bigint FROM search_index x);
END $$;

-- A shard's changes after (xid, seq), of transactions before until.
CREATE FUNCTION hagane_search_changes(shard_ integer, after_xid bigint, after_seq bigint, until_xid bigint, lim_ integer)
RETURNS TABLE (xid bigint, seq bigint, issue_id uuid)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n integer := (SELECT x.shards FROM search_index x);
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  SELECT c.xid::text::bigint, c.seq, c.issue_id FROM search_changes c
  WHERE (c.xid, c.seq) > (after_xid::text::xid8, after_seq) AND c.xid < until_xid::text::xid8
    AND hagane_search_shard(c.repo_id, n) = shard_
  ORDER BY c.xid, c.seq LIMIT lim_;
END $$;

-- A page of a shard's live issues, by id, to build it from.
CREATE FUNCTION hagane_search_scan(shard_ integer, after_id uuid, lim_ integer) RETURNS SETOF uuid
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n integer := (SELECT x.shards FROM search_index x);
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT i.id FROM issues i
  WHERE i.id > after_id AND i.deleted_at IS NULL AND hagane_search_shard(i.repo_id, n) = shard_
  ORDER BY i.id LIMIT lim_;
END $$;

-- What is indexed of these issues, those that are the shard's and live.
CREATE FUNCTION hagane_search_docs(shard_ integer, ids uuid[])
RETURNS TABLE (id uuid, repo_id uuid, number bigint, kind text, title text, body text, comment_text text, state text,
  author_id uuid, assignees uuid[], labels text[], merged boolean, draft boolean, comments integer,
  created_at timestamptz, updated_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n integer := (SELECT x.shards FROM search_index x);
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  SELECT i.id, i.repo_id, i.number, i.kind, i.title, left(i.body, 20000),
    coalesce((SELECT left(string_agg(left(c.body, 20000), E'\n\n' ORDER BY c.created_at, c.pos), 1000000)
              FROM issue_comments c WHERE c.issue_id = i.id AND c.deleted_at IS NULL), ''),
    i.state, i.author_id,
    ARRAY(SELECT a.principal_id FROM issue_assignees a WHERE a.issue_id = i.id),
    ARRAY(SELECT lower(l.name) FROM issue_labels il JOIN labels l ON l.id = il.label_id WHERE il.issue_id = i.id),
    p.merged_at IS NOT NULL, coalesce(p.draft, false), i.comments, i.created_at, i.updated_at
  FROM issues i LEFT JOIN pulls p ON p.issue_id = i.id
  WHERE i.id = ANY(ids) AND i.deleted_at IS NULL AND (i.kind = 'issue' OR p.issue_id IS NOT NULL)
    AND hagane_search_shard(i.repo_id, n) = shard_;
END $$;

-- Forgets changes logged before then. A replica further behind rebuilds.
CREATE FUNCTION hagane_search_trim(before timestamptz) RETURNS integer
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE upto xid8; n integer;
BEGIN
  PERFORM hagane_worker_only();
  PERFORM 1 FROM search_index FOR UPDATE;
  SELECT max(c.xid) INTO upto FROM search_changes c
  WHERE c.at < before AND c.xid < pg_snapshot_xmin(pg_current_snapshot());
  IF upto IS NULL THEN
    RETURN 0;
  END IF;
  UPDATE search_index SET trimmed = greatest(trimmed, upto);
  DELETE FROM search_changes WHERE xid <= upto;
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n;
END $$;

-- The repos an issue search looks in: those named (or all) whose issues
-- the request may read, and whether it may read their pull requests. As
-- hagane_search_issues works them out.
CREATE FUNCTION hagane_search_scope(repos_ text[], orgs_ text[]) RETURNS TABLE (repo_id uuid, pulls boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT r.id, 'repo.pulls.read' = ANY(rp.perms)
  FROM repos r JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
  JOIN hagane_request_repos_perms(NULL) rp ON rp.repo_id = r.id
  WHERE r.deleted_at IS NULL AND 'repo.issues.read' = ANY(rp.perms)
    AND (cardinality(repos_) = 0 OR lower(o.login) || '/' || lower(r.name) = ANY(repos_))
    AND (cardinality(orgs_) = 0 OR lower(o.login) = ANY(orgs_))
$$;

DO $$
DECLARE f regprocedure;
BEGIN
  FOR f IN SELECT p.oid::regprocedure FROM pg_proc p WHERE p.pronamespace = 'public'::regnamespace
    AND p.proname IN ('hagane_search_init', 'hagane_search_heartbeat', 'hagane_search_placement', 'hagane_search_live_nodes',
      'hagane_search_claim', 'hagane_search_set_ready', 'hagane_search_release', 'hagane_search_horizon', 'hagane_search_changes',
      'hagane_search_scan', 'hagane_search_docs', 'hagane_search_trim', 'hagane_search_scope')
  LOOP
    EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC', f);
    EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO hagane_app', f);
  END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER search_changed ON labels;
DROP TRIGGER search_changed ON pulls;
DROP TRIGGER search_changed ON issue_assignees;
DROP TRIGGER search_changed ON issue_labels;
DROP TRIGGER search_changed ON issue_comments;
DROP TRIGGER search_changed ON issues;
DROP FUNCTION hagane_search_scope(text[], text[]);
DROP FUNCTION hagane_search_trim(timestamptz);
DROP FUNCTION hagane_search_docs(integer, uuid[]);
DROP FUNCTION hagane_search_scan(integer, uuid, integer);
DROP FUNCTION hagane_search_changes(integer, bigint, bigint, bigint, integer);
DROP FUNCTION hagane_search_horizon();
DROP FUNCTION hagane_search_release(integer, integer, bigint, text, interval);
DROP FUNCTION hagane_search_set_ready(integer, integer, bigint, text, boolean);
DROP FUNCTION hagane_search_claim(integer, integer, bigint, text, uuid, interval);
DROP FUNCTION hagane_search_live_nodes(interval);
DROP FUNCTION hagane_search_placement(interval);
DROP FUNCTION hagane_search_heartbeat(text, uuid, text, boolean);
DROP FUNCTION hagane_search_init(integer, integer);
DROP FUNCTION hagane_search_changed();
DROP FUNCTION hagane_search_shard(uuid, integer);
DROP TABLE search_changes;
DROP TABLE search_replicas;
DROP TABLE search_nodes;
DROP TABLE search_index;
