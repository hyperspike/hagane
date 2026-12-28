-- +goose Up
-- Deployments from outside tools, wait timers and custom protection rules
-- (docs/design/deployments.md), over 00125.
--
--   - Outside tools (Argo CD, Flux, scripts) make deployments and post
--     their statuses through the API, GitHub's shape. Such a deployment
--     has no run or job. It goes through its environment's protection as a
--     job's does: refused from a ref the environment doesn't take, and
--     waiting until its reviewers, timer and rules pass.
--   - Every deployment has statuses: a job's are written as it moves, an
--     outside one's are posted. A success makes the environment's earlier
--     successes inactive (GitHub's auto_inactive).
--   - An environment's wait timer holds a deployment for so many minutes
--     from when it's made.
--   - A protection rule is one of the org's bots, asked (an event to
--     webhooks) to approve or reject each deployment, by a deadline.
--   - Events: deployment.created, deployment_status.created and
--     deployment_protection_rule.requested.

ALTER TABLE environments ADD COLUMN wait_timer int NOT NULL DEFAULT 0 CHECK (wait_timer BETWEEN 0 AND 43200);

-- A bot that approves or rejects each deployment to the environment.
CREATE TABLE environment_protection_rules (
  environment_id  uuid NOT NULL REFERENCES environments ON DELETE CASCADE,
  bot_id          uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  timeout_minutes int NOT NULL DEFAULT 30 CHECK (timeout_minutes BETWEEN 1 AND 43200),
  created_at      timestamptz NOT NULL,
  PRIMARY KEY (environment_id, bot_id)
);

ALTER TABLE deployments ALTER COLUMN run_id DROP NOT NULL, ALTER COLUMN job_id DROP NOT NULL,
  ADD CONSTRAINT deployments_job CHECK ((run_id IS NULL) = (job_id IS NULL)),
  -- What it does (GitHub's task); not "task", which functions joining
  -- deployments name a parameter.
  ADD COLUMN deploy_task text NOT NULL DEFAULT 'deploy' CHECK (length(deploy_task) BETWEEN 1 AND 255),
  ADD COLUMN description text NOT NULL DEFAULT '' CHECK (length(description) <= 2000),
  ADD COLUMN payload     jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(payload) = 'object' AND octet_length(payload::text) <= 65536),
  ADD COLUMN transient   boolean NOT NULL DEFAULT false,
  ADD COLUMN production  boolean NOT NULL DEFAULT false,
  -- Its environment's wait timer: it waits until then.
  ADD COLUMN wait_until  timestamptz;
UPDATE deployments SET production = lower(environment) = 'production';
ALTER TABLE deployments DROP CONSTRAINT deployments_state_check, DROP CONSTRAINT deployments_reason_check,
  ADD CONSTRAINT deployments_state_check
    CHECK (state IN ('waiting', 'approved', 'rejected', 'running', 'success', 'failure', 'cancelled', 'error', 'inactive')),
  -- rule: a protection rule rejected it, or didn't answer in time.
  ADD CONSTRAINT deployments_reason_check CHECK (reason IN ('', 'reviewer', 'ref', 'timeout', 'rule'));
CREATE INDEX deployments_environment ON deployments (repo_id, lower(environment), id DESC);

-- A protection rule's answer for one deployment. The bot's login is kept
-- for the record; a check whose bot is gone times out.
CREATE TABLE deployment_checks (
  id            bigserial PRIMARY KEY,
  deployment_id bigint NOT NULL REFERENCES deployments ON DELETE CASCADE,
  bot_id        uuid REFERENCES principals ON DELETE SET NULL,
  bot_login     text NOT NULL,
  state         text NOT NULL CHECK (state IN ('pending', 'approved', 'rejected', 'timed_out')),
  comment       text NOT NULL DEFAULT '' CHECK (length(comment) <= 2000),
  deadline      timestamptz NOT NULL,
  created_at    timestamptz NOT NULL,
  answered_at   timestamptz
);
CREATE UNIQUE INDEX deployment_checks_bot ON deployment_checks (deployment_id, bot_id) WHERE bot_id IS NOT NULL;
CREATE INDEX deployment_checks_pending ON deployment_checks (deadline) WHERE state = 'pending';

CREATE TABLE deployment_statuses (
  id              bigserial PRIMARY KEY,
  enterprise_id   uuid NOT NULL REFERENCES enterprises,
  repo_id         uuid NOT NULL REFERENCES repos ON DELETE CASCADE,
  deployment_id   bigint NOT NULL REFERENCES deployments ON DELETE CASCADE,
  state           text NOT NULL CHECK (state IN ('waiting', 'queued', 'pending', 'in_progress', 'success', 'failure', 'error', 'inactive')),
  description     text NOT NULL DEFAULT '' CHECK (length(description) <= 2000),
  log_url         text NOT NULL DEFAULT '' CHECK (length(log_url) <= 2000),
  environment_url text NOT NULL DEFAULT '' CHECK (length(environment_url) <= 2000),
  creator_id      uuid REFERENCES principals ON DELETE SET NULL,
  created_at      timestamptz NOT NULL
);
CREATE INDEX deployment_statuses_deployment ON deployment_statuses (deployment_id, id DESC);

ALTER TABLE environment_protection_rules ENABLE ROW LEVEL SECURITY;
ALTER TABLE deployment_checks ENABLE ROW LEVEL SECURITY;
ALTER TABLE deployment_statuses ENABLE ROW LEVEL SECURITY;
CREATE POLICY deployment_statuses_read ON deployment_statuses FOR SELECT TO hagane_app
  USING ('repo.actions.read' = ANY(hagane_request_repo_perms(repo_id)));
GRANT SELECT ON deployment_statuses TO hagane_app;

-- +goose StatementBegin
-- A deployment as events carry it, GitHub's fields with Hagane's state.
CREATE FUNCTION hagane_deployment_json(d deployments) RETURNS jsonb
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT jsonb_build_object('id', d.id, 'environment', d.environment, 'task', d.deploy_task, 'ref', d.ref, 'sha', d.sha,
    'description', d.description, 'payload', d.payload, 'transient_environment', d.transient,
    'production_environment', d.production, 'state', d.state, 'reason', d.reason, 'url', d.url,
    'creator', (SELECT p.login FROM principals p WHERE p.id = d.creator_id),
    'run_number', (SELECT w.number FROM workflow_runs w WHERE w.id = d.run_id), 'job_id', d.job_id,
    'created_at', d.created_at, 'updated_at', d.updated_at)
$$;

CREATE FUNCTION hagane_deployment_status_json(s deployment_statuses, env text) RETURNS jsonb
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT jsonb_build_object('id', s.id, 'deployment_id', s.deployment_id, 'state', s.state, 'description', s.description,
    'environment', env, 'log_url', s.log_url, 'environment_url', s.environment_url,
    'creator', (SELECT p.login FROM principals p WHERE p.id = s.creator_id), 'created_at', s.created_at)
$$;

-- An event about a deployment, from whoever's request it is (Hagane's
-- worker when none), for who sees the repo's runs.
CREATE FUNCTION hagane_deployment_event(rid uuid, typ text, payload_ jsonb, now_at timestamptz) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  INSERT INTO events (enterprise_id, type, org_id, repo_id, perm, actor_id, actor_login, actor_kind, on_behalf_of, on_behalf_login, payload, at)
  SELECT r.enterprise_id, typ, r.org_id, r.id, 'repo.actions.read', p.id, coalesce(p.login, 'hagane'), coalesce(p.kind, 'bot'),
    p.on_behalf_of, coalesce(b.login, ''), payload_, now_at
  FROM repos r LEFT JOIN principals p ON p.id = hagane_current_principal() LEFT JOIN principals b ON b.id = p.on_behalf_of
  WHERE r.id = rid
$$;

-- Whether environment e takes deployments from ref (a full ref, or a
-- commit, which no pattern matches).
CREATE FUNCTION hagane_environment_takes(e environments, ref text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT cardinality(e.ref_patterns) = 0 OR EXISTS (SELECT 1 FROM unnest(e.ref_patterns) x, repos r
    WHERE r.id = e.repo_id AND hagane_ref_glob(x, ref, r.default_branch))
$$;

-- A deployment's statuses follow its state, but for an outside one's
-- that its poster writes (hagane.deployment_status names it); a success
-- makes the environment's earlier successes inactive, unless it's
-- transient or its poster said not to (hagane.deployment_keep_active).
CREATE FUNCTION hagane_deployment_changed() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE st text; descr text;
BEGIN
  IF TG_OP = 'INSERT' THEN
    PERFORM hagane_deployment_event(NEW.repo_id, 'deployment.created',
      jsonb_build_object('action', 'created', 'deployment', hagane_deployment_json(NEW)), NEW.created_at);
    IF NEW.job_id IS NULL AND NEW.state = 'approved' THEN
      RETURN NULL; -- GitHub's: none until its tool posts one
    END IF;
  END IF;
  IF coalesce(current_setting('hagane.deployment_status', true), '') <> NEW.id::text THEN
    st := CASE NEW.state WHEN 'waiting' THEN 'waiting' WHEN 'approved' THEN CASE WHEN NEW.job_id IS NULL THEN 'pending' ELSE 'queued' END
      WHEN 'running' THEN 'in_progress' WHEN 'rejected' THEN 'failure' WHEN 'cancelled' THEN 'error' ELSE NEW.state END;
    descr := CASE NEW.state
      WHEN 'waiting' THEN 'Waiting for the environment''s protection rules'
      WHEN 'approved' THEN CASE WHEN NEW.job_id IS NULL THEN 'Approved' ELSE 'Approved, waiting for a runner' END
      WHEN 'running' THEN 'Deploying'
      WHEN 'rejected' THEN CASE NEW.reason WHEN 'ref' THEN 'The environment doesn''t take deployments from ' || NEW.ref
        WHEN 'timeout' THEN 'Waited 30 days for a review' WHEN 'rule' THEN 'Rejected by a protection rule' ELSE 'Rejected' END
      WHEN 'cancelled' THEN 'Cancelled' WHEN 'inactive' THEN 'A later deployment replaced it' ELSE '' END;
    INSERT INTO deployment_statuses (enterprise_id, repo_id, deployment_id, state, description, environment_url, creator_id, created_at)
    VALUES (NEW.enterprise_id, NEW.repo_id, NEW.id, st, descr, NEW.url, hagane_current_principal(), NEW.updated_at);
  END IF;
  IF NEW.state = 'success' AND NOT NEW.transient
     AND coalesce(current_setting('hagane.deployment_keep_active', true), '') <> NEW.id::text THEN
    UPDATE deployments SET state = 'inactive', updated_at = NEW.updated_at
    WHERE repo_id = NEW.repo_id AND lower(environment) = lower(NEW.environment) AND id < NEW.id AND state = 'success';
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION hagane_deployment_status_added() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE d deployments;
BEGIN
  SELECT * INTO d FROM deployments WHERE id = NEW.deployment_id;
  PERFORM hagane_deployment_event(NEW.repo_id, 'deployment_status.created', jsonb_build_object('action', 'created',
    'deployment_status', hagane_deployment_status_json(NEW, d.environment), 'deployment', hagane_deployment_json(d)), NEW.created_at);
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER deployments_made AFTER INSERT ON deployments FOR EACH ROW EXECUTE FUNCTION hagane_deployment_changed();
CREATE TRIGGER deployments_state AFTER UPDATE OF state ON deployments
  FOR EACH ROW WHEN (OLD.state IS DISTINCT FROM NEW.state) EXECUTE FUNCTION hagane_deployment_changed();
CREATE TRIGGER deployment_statuses_added AFTER INSERT ON deployment_statuses
  FOR EACH ROW EXECUTE FUNCTION hagane_deployment_status_added();

-- +goose StatementBegin
-- Makes a deployment to environment e: rejected when e doesn't take ref;
-- waiting when e has reviewers, rules or a timer, each rule asked (an
-- event); else approved.
CREATE FUNCTION hagane_deployment_insert(e environments, ref_ text, sha_ text, url_ text, creator uuid, run bigint, job bigint,
                                         task_ text, descr text, payload_ jsonb, transient_ boolean, production_ boolean,
                                         now_at timestamptz) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE st text; rs text := ''; did bigint; d deployments; c record; w workflow_runs; o orgs; r repos;
BEGIN
  IF NOT hagane_environment_takes(e, ref_) THEN
    st := 'rejected';
    rs := 'ref';
  ELSIF e.wait_timer > 0 OR EXISTS (SELECT 1 FROM environment_reviewers v WHERE v.environment_id = e.id)
        OR EXISTS (SELECT 1 FROM environment_protection_rules x WHERE x.environment_id = e.id) THEN
    st := 'waiting';
  ELSE
    st := 'approved';
  END IF;
  INSERT INTO deployments (enterprise_id, repo_id, environment_id, environment, run_id, job_id, ref, sha, url, creator_id,
                           state, reason, deploy_task, description, payload, transient, production, wait_until, created_at, updated_at)
  VALUES (e.enterprise_id, e.repo_id, e.id, e.name, run, job, ref_, sha_, left(url_, 2000), creator, st, rs, task_, descr, payload_,
          transient_, production_, CASE WHEN st = 'waiting' AND e.wait_timer > 0 THEN now_at + make_interval(mins => e.wait_timer) END,
          now_at, now_at)
  RETURNING * INTO d;
  did := d.id;
  IF st = 'waiting' THEN
    SELECT * INTO r FROM repos WHERE id = e.repo_id;
    SELECT * INTO o FROM orgs WHERE id = r.org_id;
    SELECT * INTO w FROM workflow_runs WHERE id = run;
    FOR c IN INSERT INTO deployment_checks (deployment_id, bot_id, bot_login, state, deadline, created_at)
             SELECT did, p.id, p.login, 'pending', now_at + make_interval(mins => x.timeout_minutes), now_at
             FROM environment_protection_rules x JOIN principals p ON p.id = x.bot_id AND p.deleted_at IS NULL
             WHERE x.environment_id = e.id
             RETURNING bot_login, deadline LOOP
      PERFORM hagane_deployment_event(e.repo_id, 'deployment_protection_rule.requested', jsonb_build_object(
        'action', 'requested', 'environment', e.name, 'event', coalesce(w.event, 'deployment'), 'ref', ref_, 'sha', sha_,
        'rule', jsonb_build_object('bot', c.bot_login, 'deadline', c.deadline),
        'deployment_callback_path', '/api/v1/repos/' || o.login || '/' || r.name || '/deployments/' || did || '/protection-rule',
        'deployment', hagane_deployment_json(d)), now_at);
    END LOOP;
  END IF;
  RETURN did;
END $$;

-- 00125's, through hagane_deployment_insert: with its environment's timer
-- and rules.
CREATE OR REPLACE FUNCTION hagane_deployment_open(job bigint, now_at timestamptz) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE j workflow_jobs; w workflow_runs; e environments; did bigint;
BEGIN
  SELECT * INTO j FROM workflow_jobs WHERE id = job;
  SELECT * INTO e FROM environments WHERE id = j.environment_id;
  IF e.id IS NULL THEN
    RETURN NULL;
  END IF;
  SELECT * INTO w FROM workflow_runs WHERE id = j.run_id;
  did := hagane_deployment_insert(e, w.ref, w.sha, j.environment_url, w.actor_id, w.id, j.id, 'deploy', '', '{}', false,
    lower(e.name) = 'production', now_at);
  UPDATE workflow_jobs SET deployment_id = did WHERE id = job;
  RETURN did;
END $$;

-- Approves waiting deployment dep once its gates are clear: its timer has
-- run, the rules it asked (that are still its environment's) approved,
-- and (if its environment has reviewers now) a reviewer approved. Whether
-- it did.
CREATE FUNCTION hagane_deployment_advance(dep bigint, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE d deployments;
BEGIN
  SELECT * INTO d FROM deployments WHERE id = dep FOR UPDATE;
  IF d.state IS DISTINCT FROM 'waiting' OR d.wait_until > now_at
     -- a rule removed since it was asked no longer counts
     OR EXISTS (SELECT 1 FROM deployment_checks c WHERE c.deployment_id = dep AND c.state <> 'approved'
                AND EXISTS (SELECT 1 FROM environment_protection_rules x WHERE x.environment_id = d.environment_id AND x.bot_id = c.bot_id))
     OR (EXISTS (SELECT 1 FROM environment_reviewers v WHERE v.environment_id = d.environment_id)
         AND NOT EXISTS (SELECT 1 FROM deployment_reviews x WHERE x.deployment_id = dep AND x.state = 'approved')) THEN
    RETURN false;
  END IF;
  UPDATE deployments SET state = 'approved', updated_at = now_at WHERE id = dep;
  IF d.job_id IS NOT NULL THEN
    -- Its day in the queue for a runner starts now.
    UPDATE workflow_jobs SET queued_at = now_at WHERE id = d.job_id AND status = 'queued';
    PERFORM hagane_actions_bump(d.enterprise_id);
  END IF;
  RETURN true;
END $$;

-- 00125's, and first lets out the waiting deployments whose gates are
-- clear (a timer run out, a reviewer removed).
CREATE OR REPLACE FUNCTION hagane_deployments_settle(run bigint, now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE d record; n int := 0;
BEGIN
  UPDATE deployments SET state = 'rejected', reason = 'timeout', updated_at = now_at
  WHERE state = 'waiting' AND created_at < now_at - interval '30 days' AND (run IS NULL OR run_id = run);
  FOR d IN SELECT x.id FROM deployments x WHERE x.state = 'waiting' AND (x.wait_until IS NULL OR x.wait_until <= now_at)
           AND (run IS NULL OR x.run_id = run) ORDER BY x.id LIMIT 500 LOOP
    PERFORM hagane_deployment_advance(d.id, now_at);
  END LOOP;
  FOR d IN SELECT x.id, x.job_id, x.run_id, x.environment, x.reason, x.ref FROM deployments x
           JOIN workflow_jobs j ON j.id = x.job_id AND j.deployment_id = x.id
           WHERE x.state = 'rejected' AND j.status IN ('waiting', 'blocked', 'queued') AND (run IS NULL OR x.run_id = run)
           ORDER BY x.id FOR UPDATE OF j LOOP
    UPDATE workflow_jobs SET status = 'failure', error = CASE d.reason
        WHEN 'ref' THEN 'The environment ' || d.environment || ' doesn''t take deployments from ' || d.ref || '.'
        WHEN 'timeout' THEN 'The deployment to ' || d.environment || ' waited 30 days for a review.'
        WHEN 'rule' THEN 'The deployment to ' || d.environment || ' was rejected by its protection rules: ' ||
          coalesce((SELECT string_agg(c.bot_login || CASE c.state WHEN 'timed_out' THEN ' didn''t answer in time' ELSE ' rejected it' END,
                                      ', ' ORDER BY c.id)
                    FROM deployment_checks c WHERE c.deployment_id = d.id AND c.state IN ('rejected', 'timed_out')), 'one rejected it') || '.'
        ELSE 'The deployment to ' || d.environment || ' was rejected.' END
    WHERE id = d.job_id;
    PERFORM hagane_actions_status(d.job_id, now_at);
    PERFORM hagane_actions_release(d.run_id, now_at);
    n := n + 1;
  END LOOP;
  RETURN n;
END $$;

-- Times out protection rules that didn't answer by their deadlines,
-- rejecting their deployments; how many. Housekeeping's, not while the
-- maintenance mode refuses the bots' answers.
CREATE FUNCTION hagane_deployment_rules_expire(now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x record; n int := 0;
BEGIN
  PERFORM hagane_worker_only();
  FOR x IN SELECT c.id, c.deployment_id FROM deployment_checks c JOIN deployments d ON d.id = c.deployment_id
           WHERE c.state = 'pending' AND c.deadline <= now_at AND d.state = 'waiting'
           ORDER BY c.id LIMIT 500 FOR UPDATE OF c SKIP LOCKED LOOP
    UPDATE deployment_checks SET state = 'timed_out', answered_at = now_at WHERE id = x.id;
    UPDATE deployments SET state = 'rejected', reason = 'rule', updated_at = now_at WHERE id = x.deployment_id AND state = 'waiting';
    n := n + 1;
  END LOOP;
  RETURN n;
END $$;
-- +goose StatementEnd

-- ---- The API ----

DROP FUNCTION hagane_environments(uuid, text);
-- +goose StatementBegin
-- 00125's, with the wait timer and the protection rules.
CREATE FUNCTION hagane_environments(repo uuid, env text)
RETURNS TABLE (id uuid, name text, prevent_self_review boolean, ref_patterns text[], reviewers jsonb, wait_timer int,
               protection_rules jsonb, created_at timestamptz, updated_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT e.id, e.name, e.prevent_self_review, e.ref_patterns,
    coalesce((SELECT jsonb_agg(x ORDER BY x->>'kind', x->>'name') FROM (
      SELECT jsonb_build_object('kind', 'user', 'name', p.login) AS x FROM environment_reviewers v
        JOIN principals p ON p.id = v.principal_id WHERE v.environment_id = e.id
      UNION ALL
      SELECT jsonb_build_object('kind', 'team', 'name', t.slug) FROM environment_reviewers v
        JOIN teams t ON t.id = v.team_id WHERE v.environment_id = e.id) y), '[]'),
    e.wait_timer,
    coalesce((SELECT jsonb_agg(jsonb_build_object('bot', p.login, 'timeout_minutes', x.timeout_minutes) ORDER BY lower(p.login))
              FROM environment_protection_rules x JOIN principals p ON p.id = x.bot_id WHERE x.environment_id = e.id), '[]'),
    e.created_at, e.updated_at
  FROM environments e
  WHERE e.repo_id = repo AND (env = '' OR lower(e.name) = lower(env))
    AND 'repo.actions.read' = ANY(hagane_request_repo_perms(repo))
  ORDER BY lower(e.name)
$$;
-- +goose StatementEnd

DROP FUNCTION hagane_put_environment(uuid, text, boolean, text[], text[], text[], timestamptz);
-- +goose StatementBegin
-- 00125's, with the wait timer (minutes) and the protection rules: bots
-- (by login) of the repo's org, or its enterprise's, who can read the
-- repo, each with a timeout. '' or a problem: forbidden, user:<login>,
-- team:<slug>, bot:<login>.
CREATE FUNCTION hagane_put_environment(repo uuid, env text, prevent_self boolean, patterns text[], users text[], teams_ text[],
                                       wait int, bots text[], timeouts int[], now_at timestamptz, OUT problem text, OUT made boolean)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r repos; eid uuid; u text; pid uuid; tid uuid; i int;
BEGIN
  problem := ''; made := false;
  SELECT * INTO r FROM repos WHERE id = repo AND deleted_at IS NULL;
  IF r.id IS NULL OR NOT 'repo.environments.write' = ANY(hagane_request_repo_perms(repo)) THEN
    problem := 'forbidden';
    RETURN;
  END IF;
  SELECT e.id INTO eid FROM environments e WHERE e.repo_id = repo AND lower(e.name) = lower(btrim(env)) FOR UPDATE;
  IF eid IS NULL THEN
    INSERT INTO environments (enterprise_id, repo_id, name, prevent_self_review, ref_patterns, wait_timer, created_at, updated_at, updated_by)
    VALUES (r.enterprise_id, repo, btrim(env), prevent_self, patterns, wait, now_at, now_at, hagane_current_principal())
    RETURNING id INTO eid;
    made := true;
  ELSE
    UPDATE environments SET prevent_self_review = prevent_self, ref_patterns = patterns, wait_timer = wait, updated_at = now_at,
      updated_by = hagane_current_principal() WHERE id = eid;
    DELETE FROM environment_reviewers WHERE environment_id = eid;
    DELETE FROM environment_protection_rules WHERE environment_id = eid;
  END IF;
  FOREACH u IN ARRAY users LOOP
    SELECT p.id INTO pid FROM principals p WHERE lower(p.login) = lower(u) AND p.kind = 'user' AND p.deleted_at IS NULL;
    IF pid IS NULL OR NOT 'repo.actions.read' = ANY(coalesce(hagane_principal_repo_perms(pid, repo), '{}')) THEN
      problem := 'user:' || u;
      RETURN;
    END IF;
    INSERT INTO environment_reviewers (environment_id, principal_id) VALUES (eid, pid) ON CONFLICT DO NOTHING;
  END LOOP;
  FOREACH u IN ARRAY teams_ LOOP
    SELECT t.id INTO tid FROM teams t WHERE t.org_id = r.org_id AND t.slug = lower(u) AND t.deleted_at IS NULL;
    IF tid IS NULL THEN
      problem := 'team:' || u;
      RETURN;
    END IF;
    INSERT INTO environment_reviewers (environment_id, team_id) VALUES (eid, tid) ON CONFLICT DO NOTHING;
  END LOOP;
  FOR i IN 1 .. coalesce(cardinality(bots), 0) LOOP
    SELECT p.id INTO pid FROM principals p WHERE lower(p.login) = lower(bots[i]) AND p.kind = 'bot' AND p.deleted_at IS NULL
      AND p.enterprise_id = r.enterprise_id AND (p.org_id = r.org_id OR p.org_id IS NULL);
    IF pid IS NULL OR NOT 'repo.actions.read' = ANY(coalesce(hagane_principal_repo_perms(pid, repo), '{}')) THEN
      problem := 'bot:' || bots[i];
      RETURN;
    END IF;
    INSERT INTO environment_protection_rules (environment_id, bot_id, timeout_minutes, created_at)
    VALUES (eid, pid, coalesce(timeouts[i], 30), now_at) ON CONFLICT DO NOTHING;
  END LOOP;
  -- Its waiting deployments wait by its timer as it is now, and a reviewer
  -- or rule removed may let one go.
  UPDATE deployments SET wait_until = CASE WHEN wait > 0 THEN created_at + make_interval(mins => wait) END
  WHERE environment_id = eid AND state = 'waiting';
  PERFORM hagane_deployment_advance(d.id, now_at) FROM deployments d WHERE d.environment_id = eid AND d.state = 'waiting';
END $$;
-- +goose StatementEnd

DROP FUNCTION hagane_deployments(uuid, text, bigint, bigint, int);
-- +goose StatementBegin
-- 00125's, with outside deployments (no run or job), and each one's
-- protection rules' answers and wait.
CREATE FUNCTION hagane_deployments(repo uuid, env text, dep bigint, before bigint, lim int)
RETURNS TABLE (id bigint, environment text, run_number bigint, job_id bigint, job_name text, ref text, sha text, url text,
               creator text, state text, reason text, reviews jsonb, checks jsonb, task text, description text, payload jsonb,
               transient boolean, production boolean, wait_until timestamptz, created_at timestamptz, updated_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT d.id, d.environment, w.number, d.job_id, j.name, d.ref, d.sha, d.url, coalesce(p.login, ''), d.state, d.reason,
    coalesce((SELECT jsonb_agg(jsonb_build_object('reviewer', coalesce(q.login, ''), 'state', v.state, 'comment', v.comment,
                                                  'created_at', v.created_at) ORDER BY v.created_at)
              FROM deployment_reviews v LEFT JOIN principals q ON q.id = v.reviewer_id WHERE v.deployment_id = d.id), '[]'),
    coalesce((SELECT jsonb_agg(jsonb_build_object('bot', c.bot_login, 'state', c.state, 'comment', c.comment, 'deadline', c.deadline,
                                                  'answered_at', c.answered_at) ORDER BY c.id)
              FROM deployment_checks c WHERE c.deployment_id = d.id), '[]'),
    d.deploy_task, d.description, d.payload, d.transient, d.production, d.wait_until, d.created_at, d.updated_at
  FROM deployments d LEFT JOIN workflow_runs w ON w.id = d.run_id LEFT JOIN workflow_jobs j ON j.id = d.job_id
    LEFT JOIN principals p ON p.id = d.creator_id
  WHERE d.repo_id = repo AND (env = '' OR lower(d.environment) = lower(env)) AND (dep = 0 OR d.id = dep)
    AND (before = 0 OR d.id < before) AND 'repo.actions.read' = ANY(hagane_request_repo_perms(repo))
  ORDER BY d.id DESC LIMIT lim
$$;

-- 00125's, but an approval waits for the rest of the gates (the timer,
-- the rules), and an outside deployment's self-review is its maker's.
-- '' or a problem: not_found, not_waiting, not_a_person, not_a_reviewer,
-- self_review, approved (already, waiting for the rest).
CREATE OR REPLACE FUNCTION hagane_review_deployment(repo uuid, dep bigint, approve boolean, comment_ text, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); who principals; d deployments; e environments; actor principals;
BEGIN
  IF NOT 'repo.actions.read' = ANY(hagane_request_repo_perms(repo)) THEN
    RETURN 'not_found';
  END IF;
  SELECT * INTO d FROM deployments x WHERE x.id = dep AND x.repo_id = repo FOR UPDATE;
  IF d.id IS NULL THEN
    RETURN 'not_found';
  END IF;
  IF d.state <> 'waiting' THEN
    RETURN 'not_waiting';
  END IF;
  SELECT * INTO who FROM principals WHERE id = me;
  IF who.kind IS DISTINCT FROM 'user' THEN
    RETURN 'not_a_person';
  END IF;
  SELECT * INTO e FROM environments WHERE id = d.environment_id;
  IF NOT EXISTS (SELECT 1 FROM environment_reviewers v WHERE v.environment_id = e.id
                   AND (v.principal_id = me OR (v.team_id IS NOT NULL AND me IN (SELECT hagane_team_people(ARRAY[v.team_id]))))) THEN
    RETURN 'not_a_reviewer';
  END IF;
  SELECT * INTO actor FROM principals
  WHERE id = CASE WHEN d.run_id IS NOT NULL THEN (SELECT w.actor_id FROM workflow_runs w WHERE w.id = d.run_id) ELSE d.creator_id END;
  IF approve AND e.prevent_self_review AND (actor.id = me OR actor.on_behalf_of = me) THEN
    RETURN 'self_review';
  END IF;
  IF approve AND EXISTS (SELECT 1 FROM deployment_reviews x WHERE x.deployment_id = dep AND x.state = 'approved') THEN
    RETURN 'approved';
  END IF;
  INSERT INTO deployment_reviews (deployment_id, reviewer_id, state, comment, created_at)
  VALUES (dep, me, CASE WHEN approve THEN 'approved' ELSE 'rejected' END, left(comment_, 2000), now_at);
  IF approve THEN
    PERFORM hagane_deployment_advance(dep, now_at);
  ELSE
    UPDATE deployments SET state = 'rejected', reason = 'reviewer', updated_at = now_at WHERE id = dep;
    IF d.run_id IS NOT NULL THEN
      PERFORM hagane_deployments_settle(d.run_id, now_at);
    END IF;
  END IF;
  RETURN '';
END $$;

-- A protection rule's answer, from its bot. '' or a problem: not_found,
-- not_a_rule (the caller is no rule of it), not_waiting (it, or the
-- rule's check, isn't).
CREATE FUNCTION hagane_answer_deployment_rule(repo uuid, dep bigint, approve boolean, comment_ text, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); d deployments; c deployment_checks;
BEGIN
  IF me IS NULL OR NOT 'repo.actions.read' = ANY(hagane_request_repo_perms(repo)) THEN
    RETURN 'not_found';
  END IF;
  SELECT * INTO d FROM deployments x WHERE x.id = dep AND x.repo_id = repo FOR UPDATE;
  IF d.id IS NULL THEN
    RETURN 'not_found';
  END IF;
  SELECT * INTO c FROM deployment_checks x WHERE x.deployment_id = dep AND x.bot_id = me FOR UPDATE;
  IF c.id IS NULL THEN
    RETURN 'not_a_rule';
  END IF;
  IF d.state <> 'waiting' OR c.state <> 'pending' THEN
    RETURN 'not_waiting';
  END IF;
  UPDATE deployment_checks SET state = CASE WHEN approve THEN 'approved' ELSE 'rejected' END, comment = left(comment_, 2000),
    answered_at = now_at WHERE id = c.id;
  IF approve THEN
    PERFORM hagane_deployment_advance(dep, now_at);
  ELSE
    UPDATE deployments SET state = 'rejected', reason = 'rule', updated_at = now_at WHERE id = dep;
    IF d.run_id IS NOT NULL THEN
      PERFORM hagane_deployments_settle(d.run_id, now_at);
    END IF;
  END IF;
  RETURN '';
END $$;

-- An outside tool's deployment of ref (a full ref, or a commit) at sha to
-- env, made (unprotected) if the repo has none by that name. Its id, or
-- a problem: forbidden, ref (env doesn't take it).
CREATE FUNCTION hagane_create_deployment(repo uuid, env text, ref_ text, sha_ text, task_ text, descr text, payload_ jsonb,
                                         transient_ boolean, production_ boolean, now_at timestamptz, OUT id bigint, OUT problem text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r repos; e environments;
BEGIN
  problem := '';
  SELECT * INTO r FROM repos x WHERE x.id = repo AND x.deleted_at IS NULL;
  IF r.id IS NULL OR NOT 'repo.deployments.write' = ANY(hagane_request_repo_perms(repo)) THEN
    problem := 'forbidden';
    RETURN;
  END IF;
  SELECT * INTO e FROM environments x WHERE x.repo_id = repo AND lower(x.name) = lower(btrim(env));
  IF e.id IS NULL THEN
    INSERT INTO environments (enterprise_id, repo_id, name, created_at, updated_at, updated_by)
    VALUES (r.enterprise_id, repo, btrim(env), now_at, now_at, hagane_current_principal())
    ON CONFLICT (repo_id, lower(name)) DO NOTHING;
    SELECT * INTO e FROM environments x WHERE x.repo_id = repo AND lower(x.name) = lower(btrim(env));
  END IF;
  IF NOT hagane_environment_takes(e, ref_) THEN
    problem := 'ref';
    RETURN;
  END IF;
  id := hagane_deployment_insert(e, ref_, sha_, '', hagane_current_principal(), NULL, NULL, task_, descr, payload_, transient_,
    production_, now_at);
END $$;

-- A status of an outside deployment, from its tool; the deployment takes
-- its state (queued and pending: approved). Its id, or a problem:
-- forbidden, not_found, job (a job's deployment's statuses are the job's),
-- not_approved (it waits, or was rejected).
CREATE FUNCTION hagane_create_deployment_status(repo uuid, dep bigint, state_ text, descr text, log_url_ text, env_url text,
                                                auto_inactive boolean, now_at timestamptz, OUT id bigint, OUT problem text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE d deployments;
BEGIN
  problem := '';
  IF NOT 'repo.actions.read' = ANY(hagane_request_repo_perms(repo)) THEN
    problem := 'not_found';
    RETURN;
  END IF;
  IF NOT 'repo.deployments.write' = ANY(hagane_request_repo_perms(repo)) THEN
    problem := 'forbidden';
    RETURN;
  END IF;
  SELECT * INTO d FROM deployments x WHERE x.id = dep AND x.repo_id = repo FOR UPDATE;
  IF d.id IS NULL THEN
    problem := 'not_found';
    RETURN;
  END IF;
  IF d.job_id IS NOT NULL THEN
    problem := 'job';
    RETURN;
  END IF;
  IF d.state IN ('waiting', 'rejected') THEN
    problem := 'not_approved';
    RETURN;
  END IF;
  PERFORM set_config('hagane.deployment_status', dep::text, true);
  PERFORM set_config('hagane.deployment_keep_active', CASE WHEN auto_inactive THEN '' ELSE dep::text END, true);
  UPDATE deployments SET state = CASE state_ WHEN 'queued' THEN 'approved' WHEN 'pending' THEN 'approved'
      WHEN 'in_progress' THEN 'running' ELSE state_ END,
    url = coalesce(nullif(env_url, ''), url), updated_at = now_at
  WHERE deployments.id = dep;
  PERFORM set_config('hagane.deployment_status', '', true);
  PERFORM set_config('hagane.deployment_keep_active', '', true);
  INSERT INTO deployment_statuses (enterprise_id, repo_id, deployment_id, state, description, log_url, environment_url, creator_id, created_at)
  VALUES (d.enterprise_id, d.repo_id, dep, state_, descr, log_url_, env_url, hagane_current_principal(), now_at)
  RETURNING deployment_statuses.id INTO id;
END $$;

-- A deployment's statuses, newest first, for who sees the repo's runs.
CREATE FUNCTION hagane_deployment_statuses(repo uuid, dep bigint, before bigint, lim int)
RETURNS TABLE (id bigint, state text, description text, log_url text, environment_url text, creator text, created_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.state, s.description, s.log_url, s.environment_url, coalesce(p.login, ''), s.created_at
  FROM deployment_statuses s LEFT JOIN principals p ON p.id = s.creator_id
  WHERE s.repo_id = repo AND s.deployment_id = dep AND (before = 0 OR s.id < before)
    AND 'repo.actions.read' = ANY(hagane_request_repo_perms(repo))
  ORDER BY s.id DESC LIMIT lim
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_deployment_json(deployments), hagane_deployment_status_json(deployment_statuses, text),
  hagane_deployment_event(uuid, text, jsonb, timestamptz), hagane_environment_takes(environments, text),
  hagane_deployment_changed(), hagane_deployment_status_added(),
  hagane_deployment_insert(environments, text, text, text, uuid, bigint, bigint, text, text, jsonb, boolean, boolean, timestamptz),
  hagane_deployment_advance(bigint, timestamptz), hagane_deployment_rules_expire(timestamptz),
  hagane_environments(uuid, text),
  hagane_put_environment(uuid, text, boolean, text[], text[], text[], int, text[], int[], timestamptz),
  hagane_deployments(uuid, text, bigint, bigint, int),
  hagane_answer_deployment_rule(uuid, bigint, boolean, text, timestamptz),
  hagane_create_deployment(uuid, text, text, text, text, text, jsonb, boolean, boolean, timestamptz),
  hagane_create_deployment_status(uuid, bigint, text, text, text, text, boolean, timestamptz),
  hagane_deployment_statuses(uuid, bigint, bigint, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_deployment_rules_expire(timestamptz), hagane_environments(uuid, text),
  hagane_put_environment(uuid, text, boolean, text[], text[], text[], int, text[], int[], timestamptz),
  hagane_deployments(uuid, text, bigint, bigint, int),
  hagane_answer_deployment_rule(uuid, bigint, boolean, text, timestamptz),
  hagane_create_deployment(uuid, text, text, text, text, text, jsonb, boolean, boolean, timestamptz),
  hagane_create_deployment_status(uuid, bigint, text, text, text, text, boolean, timestamptz),
  hagane_deployment_statuses(uuid, bigint, bigint, int) TO hagane_app;

-- +goose StatementBegin
-- 00274's, with the deployments' events in GitHub's format.
CREATE OR REPLACE FUNCTION hagane_webhook_translates(fmt text, typ text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT fmt = 'hagane'
    OR fmt = 'slack' AND typ IN (
      'push.created', 'push.updated', 'pull.opened', 'pull.closed', 'pull.reopened', 'pull.merged', 'pull.ready_for_review',
      'issue.opened', 'issue.closed', 'issue.reopened', 'issue_comment.created', 'pull_review.submitted',
      'release.published', 'workflow_run.completed')
    OR fmt IN ('github', 'gitea') AND typ IN (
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
      'project_item.deleted', 'project_item.converted', 'project_item.reordered',
      'deployment.created', 'deployment_status.created', 'deployment_protection_rule.requested')
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_webhook_translates(fmt text, typ text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT fmt = 'hagane'
    OR fmt = 'slack' AND typ IN (
      'push.created', 'push.updated', 'pull.opened', 'pull.closed', 'pull.reopened', 'pull.merged', 'pull.ready_for_review',
      'issue.opened', 'issue.closed', 'issue.reopened', 'issue_comment.created', 'pull_review.submitted',
      'release.published', 'workflow_run.completed')
    OR fmt IN ('github', 'gitea') AND typ IN (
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
DROP FUNCTION hagane_deployment_statuses(uuid, bigint, bigint, int);
DROP FUNCTION hagane_create_deployment_status(uuid, bigint, text, text, text, text, boolean, timestamptz);
DROP FUNCTION hagane_create_deployment(uuid, text, text, text, text, text, jsonb, boolean, boolean, timestamptz);
DROP FUNCTION hagane_answer_deployment_rule(uuid, bigint, boolean, text, timestamptz);
DROP FUNCTION hagane_deployments(uuid, text, bigint, bigint, int);
DROP FUNCTION hagane_put_environment(uuid, text, boolean, text[], text[], text[], int, text[], int[], timestamptz);
DROP FUNCTION hagane_environments(uuid, text);
DROP FUNCTION hagane_deployment_rules_expire(timestamptz);
-- +goose StatementBegin
CREATE FUNCTION hagane_environments(repo uuid, env text)
RETURNS TABLE (id uuid, name text, prevent_self_review boolean, ref_patterns text[], reviewers jsonb,
               created_at timestamptz, updated_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT e.id, e.name, e.prevent_self_review, e.ref_patterns,
    coalesce((SELECT jsonb_agg(x ORDER BY x->>'kind', x->>'name') FROM (
      SELECT jsonb_build_object('kind', 'user', 'name', p.login) AS x FROM environment_reviewers v
        JOIN principals p ON p.id = v.principal_id WHERE v.environment_id = e.id
      UNION ALL
      SELECT jsonb_build_object('kind', 'team', 'name', t.slug) FROM environment_reviewers v
        JOIN teams t ON t.id = v.team_id WHERE v.environment_id = e.id) y), '[]'),
    e.created_at, e.updated_at
  FROM environments e
  WHERE e.repo_id = repo AND (env = '' OR lower(e.name) = lower(env))
    AND 'repo.actions.read' = ANY(hagane_request_repo_perms(repo))
  ORDER BY lower(e.name)
$$;

CREATE FUNCTION hagane_put_environment(repo uuid, env text, prevent_self boolean, patterns text[], users text[], teams_ text[],
                                       now_at timestamptz, OUT problem text, OUT made boolean)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r repos; eid uuid; u text; pid uuid; tid uuid;
BEGIN
  problem := ''; made := false;
  SELECT * INTO r FROM repos WHERE id = repo AND deleted_at IS NULL;
  IF r.id IS NULL OR NOT 'repo.environments.write' = ANY(hagane_request_repo_perms(repo)) THEN
    problem := 'forbidden';
    RETURN;
  END IF;
  SELECT e.id INTO eid FROM environments e WHERE e.repo_id = repo AND lower(e.name) = lower(btrim(env)) FOR UPDATE;
  IF eid IS NULL THEN
    INSERT INTO environments (enterprise_id, repo_id, name, prevent_self_review, ref_patterns, created_at, updated_at, updated_by)
    VALUES (r.enterprise_id, repo, btrim(env), prevent_self, patterns, now_at, now_at, hagane_current_principal())
    RETURNING id INTO eid;
    made := true;
  ELSE
    UPDATE environments SET prevent_self_review = prevent_self, ref_patterns = patterns, updated_at = now_at,
      updated_by = hagane_current_principal() WHERE id = eid;
    DELETE FROM environment_reviewers WHERE environment_id = eid;
  END IF;
  FOREACH u IN ARRAY users LOOP
    SELECT p.id INTO pid FROM principals p WHERE lower(p.login) = lower(u) AND p.kind = 'user' AND p.deleted_at IS NULL;
    IF pid IS NULL OR NOT 'repo.actions.read' = ANY(coalesce(hagane_principal_repo_perms(pid, repo), '{}')) THEN
      problem := 'user:' || u;
      RETURN;
    END IF;
    INSERT INTO environment_reviewers (environment_id, principal_id) VALUES (eid, pid) ON CONFLICT DO NOTHING;
  END LOOP;
  FOREACH u IN ARRAY teams_ LOOP
    SELECT t.id INTO tid FROM teams t WHERE t.org_id = r.org_id AND t.slug = lower(u) AND t.deleted_at IS NULL;
    IF tid IS NULL THEN
      problem := 'team:' || u;
      RETURN;
    END IF;
    INSERT INTO environment_reviewers (environment_id, team_id) VALUES (eid, tid) ON CONFLICT DO NOTHING;
  END LOOP;
END $$;

CREATE FUNCTION hagane_deployments(repo uuid, env text, dep bigint, before bigint, lim int)
RETURNS TABLE (id bigint, environment text, run_number bigint, job_id bigint, job_name text, ref text, sha text, url text,
               creator text, state text, reason text, reviews jsonb, created_at timestamptz, updated_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT d.id, d.environment, w.number, d.job_id, j.name, d.ref, d.sha, d.url, coalesce(p.login, ''), d.state, d.reason,
    coalesce((SELECT jsonb_agg(jsonb_build_object('reviewer', coalesce(q.login, ''), 'state', v.state, 'comment', v.comment,
                                                  'created_at', v.created_at) ORDER BY v.created_at)
              FROM deployment_reviews v LEFT JOIN principals q ON q.id = v.reviewer_id WHERE v.deployment_id = d.id), '[]'),
    d.created_at, d.updated_at
  FROM deployments d JOIN workflow_runs w ON w.id = d.run_id JOIN workflow_jobs j ON j.id = d.job_id
    LEFT JOIN principals p ON p.id = d.creator_id
  WHERE d.repo_id = repo AND (env = '' OR lower(d.environment) = lower(env)) AND (dep = 0 OR d.id = dep)
    AND (before = 0 OR d.id < before) AND 'repo.actions.read' = ANY(hagane_request_repo_perms(repo))
  ORDER BY d.id DESC LIMIT lim
$$;

CREATE OR REPLACE FUNCTION hagane_review_deployment(repo uuid, dep bigint, approve boolean, comment_ text, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); who principals; d deployments; e environments; w workflow_runs; actor principals;
BEGIN
  IF NOT 'repo.actions.read' = ANY(hagane_request_repo_perms(repo)) THEN
    RETURN 'not_found';
  END IF;
  SELECT * INTO d FROM deployments x WHERE x.id = dep AND x.repo_id = repo FOR UPDATE;
  IF d.id IS NULL THEN
    RETURN 'not_found';
  END IF;
  IF d.state <> 'waiting' THEN
    RETURN 'not_waiting';
  END IF;
  SELECT * INTO who FROM principals WHERE id = me;
  IF who.kind IS DISTINCT FROM 'user' THEN
    RETURN 'not_a_person';
  END IF;
  SELECT * INTO e FROM environments WHERE id = d.environment_id;
  IF NOT EXISTS (SELECT 1 FROM environment_reviewers v WHERE v.environment_id = e.id
                   AND (v.principal_id = me OR (v.team_id IS NOT NULL AND me IN (SELECT hagane_team_people(ARRAY[v.team_id]))))) THEN
    RETURN 'not_a_reviewer';
  END IF;
  SELECT * INTO w FROM workflow_runs WHERE id = d.run_id;
  SELECT * INTO actor FROM principals WHERE id = w.actor_id;
  IF approve AND e.prevent_self_review AND (actor.id = me OR actor.on_behalf_of = me) THEN
    RETURN 'self_review';
  END IF;
  INSERT INTO deployment_reviews (deployment_id, reviewer_id, state, comment, created_at)
  VALUES (dep, me, CASE WHEN approve THEN 'approved' ELSE 'rejected' END, left(comment_, 2000), now_at);
  IF approve THEN
    UPDATE deployments SET state = 'approved', updated_at = now_at WHERE id = dep;
    UPDATE workflow_jobs SET queued_at = now_at WHERE id = d.job_id AND status = 'queued';
    PERFORM hagane_actions_bump(d.enterprise_id);
  ELSE
    UPDATE deployments SET state = 'rejected', reason = 'reviewer', updated_at = now_at WHERE id = dep;
    PERFORM hagane_deployments_settle(d.run_id, now_at);
  END IF;
  RETURN '';
END $$;

CREATE OR REPLACE FUNCTION hagane_deployments_settle(run bigint, now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE d record; n int := 0;
BEGIN
  UPDATE deployments SET state = 'rejected', reason = 'timeout', updated_at = now_at
  WHERE state = 'waiting' AND created_at < now_at - interval '30 days' AND (run IS NULL OR run_id = run);
  FOR d IN SELECT x.id, x.job_id, x.run_id, x.environment, x.reason, x.ref FROM deployments x
           JOIN workflow_jobs j ON j.id = x.job_id AND j.deployment_id = x.id
           WHERE x.state = 'rejected' AND j.status IN ('waiting', 'blocked', 'queued') AND (run IS NULL OR x.run_id = run)
           ORDER BY x.id FOR UPDATE OF j LOOP
    UPDATE workflow_jobs SET status = 'failure', error = CASE d.reason
        WHEN 'ref' THEN 'The environment ' || d.environment || ' doesn''t take deployments from ' || d.ref || '.'
        WHEN 'timeout' THEN 'The deployment to ' || d.environment || ' waited 30 days for a review.'
        ELSE 'The deployment to ' || d.environment || ' was rejected.' END
    WHERE id = d.job_id;
    PERFORM hagane_actions_status(d.job_id, now_at);
    PERFORM hagane_actions_release(d.run_id, now_at);
    n := n + 1;
  END LOOP;
  RETURN n;
END $$;

CREATE OR REPLACE FUNCTION hagane_deployment_open(job bigint, now_at timestamptz) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE j workflow_jobs; w workflow_runs; e environments; r repos; ok boolean; st text; rs text := ''; did bigint;
BEGIN
  SELECT * INTO j FROM workflow_jobs WHERE id = job;
  SELECT * INTO e FROM environments WHERE id = j.environment_id;
  IF e.id IS NULL THEN
    RETURN NULL;
  END IF;
  SELECT * INTO w FROM workflow_runs WHERE id = j.run_id;
  SELECT * INTO r FROM repos WHERE id = w.repo_id;
  ok := cardinality(e.ref_patterns) = 0
     OR EXISTS (SELECT 1 FROM unnest(e.ref_patterns) x WHERE hagane_ref_glob(x, w.ref, r.default_branch));
  IF NOT ok THEN
    st := 'rejected';
    rs := 'ref';
  ELSIF EXISTS (SELECT 1 FROM environment_reviewers v WHERE v.environment_id = e.id) THEN
    st := 'waiting';
  ELSE
    st := 'approved';
  END IF;
  INSERT INTO deployments (enterprise_id, repo_id, environment_id, environment, run_id, job_id, ref, sha, url, creator_id,
                           state, reason, created_at, updated_at)
  VALUES (w.enterprise_id, w.repo_id, e.id, e.name, w.id, j.id, w.ref, w.sha, j.environment_url, w.actor_id, st, rs, now_at, now_at)
  RETURNING id INTO did;
  UPDATE workflow_jobs SET deployment_id = did WHERE id = job;
  RETURN did;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_environments(uuid, text), hagane_put_environment(uuid, text, boolean, text[], text[], text[], timestamptz),
  hagane_deployments(uuid, text, bigint, bigint, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_environments(uuid, text), hagane_put_environment(uuid, text, boolean, text[], text[], text[], timestamptz),
  hagane_deployments(uuid, text, bigint, bigint, int) TO hagane_app;
DROP FUNCTION hagane_deployment_advance(bigint, timestamptz);
DROP FUNCTION hagane_deployment_insert(environments, text, text, text, uuid, bigint, bigint, text, text, jsonb, boolean, boolean, timestamptz);
DROP TRIGGER deployment_statuses_added ON deployment_statuses;
DROP TRIGGER deployments_state ON deployments;
DROP TRIGGER deployments_made ON deployments;
DROP FUNCTION hagane_deployment_status_added();
DROP FUNCTION hagane_deployment_changed();
DROP FUNCTION hagane_environment_takes(environments, text);
DROP FUNCTION hagane_deployment_event(uuid, text, jsonb, timestamptz);
DROP FUNCTION hagane_deployment_status_json(deployment_statuses, text);
DROP FUNCTION hagane_deployment_json(deployments);
DROP TABLE deployment_statuses;
DROP TABLE deployment_checks;
DELETE FROM deployments WHERE job_id IS NULL;
UPDATE deployments SET state = 'success' WHERE state = 'inactive';
UPDATE deployments SET state = 'failure' WHERE state = 'error';
UPDATE deployments SET reason = 'reviewer' WHERE reason = 'rule';
DROP INDEX deployments_environment;
ALTER TABLE deployments DROP CONSTRAINT deployments_state_check, DROP CONSTRAINT deployments_reason_check,
  ADD CONSTRAINT deployments_state_check CHECK (state IN ('waiting', 'approved', 'rejected', 'running', 'success', 'failure', 'cancelled')),
  ADD CONSTRAINT deployments_reason_check CHECK (reason IN ('', 'reviewer', 'ref', 'timeout')),
  DROP CONSTRAINT deployments_job, DROP COLUMN wait_until, DROP COLUMN production, DROP COLUMN transient, DROP COLUMN payload,
  DROP COLUMN description, DROP COLUMN deploy_task, ALTER COLUMN run_id SET NOT NULL, ALTER COLUMN job_id SET NOT NULL;
DROP TABLE environment_protection_rules;
ALTER TABLE environments DROP COLUMN wait_timer;
