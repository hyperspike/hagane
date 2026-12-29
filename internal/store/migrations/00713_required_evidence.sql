-- +goose Up
-- Evidence, A4 (docs/design/evidence.md decision 15): the required_evidence
-- ruleset rule. The rule itself is stored with the ruleset's other rules
-- (rulesets.rules) and read when a pull request's merge blockers are; this
-- is what the store adds to it:
--
--   * whether a version was written from the base repository, which only
--     the store can tell (a run's trust, a principal's standing);
--   * waking a pull request's auto-merge when a version that may meet the
--     rule is written, or signed, since signing happens after the write
--     has committed and nothing else would try the merge again.

-- Whether principal p has a standing of its own in repo rid, not only what
-- the repo's visibility gives everyone: a member of its org, or of a team
-- of it, the owner of a personal repo, or granted the repo. A fork's
-- contributor who reaches a public repo's pull request only by reading it
-- has none.
-- +goose StatementBegin
CREATE FUNCTION hagane_repo_insider(p uuid, rid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p IS NOT NULL AND EXISTS (SELECT 1 FROM principals x WHERE x.id = p AND x.deleted_at IS NULL) AND (
    EXISTS (SELECT 1 FROM repos r JOIN org_members m ON m.org_id = r.org_id WHERE r.id = rid AND m.principal_id = p)
    OR EXISTS (SELECT 1 FROM repos r JOIN team_membership t ON t.org_id = r.org_id WHERE r.id = rid AND t.principal_id = p)
    OR EXISTS (SELECT 1 FROM repos r JOIN orgs o ON o.id = r.org_id WHERE r.id = rid AND o.personal_principal_id = p)
    OR EXISTS (SELECT 1 FROM repo_grants g WHERE g.repo_id = rid AND g.principal_id = p))
$$;
-- +goose StatementEnd

-- Whether version vid was written from its repository, as required_evidence
-- needs: a job's (or an agent task's run's) version by a run of the repo
-- that isn't a fork's (trust fork, or untrusted, which is a fork's awaiting
-- approval), and one whose run is gone never; anyone else's by a principal
-- with a standing in the repo, and, when it was written for someone (an
-- agent's human), for one with a standing too. An imported version has no
-- run here and a writer mapped or not: it never counts. Only for a caller
-- who can see the repo.
-- +goose StatementBegin
CREATE FUNCTION hagane_evidence_from_base(vid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((
    SELECT CASE
      WHEN v.job_id IS NOT NULL OR v.run_id IS NOT NULL OR v.run_number IS NOT NULL OR v.job_name IS NOT NULL THEN
        EXISTS (SELECT 1 FROM workflow_runs w WHERE w.id = v.run_id AND w.repo_id = v.repo_id AND w.trust NOT IN ('fork', 'untrusted'))
      ELSE hagane_repo_insider(v.writer_id, v.repo_id)
        AND (v.on_behalf_of IS NULL OR hagane_repo_insider(v.on_behalf_of, v.repo_id))
      END
    FROM evidence_versions v
    WHERE v.id = vid AND (hagane_current_principal() IS NULL OR cardinality(hagane_request_repo_perms(v.repo_id)) > 0)), false)
$$;
-- +goose StatementEnd

-- A version that names a commit may unblock the pull requests whose head
-- it is: try their auto-merges now (00046's nudge, which wakes the worker
-- through 00180's trigger). An unsigned one that must be signed is nudged
-- again when it is.
-- +goose StatementBegin
CREATE FUNCTION hagane_evidence_nudge() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_auto_merge_nudge(NEW.repo_id, NEW.commit_sha, NEW.created_at);
  RETURN NULL;
END $$;
-- +goose StatementEnd

CREATE TRIGGER evidence_versions_nudge AFTER INSERT ON evidence_versions
  FOR EACH ROW WHEN (NEW.commit_sha IS NOT NULL) EXECUTE FUNCTION hagane_evidence_nudge();

-- 00712's, nudging the auto-merges of the pull requests whose head the
-- version names once it is signed.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_evidence_signed(vid uuid, bundle_ bytea, key text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE v evidence_versions;
BEGIN
  PERFORM hagane_worker_only();
  UPDATE evidence_versions x SET signature = bundle_, signed_at = now_at, sign_next_at = NULL, sign_error = NULL
  WHERE x.id = vid AND x.signature IS NULL RETURNING x.* INTO v;
  IF v.id IS NULL THEN
    RETURN;
  END IF;
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_login, actor_kind, resource, detail)
  SELECT r.enterprise_id, r.org_id, now_at, 'evidence.signed', 'signing', 'hagane', 'system',
    CASE i.kind WHEN 'pull' THEN 'pull:' ELSE 'issue:' END || i.id,
    jsonb_build_object('repo_id', r.id, 'number', i.number, 'evidence_number', e.number, 'version', v.version, 'key_id', key,
      'tries', v.sign_tries)
  FROM repos r, issues i, evidence e WHERE r.id = v.repo_id AND i.id = v.issue_id AND e.id = v.artifact_id;
  IF v.commit_sha IS NOT NULL THEN
    PERFORM hagane_auto_merge_nudge(v.repo_id, v.commit_sha, now_at);
  END IF;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_repo_insider(uuid, uuid), hagane_evidence_from_base(uuid), hagane_evidence_nudge() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_evidence_from_base(uuid) TO hagane_app;

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_evidence_signed(vid uuid, bundle_ bytea, key text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE v evidence_versions;
BEGIN
  PERFORM hagane_worker_only();
  UPDATE evidence_versions x SET signature = bundle_, signed_at = now_at, sign_next_at = NULL, sign_error = NULL
  WHERE x.id = vid AND x.signature IS NULL RETURNING x.* INTO v;
  IF v.id IS NULL THEN
    RETURN;
  END IF;
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_login, actor_kind, resource, detail)
  SELECT r.enterprise_id, r.org_id, now_at, 'evidence.signed', 'signing', 'hagane', 'system',
    CASE i.kind WHEN 'pull' THEN 'pull:' ELSE 'issue:' END || i.id,
    jsonb_build_object('repo_id', r.id, 'number', i.number, 'evidence_number', e.number, 'version', v.version, 'key_id', key,
      'tries', v.sign_tries)
  FROM repos r, issues i, evidence e WHERE r.id = v.repo_id AND i.id = v.issue_id AND e.id = v.artifact_id;
END $$;
-- +goose StatementEnd
DROP TRIGGER evidence_versions_nudge ON evidence_versions;
DROP FUNCTION hagane_evidence_nudge();
DROP FUNCTION hagane_evidence_from_base(uuid);
DROP FUNCTION hagane_repo_insider(uuid, uuid);
