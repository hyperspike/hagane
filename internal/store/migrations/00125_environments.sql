-- +goose Up
-- Protected environments and deployment approvals. A repo's environments
-- (production, staging) are where its jobs deploy: a job names one
-- (environment: in its workflow) and is then a deployment to it. An
-- environment may say
--   - who must approve a deployment (people, or teams' people: any one of
--     them), and that whoever started the run can't approve it;
--   - from which refs it may be deployed (globs over the ref, as rulesets'
--     patterns; a bare name is a branch);
-- and has secrets and variables of its own, over the repo's and org's,
-- which only its deployments' jobs get.
--
-- A deployment waits until a reviewer approves it: until then its job may
-- be queued, but no runner takes it. A rejected one, one from a ref the
-- environment doesn't allow, or one that waited 30 days fails its job. An
-- environment a workflow names that doesn't exist is made, unprotected,
-- as GitHub does. A job's OIDC subject names its environment
-- (repo:o/r:environment:production), so a cloud can trust only approved
-- deployments. Only people review: not agents, bots or tokens acting for
-- an agent, and with self-review prevented, not the person an agent's run
-- acts for either.

CREATE TABLE environments (
  id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id       uuid NOT NULL REFERENCES enterprises,
  repo_id             uuid NOT NULL REFERENCES repos ON DELETE CASCADE,
  name                text NOT NULL CHECK (name ~ '^[^\s,/\\\x01-\x1f][^,\\\x01-\x1f]{0,254}$' AND name = btrim(name)),
  prevent_self_review boolean NOT NULL DEFAULT false,
  ref_patterns        text[] NOT NULL DEFAULT '{}' CHECK (cardinality(ref_patterns) <= 50),
  created_at          timestamptz NOT NULL,
  updated_at          timestamptz NOT NULL,
  updated_by          uuid REFERENCES principals ON DELETE SET NULL
);
CREATE UNIQUE INDEX environments_name ON environments (repo_id, lower(name));

-- Who may approve an environment's deployments: a person, or a team's.
CREATE TABLE environment_reviewers (
  environment_id uuid NOT NULL REFERENCES environments ON DELETE CASCADE,
  principal_id   uuid REFERENCES principals ON DELETE CASCADE,
  team_id        uuid REFERENCES teams ON DELETE CASCADE,
  CHECK ((principal_id IS NULL) <> (team_id IS NULL))
);
CREATE UNIQUE INDEX environment_reviewers_person ON environment_reviewers (environment_id, principal_id) WHERE principal_id IS NOT NULL;
CREATE UNIQUE INDEX environment_reviewers_team ON environment_reviewers (environment_id, team_id) WHERE team_id IS NOT NULL;

-- An environment's secrets (sealed, as actions_secrets', under the
-- environment's id) and variables.
CREATE TABLE environment_inputs (
  environment_id uuid NOT NULL REFERENCES environments ON DELETE CASCADE,
  kind           text NOT NULL CHECK (kind IN ('secret', 'variable')),
  name           text NOT NULL CHECK (name ~ '^[A-Z_][A-Z0-9_]{0,254}$' AND name !~ '^(GITHUB|GITEA|FORGEJO)_'),
  value          text NOT NULL CHECK (octet_length(value) <= 65536),
  created_at     timestamptz NOT NULL,
  updated_at     timestamptz NOT NULL,
  updated_by     uuid REFERENCES principals ON DELETE SET NULL,
  PRIMARY KEY (environment_id, kind, name)
);

-- A deployment: one attempt of a job to an environment. It's kept when
-- the environment goes (its name with it), for the record.
CREATE TABLE deployments (
  id             bigserial PRIMARY KEY,
  enterprise_id  uuid NOT NULL REFERENCES enterprises,
  repo_id        uuid NOT NULL REFERENCES repos ON DELETE CASCADE,
  environment_id uuid REFERENCES environments ON DELETE SET NULL,
  environment    text NOT NULL,
  run_id         bigint NOT NULL REFERENCES workflow_runs ON DELETE CASCADE,
  job_id         bigint NOT NULL REFERENCES workflow_jobs ON DELETE CASCADE,
  ref            text NOT NULL,
  sha            text NOT NULL,
  url            text NOT NULL DEFAULT '' CHECK (length(url) <= 2000),
  creator_id     uuid REFERENCES principals ON DELETE SET NULL,
  state          text NOT NULL CHECK (state IN ('waiting', 'approved', 'rejected', 'running', 'success', 'failure', 'cancelled')),
  -- Why it was rejected: by a reviewer, its ref, or waiting too long.
  reason         text NOT NULL DEFAULT '' CHECK (reason IN ('', 'reviewer', 'ref', 'timeout')),
  created_at     timestamptz NOT NULL,
  updated_at     timestamptz NOT NULL
);
CREATE INDEX deployments_repo ON deployments (repo_id, id DESC);
CREATE INDEX deployments_waiting ON deployments (created_at) WHERE state = 'waiting';
CREATE INDEX deployments_rejected ON deployments (job_id) WHERE state = 'rejected';

CREATE TABLE deployment_reviews (
  deployment_id bigint NOT NULL REFERENCES deployments ON DELETE CASCADE,
  reviewer_id   uuid REFERENCES principals ON DELETE SET NULL,
  state         text NOT NULL CHECK (state IN ('approved', 'rejected')),
  comment       text NOT NULL DEFAULT '' CHECK (length(comment) <= 2000),
  created_at    timestamptz NOT NULL
);
CREATE INDEX deployment_reviews_deployment ON deployment_reviews (deployment_id);

ALTER TABLE environments ENABLE ROW LEVEL SECURITY;
ALTER TABLE environment_reviewers ENABLE ROW LEVEL SECURITY;
ALTER TABLE environment_inputs ENABLE ROW LEVEL SECURITY;
ALTER TABLE deployments ENABLE ROW LEVEL SECURITY;
ALTER TABLE deployment_reviews ENABLE ROW LEVEL SECURITY;
-- Who sees a repo's runs sees its deployments (a run's jobs name theirs).
CREATE POLICY deployments_read ON deployments FOR SELECT TO hagane_app
  USING ('repo.actions.read' = ANY(hagane_request_repo_perms(repo_id)));
GRANT SELECT ON deployments TO hagane_app;

-- A job's environment and its current deployment.
ALTER TABLE workflow_jobs ADD COLUMN environment_id uuid REFERENCES environments ON DELETE SET NULL,
  ADD COLUMN environment_url text NOT NULL DEFAULT '' CHECK (length(environment_url) <= 2000),
  ADD COLUMN deployment_id bigint;
GRANT SELECT (environment_id, deployment_id) ON workflow_jobs TO hagane_app;

-- +goose StatementBegin
-- Whether ref matches pattern: a glob as rules.Match (* any run but /,
-- ** any run, ? one character but /) over the whole ref; a pattern not
-- starting refs/ is a branch's name, and ~DEFAULT_BRANCH the default one.
CREATE FUNCTION hagane_ref_glob(pattern text, ref text, default_branch text) RETURNS boolean
LANGUAGE plpgsql IMMUTABLE SET search_path = public, pg_temp AS $$
DECLARE p text; re text := '^'; i int := 1; c text;
BEGIN
  IF pattern = '~DEFAULT_BRANCH' THEN
    RETURN ref = 'refs/heads/' || default_branch;
  END IF;
  p := CASE WHEN pattern LIKE 'refs/%' THEN pattern ELSE 'refs/heads/' || pattern END;
  WHILE i <= length(p) LOOP
    c := substr(p, i, 1);
    IF c = '*' AND substr(p, i + 1, 1) = '*' THEN
      re := re || '.*';
      WHILE substr(p, i, 1) = '*' LOOP
        i := i + 1;
      END LOOP;
      CONTINUE;
    ELSIF c = '*' THEN
      re := re || '[^/]*';
    ELSIF c = '?' THEN
      re := re || '[^/]';
    ELSIF strpos('.^$|()[]{}+\', c) > 0 THEN
      re := re || '\' || c;
    ELSE
      re := re || c;
    END IF;
    i := i + 1;
  END LOOP;
  RETURN ref ~ (re || '$');
END $$;

-- Starts job's deployment to its environment: waiting for a reviewer,
-- approved when there are none, or rejected when the environment doesn't
-- take the run's ref.
CREATE FUNCTION hagane_deployment_open(job bigint, now_at timestamptz) RETURNS bigint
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

-- Names job's environment (made, unprotected, if the repo has none by
-- that name) and starts its deployment, unless one to it is under way.
CREATE FUNCTION hagane_actions_job_environment(job bigint, env text, url_ text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE j workflow_jobs; eid uuid; cur deployments;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO j FROM workflow_jobs WHERE id = job;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'no such job' USING ERRCODE = 'no_data_found';
  END IF;
  SELECT id INTO eid FROM environments WHERE repo_id = j.repo_id AND lower(name) = lower(btrim(env));
  IF eid IS NULL THEN
    INSERT INTO environments (enterprise_id, repo_id, name, created_at, updated_at)
    VALUES (j.enterprise_id, j.repo_id, btrim(env), now_at, now_at)
    ON CONFLICT (repo_id, lower(name)) DO NOTHING RETURNING id INTO eid;
    IF eid IS NULL THEN
      SELECT id INTO eid FROM environments WHERE repo_id = j.repo_id AND lower(name) = lower(btrim(env));
    END IF;
  END IF;
  UPDATE workflow_jobs SET environment_id = eid, environment_url = left(url_, 2000) WHERE id = job;
  SELECT * INTO cur FROM deployments WHERE id = j.deployment_id;
  IF cur.id IS NOT NULL AND cur.environment_id = eid AND cur.state IN ('waiting', 'approved') THEN
    RETURN;
  END IF;
  PERFORM hagane_deployment_open(job, now_at);
END $$;

-- Fails the jobs whose deployments were rejected (of run, or of every
-- run when NULL), and rejects deployments that waited 30 days first.
CREATE FUNCTION hagane_deployments_settle(run bigint, now_at timestamptz) RETURNS int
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

-- A job's deployment follows it: running, then its outcome; a job run
-- again deploys again.
CREATE FUNCTION hagane_deployment_job_changed() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.environment_id IS NULL AND NEW.deployment_id IS NULL THEN
    RETURN NULL;
  END IF;
  IF OLD.status IN ('success', 'failure', 'cancelled', 'skipped') AND NEW.status IN ('waiting', 'blocked', 'queued') THEN
    PERFORM hagane_deployment_open(NEW.id, now());
  ELSIF NEW.status = 'running' THEN
    UPDATE deployments SET state = 'running', updated_at = now() WHERE id = NEW.deployment_id AND state = 'approved';
  ELSIF NEW.status IN ('success', 'failure', 'cancelled', 'skipped') THEN
    UPDATE deployments SET state = CASE NEW.status WHEN 'success' THEN 'success' WHEN 'failure' THEN 'failure' ELSE 'cancelled' END,
      updated_at = now()
    WHERE id = NEW.deployment_id AND state IN ('waiting', 'approved', 'running');
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER workflow_jobs_deployment AFTER UPDATE OF status ON workflow_jobs
  FOR EACH ROW WHEN (OLD.status IS DISTINCT FROM NEW.status) EXECUTE FUNCTION hagane_deployment_job_changed();

-- +goose StatementBegin
-- 00063's, but a job deploying to an environment waits for its deployment
-- to be approved.
CREATE OR REPLACE FUNCTION hagane_runner_take(runner bigint, now_at timestamptz)
RETURNS TABLE (task_id bigint, job_id bigint, attempt int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r runners; j workflow_jobs; tid bigint;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO r FROM runners x WHERE x.id = runner AND x.deleted_at IS NULL;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  IF r.ephemeral AND EXISTS (SELECT 1 FROM job_tasks t WHERE t.runner_id = runner) THEN
    RETURN;
  END IF;
  SELECT * INTO j FROM workflow_jobs q
  WHERE q.status = 'queued' AND q.enterprise_id = r.enterprise_id AND q.class = r.class
    AND cardinality(q.runs_on) > 0 AND q.runs_on <@ r.labels
    AND (CASE WHEN r.repo_id IS NOT NULL THEN q.repo_id = r.repo_id
              WHEN r.org_id IS NOT NULL THEN q.repo_id IN (SELECT p.id FROM repos p WHERE p.org_id = r.org_id)
              ELSE true END)
    -- Concurrency: none while another run of its run's group, or another
    -- job of its own group, is running.
    AND NOT EXISTS (SELECT 1 FROM workflow_runs w1 JOIN workflow_runs w2
                      ON w2.repo_id = w1.repo_id AND w2.concurrency_group = w1.concurrency_group AND w2.id <> w1.id
                    WHERE w1.id = q.run_id AND w1.concurrency_group <> '' AND w2.status = 'running')
    AND NOT EXISTS (SELECT 1 FROM workflow_jobs j2
                    WHERE q.concurrency_group <> '' AND j2.repo_id = q.repo_id AND j2.concurrency_group = q.concurrency_group
                      AND j2.id <> q.id AND j2.status = 'running')
    -- A deployment: only once approved.
    AND (q.deployment_id IS NULL OR EXISTS (SELECT 1 FROM deployments d WHERE d.id = q.deployment_id AND d.state = 'approved'))
  ORDER BY q.queued_at, q.id
  LIMIT 1 FOR UPDATE SKIP LOCKED;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  UPDATE workflow_jobs SET status = 'running', attempts = attempts + 1 WHERE id = j.id;
  INSERT INTO job_tasks (job_id, enterprise_id, repo_id, attempt, runner_id, started_at, updated_at)
  VALUES (j.id, j.enterprise_id, j.repo_id, j.attempts + 1, runner, now_at, now_at) RETURNING id INTO tid;
  UPDATE workflow_runs SET status = 'running', started_at = coalesce(started_at, now_at) WHERE id = j.run_id AND status = 'queued';
  PERFORM hagane_actions_status(j.id, now_at);
  PERFORM hagane_actions_bump(j.enterprise_id);
  RETURN QUERY SELECT tid, j.id, j.attempts + 1;
END $$;
-- +goose StatementEnd

DROP FUNCTION hagane_task_inputs(bigint, bigint);
-- +goose StatementBegin
-- 00058's, with the job's environment's secrets and variables over the
-- repo's and the org's, once its deployment is approved.
CREATE FUNCTION hagane_task_inputs(runner bigint, task bigint)
RETURNS TABLE (kind text, name text, value text, scope uuid, environment boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH t AS (
    SELECT r.id AS rid, r.org_id AS oid, d.environment_id AS eid FROM job_tasks x JOIN workflow_jobs j ON j.id = x.job_id
      JOIN workflow_runs w ON w.id = j.run_id JOIN repos r ON r.id = w.repo_id
      LEFT JOIN deployments d ON d.id = j.deployment_id AND d.state IN ('approved', 'running')
    WHERE x.id = task AND x.runner_id = runner AND (x.status = 'running' OR NOT x.log_sealed) AND w.trust IN ('trusted', 'default')
      AND hagane_current_principal() IS NULL)
  SELECT DISTINCT ON (k, n) k, n, v, sc, env FROM (
    SELECT 'secret' AS k, s.name AS n, s.sealed AS v, coalesce(s.repo_id, s.org_id) AS sc,
           CASE WHEN s.repo_id IS NOT NULL THEN 1 ELSE 0 END AS rank, false AS env
      FROM actions_secrets s, t WHERE s.org_id = t.oid AND (s.repo_id IS NULL OR s.repo_id = t.rid)
    UNION ALL
    SELECT 'variable', v.name, v.value, coalesce(v.repo_id, v.org_id), CASE WHEN v.repo_id IS NOT NULL THEN 1 ELSE 0 END, false
      FROM actions_variables v, t WHERE v.org_id = t.oid AND (v.repo_id IS NULL OR v.repo_id = t.rid)
    UNION ALL
    SELECT i.kind, i.name, i.value, i.environment_id, 2, true
      FROM environment_inputs i, t WHERE i.environment_id = t.eid
  ) x ORDER BY k, n, rank DESC
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_task_inputs(bigint, bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_task_inputs(bigint, bigint) TO hagane_app;

DROP FUNCTION hagane_actions_oidc(bytea, bigint, text, timestamptz);
-- +goose StatementBegin
-- 00109's, with the job's environment: its claim, and the subject.
CREATE FUNCTION hagane_actions_oidc(secret bytea, run bigint, audience text, now_at timestamptz)
RETURNS TABLE (sub text, repository text, repository_owner text, repository_id uuid, repository_owner_id uuid,
               repository_visibility text, run_id bigint, run_number bigint, run_attempt int, workflow text, workflow_path text,
               event_name text, ref text, sha text, source_sha text, actor text, actor_id uuid, job text, trust text,
               default_branch text, job_workflow_ref text, job_workflow_sha text, environment text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c credentials; t job_tasks; j workflow_jobs; w workflow_runs; r repos; o orgs; a principals; b principals; s text; env text := '';
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO c FROM credentials x WHERE x.secret_hash = secret AND x.task_id IS NOT NULL AND x.revoked_at IS NULL
    AND x.expires_at > now_at;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  SELECT * INTO t FROM job_tasks x WHERE x.id = c.task_id AND x.status = 'running';
  SELECT * INTO j FROM workflow_jobs x WHERE x.id = t.job_id;
  SELECT * INTO w FROM workflow_runs x WHERE x.id = j.run_id;
  IF t.id IS NULL OR NOT j.id_token OR NOT hagane_actions_may_oidc(w) OR w.id <> run THEN
    RETURN;
  END IF;
  SELECT * INTO r FROM repos x WHERE x.id = w.repo_id AND x.deleted_at IS NULL;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  SELECT * INTO o FROM orgs x WHERE x.id = r.org_id;
  SELECT * INTO a FROM principals x WHERE x.id = w.actor_id;
  SELECT * INTO b FROM principals x WHERE x.id = c.principal_id;
  -- An agent run's subject says so, so a cloud trust policy written for
  -- CI (repo:o/r:ref:refs/heads/main) doesn't take an agent's token too.
  -- A deployment's subject is its environment's, as on GitHub: a cloud
  -- trusting repo:o/r:environment:production trusts approved deployments.
  SELECT d.environment INTO env FROM deployments d WHERE d.id = j.deployment_id AND d.state IN ('approved', 'running');
  env := coalesce(env, '');
  s := 'repo:' || o.login || '/' || r.name || ':' || CASE WHEN w.trust = 'agent' THEN 'agent:' ELSE '' END ||
    CASE WHEN env <> '' THEN 'environment:' || env
         WHEN w.event IN ('pull_request', 'pull_request_target') THEN 'pull_request' ELSE 'ref:' || w.ref END;
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, credential_id, resource, detail)
  VALUES (r.enterprise_id, r.org_id, now_at, 'actions.oidc.issued', 'IDToken', b.id, b.login, b.kind, c.id, 'task:' || t.id,
    jsonb_build_object('audience', audience, 'sub', s, 'run_id', w.id, 'job', j.job_key, 'job_id', j.id, 'attempt', t.attempt));
  RETURN QUERY SELECT s, o.login || '/' || r.name, o.login, r.id, o.id, r.visibility, w.id, w.number, w.attempt, coalesce(nullif(w.name, ''), w.workflow),
    w.workflow, w.event, w.ref, w.sha, w.source_sha, coalesce(a.login, ''), a.id, j.job_key, w.trust, r.default_branch,
    j.workflow_ref, j.source_sha, env;
END $$;

-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_actions_oidc(bytea, bigint, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_oidc(bytea, bigint, text, timestamptz) TO hagane_app;

-- ---- The API ----

-- +goose StatementBegin
-- The repo's environments, for who sees its runs.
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

-- Makes or changes an environment, for the repo's admins. Reviewers are
-- people (by login) who can read the repo, and teams of its org (by
-- slug). '' or a problem: forbidden, user:<login>, team:<slug>.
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

-- Removes an environment, for the repo's admins: its deployments stay,
-- by name. Its jobs waiting for a review fail.
CREATE FUNCTION hagane_delete_environment(repo uuid, env text, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE eid uuid;
BEGIN
  IF NOT 'repo.environments.write' = ANY(hagane_request_repo_perms(repo)) THEN
    RETURN 'forbidden';
  END IF;
  SELECT id INTO eid FROM environments WHERE repo_id = repo AND lower(name) = lower(env);
  IF eid IS NULL THEN
    RETURN 'not_found';
  END IF;
  UPDATE deployments SET state = 'rejected', reason = 'reviewer', updated_at = now_at WHERE environment_id = eid AND state = 'waiting';
  PERFORM hagane_deployments_settle(d.run_id, now_at) FROM (SELECT DISTINCT run_id FROM deployments
    WHERE environment_id = eid AND state = 'rejected') d;
  DELETE FROM environments WHERE id = eid;
  RETURN '';
END $$;

-- An environment's secrets' names and variables, for who sets the repo's.
CREATE FUNCTION hagane_environment_inputs(repo uuid, env text, kind_ text)
RETURNS TABLE (name text, value text, created_at timestamptz, updated_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT i.name, CASE WHEN i.kind = 'variable' THEN i.value ELSE '' END, i.created_at, i.updated_at
  FROM environment_inputs i JOIN environments e ON e.id = i.environment_id
  WHERE e.repo_id = repo AND lower(e.name) = lower(env) AND i.kind = kind_
    AND 'repo.secrets.write' = ANY(hagane_request_repo_perms(repo))
  ORDER BY i.name
$$;

-- The environment's id, for sealing a secret, for who sets the repo's
-- secrets.
CREATE FUNCTION hagane_environment_id(repo uuid, env text) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT e.id FROM environments e WHERE e.repo_id = repo AND lower(e.name) = lower(env)
    AND 'repo.secrets.write' = ANY(hagane_request_repo_perms(repo))
$$;

-- Sets (made, replaced) or removes (removed) an environment's secret or
-- variable; '' when there's no such environment (or no right to).
CREATE FUNCTION hagane_put_environment_input(repo uuid, env text, kind_ text, name_ text, value_ text, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE eid uuid := hagane_environment_id(repo, env); n int;
BEGIN
  IF eid IS NULL THEN
    RETURN '';
  END IF;
  IF value_ IS NULL THEN
    DELETE FROM environment_inputs WHERE environment_id = eid AND kind = kind_ AND name = name_;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN CASE WHEN n > 0 THEN 'removed' ELSE '' END;
  END IF;
  UPDATE environment_inputs SET value = value_, updated_at = now_at, updated_by = hagane_current_principal()
  WHERE environment_id = eid AND kind = kind_ AND name = name_;
  IF FOUND THEN
    RETURN 'replaced';
  END IF;
  INSERT INTO environment_inputs (environment_id, kind, name, value, created_at, updated_at, updated_by)
  VALUES (eid, kind_, name_, value_, now_at, now_at, hagane_current_principal());
  RETURN 'made';
END $$;

-- The repo's deployments, newest first, for who sees its runs.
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

-- Approves or rejects a waiting deployment, as one of its environment's
-- reviewers. '' or a problem: not_found, not_waiting, not_a_person,
-- not_a_reviewer, self_review.
CREATE FUNCTION hagane_review_deployment(repo uuid, dep bigint, approve boolean, comment_ text, now_at timestamptz) RETURNS text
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
    -- Its day in the queue for a runner starts now.
    UPDATE workflow_jobs SET queued_at = now_at WHERE id = d.job_id AND status = 'queued';
    PERFORM hagane_actions_bump(d.enterprise_id);
  ELSE
    UPDATE deployments SET state = 'rejected', reason = 'reviewer', updated_at = now_at WHERE id = dep;
    PERFORM hagane_deployments_settle(d.run_id, now_at);
  END IF;
  RETURN '';
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_ref_glob(text, text, text), hagane_deployment_open(bigint, timestamptz),
  hagane_actions_job_environment(bigint, text, text, timestamptz), hagane_deployments_settle(bigint, timestamptz),
  hagane_deployment_job_changed(), hagane_environments(uuid, text),
  hagane_put_environment(uuid, text, boolean, text[], text[], text[], timestamptz), hagane_delete_environment(uuid, text, timestamptz),
  hagane_environment_inputs(uuid, text, text), hagane_environment_id(uuid, text),
  hagane_put_environment_input(uuid, text, text, text, text, timestamptz), hagane_deployments(uuid, text, bigint, bigint, int),
  hagane_review_deployment(uuid, bigint, boolean, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_ref_glob(text, text, text),
  hagane_actions_job_environment(bigint, text, text, timestamptz), hagane_deployments_settle(bigint, timestamptz),
  hagane_environments(uuid, text),
  hagane_put_environment(uuid, text, boolean, text[], text[], text[], timestamptz), hagane_delete_environment(uuid, text, timestamptz),
  hagane_environment_inputs(uuid, text, text), hagane_environment_id(uuid, text),
  hagane_put_environment_input(uuid, text, text, text, text, timestamptz), hagane_deployments(uuid, text, bigint, bigint, int),
  hagane_review_deployment(uuid, bigint, boolean, text, timestamptz) TO hagane_app;

-- +goose StatementBegin
-- 00062's, but a job whose deployment waits for a review isn't abandoned.
CREATE OR REPLACE FUNCTION hagane_actions_housekeep(now_at timestamptz, lim int)
RETURNS TABLE (zombies int, timed_out int, abandoned int, runners int, artifacts int, runs int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x record; z int := 0; o int := 0; a int := 0; rn int := 0; ar int := 0; ru int := 0;
BEGIN
  PERFORM hagane_worker_only();
  IF NOT pg_try_advisory_xact_lock(hashtext('hagane_actions_housekeep')) THEN
    RETURN;
  END IF;
  FOR x IN SELECT t.id FROM job_tasks t WHERE t.status = 'running' AND t.updated_at < now_at - interval '10 minutes'
           ORDER BY t.id LIMIT lim FOR UPDATE SKIP LOCKED LOOP
    PERFORM hagane_actions_stop_task(x.id, 'failure', now_at);
    z := z + 1;
  END LOOP;
  FOR x IN SELECT t.id FROM job_tasks t JOIN workflow_jobs j ON j.id = t.job_id
           WHERE t.status = 'running' AND t.started_at < now_at - make_interval(mins => j.timeout_minutes)
           ORDER BY t.id LIMIT lim FOR UPDATE OF t SKIP LOCKED LOOP
    PERFORM hagane_actions_stop_task(x.id, 'failure', now_at);
    o := o + 1;
  END LOOP;
  FOR x IN SELECT j.id, j.run_id FROM workflow_jobs j WHERE j.status = 'queued' AND j.queued_at < now_at - interval '24 hours'
           -- a deployment waiting for a review waits 30 days (hagane_deployments_settle)
           AND NOT EXISTS (SELECT 1 FROM deployments d WHERE d.id = j.deployment_id AND d.state = 'waiting')
           ORDER BY j.id LIMIT lim FOR UPDATE SKIP LOCKED LOOP
    UPDATE workflow_jobs SET status = 'cancelled' WHERE id = x.id;
    PERFORM hagane_actions_status(x.id, now_at);
    PERFORM hagane_actions_release(x.run_id, now_at);
    a := a + 1;
  END LOOP;
  WITH gone AS (
    UPDATE runners r SET deleted_at = now_at
    WHERE r.id IN (SELECT q.id FROM runners q WHERE q.deleted_at IS NULL
                     AND NOT EXISTS (SELECT 1 FROM job_tasks t WHERE t.runner_id = q.id AND t.status = 'running')
                     AND ((q.ephemeral AND EXISTS (SELECT 1 FROM job_tasks t WHERE t.runner_id = q.id))
                          OR coalesce(q.last_seen_at, q.created_at) < now_at - interval '24 hours')
                   ORDER BY q.id LIMIT lim)
    RETURNING 1)
  SELECT count(*) INTO rn FROM gone;
  WITH gone AS (
    DELETE FROM workflow_artifacts w
    WHERE w.id IN (SELECT y.id FROM workflow_artifacts y LEFT JOIN job_tasks t ON t.id = y.task_id
                   WHERE y.expires_at <= now_at
                      OR (y.status = 'pending' AND (t.id IS NULL OR t.status <> 'running'))
                   ORDER BY y.id LIMIT lim)
    RETURNING 1)
  SELECT count(*) INTO ar FROM gone;
  WITH gone AS (
    DELETE FROM workflow_runs w
    WHERE w.id IN (SELECT y.id FROM workflow_runs y JOIN repos p ON p.id = y.repo_id
                   WHERE y.finished_at < now_at - interval '365 days'
                     AND NOT hagane_hold_covers(p.enterprise_id, p.org_id, p.id)
                   ORDER BY y.id LIMIT lim)
    RETURNING 1)
  SELECT count(*) INTO ru FROM gone;
  RETURN QUERY SELECT z, o, a, rn, ar, ru;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_actions_housekeep(now_at timestamptz, lim int)
RETURNS TABLE (zombies int, timed_out int, abandoned int, runners int, artifacts int, runs int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x record; z int := 0; o int := 0; a int := 0; rn int := 0; ar int := 0; ru int := 0;
BEGIN
  PERFORM hagane_worker_only();
  IF NOT pg_try_advisory_xact_lock(hashtext('hagane_actions_housekeep')) THEN
    RETURN;
  END IF;
  FOR x IN SELECT t.id FROM job_tasks t WHERE t.status = 'running' AND t.updated_at < now_at - interval '10 minutes'
           ORDER BY t.id LIMIT lim FOR UPDATE SKIP LOCKED LOOP
    PERFORM hagane_actions_stop_task(x.id, 'failure', now_at);
    z := z + 1;
  END LOOP;
  FOR x IN SELECT t.id FROM job_tasks t JOIN workflow_jobs j ON j.id = t.job_id
           WHERE t.status = 'running' AND t.started_at < now_at - make_interval(mins => j.timeout_minutes)
           ORDER BY t.id LIMIT lim FOR UPDATE OF t SKIP LOCKED LOOP
    PERFORM hagane_actions_stop_task(x.id, 'failure', now_at);
    o := o + 1;
  END LOOP;
  FOR x IN SELECT j.id, j.run_id FROM workflow_jobs j WHERE j.status = 'queued' AND j.queued_at < now_at - interval '24 hours'
           ORDER BY j.id LIMIT lim FOR UPDATE SKIP LOCKED LOOP
    UPDATE workflow_jobs SET status = 'cancelled' WHERE id = x.id;
    PERFORM hagane_actions_status(x.id, now_at);
    PERFORM hagane_actions_release(x.run_id, now_at);
    a := a + 1;
  END LOOP;
  WITH gone AS (
    UPDATE runners r SET deleted_at = now_at
    WHERE r.id IN (SELECT q.id FROM runners q WHERE q.deleted_at IS NULL
                     AND NOT EXISTS (SELECT 1 FROM job_tasks t WHERE t.runner_id = q.id AND t.status = 'running')
                     AND ((q.ephemeral AND EXISTS (SELECT 1 FROM job_tasks t WHERE t.runner_id = q.id))
                          OR coalesce(q.last_seen_at, q.created_at) < now_at - interval '24 hours')
                   ORDER BY q.id LIMIT lim)
    RETURNING 1)
  SELECT count(*) INTO rn FROM gone;
  WITH gone AS (
    DELETE FROM workflow_artifacts w
    WHERE w.id IN (SELECT y.id FROM workflow_artifacts y LEFT JOIN job_tasks t ON t.id = y.task_id
                   WHERE y.expires_at <= now_at
                      OR (y.status = 'pending' AND (t.id IS NULL OR t.status <> 'running'))
                   ORDER BY y.id LIMIT lim)
    RETURNING 1)
  SELECT count(*) INTO ar FROM gone;
  WITH gone AS (
    DELETE FROM workflow_runs w
    WHERE w.id IN (SELECT y.id FROM workflow_runs y JOIN repos p ON p.id = y.repo_id
                   WHERE y.finished_at < now_at - interval '365 days'
                     AND NOT hagane_hold_covers(p.enterprise_id, p.org_id, p.id)
                   ORDER BY y.id LIMIT lim)
    RETURNING 1)
  SELECT count(*) INTO ru FROM gone;
  RETURN QUERY SELECT z, o, a, rn, ar, ru;
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_review_deployment(uuid, bigint, boolean, text, timestamptz);
DROP FUNCTION hagane_deployments(uuid, text, bigint, bigint, int);
DROP FUNCTION hagane_put_environment_input(uuid, text, text, text, text, timestamptz);
DROP FUNCTION hagane_environment_id(uuid, text);
DROP FUNCTION hagane_environment_inputs(uuid, text, text);
DROP FUNCTION hagane_delete_environment(uuid, text, timestamptz);
DROP FUNCTION hagane_put_environment(uuid, text, boolean, text[], text[], text[], timestamptz);
DROP FUNCTION hagane_environments(uuid, text);
DROP FUNCTION hagane_actions_oidc(bytea, bigint, text, timestamptz);
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_oidc(secret bytea, run bigint, audience text, now_at timestamptz)
RETURNS TABLE (sub text, repository text, repository_owner text, repository_id uuid, repository_owner_id uuid,
               repository_visibility text, run_id bigint, run_number bigint, run_attempt int, workflow text, workflow_path text,
               event_name text, ref text, sha text, source_sha text, actor text, actor_id uuid, job text, trust text,
               default_branch text, job_workflow_ref text, job_workflow_sha text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c credentials; t job_tasks; j workflow_jobs; w workflow_runs; r repos; o orgs; a principals; b principals; s text;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO c FROM credentials x WHERE x.secret_hash = secret AND x.task_id IS NOT NULL AND x.revoked_at IS NULL
    AND x.expires_at > now_at;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  SELECT * INTO t FROM job_tasks x WHERE x.id = c.task_id AND x.status = 'running';
  SELECT * INTO j FROM workflow_jobs x WHERE x.id = t.job_id;
  SELECT * INTO w FROM workflow_runs x WHERE x.id = j.run_id;
  IF t.id IS NULL OR NOT j.id_token OR NOT hagane_actions_may_oidc(w) OR w.id <> run THEN
    RETURN;
  END IF;
  SELECT * INTO r FROM repos x WHERE x.id = w.repo_id AND x.deleted_at IS NULL;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  SELECT * INTO o FROM orgs x WHERE x.id = r.org_id;
  SELECT * INTO a FROM principals x WHERE x.id = w.actor_id;
  SELECT * INTO b FROM principals x WHERE x.id = c.principal_id;
  -- An agent run's subject says so, so a cloud trust policy written for
  -- CI (repo:o/r:ref:refs/heads/main) doesn't take an agent's token too.
  s := 'repo:' || o.login || '/' || r.name || ':' || CASE WHEN w.trust = 'agent' THEN 'agent:' ELSE '' END ||
    CASE WHEN w.event IN ('pull_request', 'pull_request_target') THEN 'pull_request' ELSE 'ref:' || w.ref END;
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, credential_id, resource, detail)
  VALUES (r.enterprise_id, r.org_id, now_at, 'actions.oidc.issued', 'IDToken', b.id, b.login, b.kind, c.id, 'task:' || t.id,
    jsonb_build_object('audience', audience, 'sub', s, 'run_id', w.id, 'job', j.job_key, 'job_id', j.id, 'attempt', t.attempt));
  RETURN QUERY SELECT s, o.login || '/' || r.name, o.login, r.id, o.id, r.visibility, w.id, w.number, w.attempt, coalesce(nullif(w.name, ''), w.workflow),
    w.workflow, w.event, w.ref, w.sha, w.source_sha, coalesce(a.login, ''), a.id, j.job_key, w.trust, r.default_branch,
    j.workflow_ref, j.source_sha;
END $$;

-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_actions_oidc(bytea, bigint, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_oidc(bytea, bigint, text, timestamptz) TO hagane_app;
DROP FUNCTION hagane_task_inputs(bigint, bigint);
-- +goose StatementBegin
CREATE FUNCTION hagane_task_inputs(runner bigint, task bigint)
RETURNS TABLE (kind text, name text, value text, scope uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH t AS (
    SELECT r.id AS rid, r.org_id AS oid FROM job_tasks x JOIN workflow_jobs j ON j.id = x.job_id
      JOIN workflow_runs w ON w.id = j.run_id JOIN repos r ON r.id = w.repo_id
    WHERE x.id = task AND x.runner_id = runner AND (x.status = 'running' OR NOT x.log_sealed) AND w.trust IN ('trusted', 'default')
      AND hagane_current_principal() IS NULL)
  SELECT DISTINCT ON (k, n) k, n, v, sc FROM (
    SELECT 'secret' AS k, s.name AS n, s.sealed AS v, coalesce(s.repo_id, s.org_id) AS sc, s.repo_id IS NOT NULL AS own
      FROM actions_secrets s, t WHERE s.org_id = t.oid AND (s.repo_id IS NULL OR s.repo_id = t.rid)
    UNION ALL
    SELECT 'variable', v.name, v.value, coalesce(v.repo_id, v.org_id), v.repo_id IS NOT NULL
      FROM actions_variables v, t WHERE v.org_id = t.oid AND (v.repo_id IS NULL OR v.repo_id = t.rid)
  ) x ORDER BY k, n, own DESC
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_task_inputs(bigint, bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_task_inputs(bigint, bigint) TO hagane_app;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_runner_take(runner bigint, now_at timestamptz)
RETURNS TABLE (task_id bigint, job_id bigint, attempt int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r runners; j workflow_jobs; tid bigint;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO r FROM runners x WHERE x.id = runner AND x.deleted_at IS NULL;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  IF r.ephemeral AND EXISTS (SELECT 1 FROM job_tasks t WHERE t.runner_id = runner) THEN
    RETURN;
  END IF;
  SELECT * INTO j FROM workflow_jobs q
  WHERE q.status = 'queued' AND q.enterprise_id = r.enterprise_id AND q.class = r.class
    AND cardinality(q.runs_on) > 0 AND q.runs_on <@ r.labels
    AND (CASE WHEN r.repo_id IS NOT NULL THEN q.repo_id = r.repo_id
              WHEN r.org_id IS NOT NULL THEN q.repo_id IN (SELECT p.id FROM repos p WHERE p.org_id = r.org_id)
              ELSE true END)
    -- Concurrency: none while another run of its run's group, or another
    -- job of its own group, is running.
    AND NOT EXISTS (SELECT 1 FROM workflow_runs w1 JOIN workflow_runs w2
                      ON w2.repo_id = w1.repo_id AND w2.concurrency_group = w1.concurrency_group AND w2.id <> w1.id
                    WHERE w1.id = q.run_id AND w1.concurrency_group <> '' AND w2.status = 'running')
    AND NOT EXISTS (SELECT 1 FROM workflow_jobs j2
                    WHERE q.concurrency_group <> '' AND j2.repo_id = q.repo_id AND j2.concurrency_group = q.concurrency_group
                      AND j2.id <> q.id AND j2.status = 'running')
  ORDER BY q.queued_at, q.id
  LIMIT 1 FOR UPDATE SKIP LOCKED;
  IF NOT FOUND THEN
    RETURN;
  END IF;
  UPDATE workflow_jobs SET status = 'running', attempts = attempts + 1 WHERE id = j.id;
  INSERT INTO job_tasks (job_id, enterprise_id, repo_id, attempt, runner_id, started_at, updated_at)
  VALUES (j.id, j.enterprise_id, j.repo_id, j.attempts + 1, runner, now_at, now_at) RETURNING id INTO tid;
  UPDATE workflow_runs SET status = 'running', started_at = coalesce(started_at, now_at) WHERE id = j.run_id AND status = 'queued';
  PERFORM hagane_actions_status(j.id, now_at);
  PERFORM hagane_actions_bump(j.enterprise_id);
  RETURN QUERY SELECT tid, j.id, j.attempts + 1;
END $$;
-- +goose StatementEnd
DROP TRIGGER workflow_jobs_deployment ON workflow_jobs;
DROP FUNCTION hagane_deployment_job_changed();
DROP FUNCTION hagane_deployments_settle(bigint, timestamptz);
DROP FUNCTION hagane_actions_job_environment(bigint, text, text, timestamptz);
DROP FUNCTION hagane_deployment_open(bigint, timestamptz);
DROP FUNCTION hagane_ref_glob(text, text, text);
ALTER TABLE workflow_jobs DROP COLUMN deployment_id, DROP COLUMN environment_url, DROP COLUMN environment_id;
DROP TABLE deployment_reviews;
DROP TABLE deployments;
DROP TABLE environment_inputs;
DROP TABLE environment_reviewers;
DROP TABLE environments;
