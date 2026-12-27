-- +goose Up
-- Named approval rules (docs/design/approval-rules.md): a repo's rule has a
-- name, the people and teams whose approval counts for it, how many of
-- them it needs, and the branches and paths it applies to. A pull request
-- merges only once every rule that applies to it has its approvals, on top
-- of what its base's rulesets need.

CREATE TABLE approval_rules (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  repo_id     uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  name        text NOT NULL CHECK (name = btrim(name) AND length(name) BETWEEN 1 AND 100),
  required    int NOT NULL CHECK (required BETWEEN 0 AND 20),
  -- Branch patterns as rulesets' (~DEFAULT_BRANCH, ~ALL, globs), none
  -- being every branch
  branches    text[] NOT NULL DEFAULT '{}' CHECK (cardinality(branches) <= 20),
  -- Path globs as review tiers', none being every change
  paths       text[] NOT NULL DEFAULT '{}' CHECK (cardinality(paths) <= 50),
  created_by  uuid REFERENCES principals(id) ON DELETE SET NULL,
  created_at  timestamptz NOT NULL,
  updated_at  timestamptz NOT NULL
);
CREATE UNIQUE INDEX approval_rules_name ON approval_rules (repo_id, lower(name));

-- Who may approve for a rule: a person, or a team of the repo's org (its
-- members and those of the teams below it, as for CODEOWNERS).
CREATE TABLE approval_rule_approvers (
  rule_id       uuid NOT NULL REFERENCES approval_rules(id) ON DELETE CASCADE,
  principal_id  uuid REFERENCES principals(id) ON DELETE CASCADE,
  team_id       uuid REFERENCES teams(id) ON DELETE CASCADE,
  CHECK (num_nonnulls(principal_id, team_id) = 1)
);
CREATE UNIQUE INDEX approval_rule_approvers_user ON approval_rule_approvers (rule_id, principal_id) WHERE principal_id IS NOT NULL;
CREATE UNIQUE INDEX approval_rule_approvers_team ON approval_rule_approvers (rule_id, team_id) WHERE team_id IS NOT NULL;
CREATE INDEX approval_rule_approvers_principal ON approval_rule_approvers (principal_id) WHERE principal_id IS NOT NULL;
CREATE INDEX approval_rule_approvers_team_id ON approval_rule_approvers (team_id) WHERE team_id IS NOT NULL;

ALTER TABLE approval_rules ENABLE ROW LEVEL SECURITY;
CREATE POLICY approval_rules_read ON approval_rules FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM repos r WHERE r.id = repo_id));
CREATE POLICY approval_rules_write ON approval_rules FOR ALL TO hagane_app
  USING ('repo.rulesets.write' = ANY(hagane_request_repo_perms(repo_id)))
  WITH CHECK ('repo.rulesets.write' = ANY(hagane_request_repo_perms(repo_id)));
GRANT SELECT, INSERT, UPDATE, DELETE ON approval_rules TO hagane_app;

ALTER TABLE approval_rule_approvers ENABLE ROW LEVEL SECURITY;
CREATE POLICY approval_rule_approvers_read ON approval_rule_approvers FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM approval_rules a WHERE a.id = rule_id));
CREATE POLICY approval_rule_approvers_write ON approval_rule_approvers FOR ALL TO hagane_app
  USING (EXISTS (SELECT 1 FROM approval_rules a WHERE a.id = rule_id AND 'repo.rulesets.write' = ANY(hagane_request_repo_perms(a.repo_id))))
  WITH CHECK (EXISTS (SELECT 1 FROM approval_rules a WHERE a.id = rule_id AND 'repo.rulesets.write' = ANY(hagane_request_repo_perms(a.repo_id))));
GRANT SELECT, INSERT, DELETE ON approval_rule_approvers TO hagane_app;

-- +goose StatementBegin
-- At most 50 rules a repo.
CREATE FUNCTION hagane_approval_rules_limit() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM 1 FROM repos WHERE id = NEW.repo_id FOR UPDATE;
  IF (SELECT count(*) FROM approval_rules WHERE repo_id = NEW.repo_id) >= 50 THEN
    RAISE EXCEPTION 'at most 50 approval rules' USING ERRCODE = 'check_violation', CONSTRAINT = 'approval_rules_limit';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd

-- An approver is a person of the repo's enterprise, or a team of its org,
-- whatever the server checked first; at most 50 people and 20 teams a rule.
-- +goose StatementBegin
CREATE FUNCTION hagane_approval_rule_approver_check() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r repos;
BEGIN
  SELECT x.* INTO r FROM repos x JOIN approval_rules a ON a.repo_id = x.id WHERE a.id = NEW.rule_id;
  IF NEW.principal_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM principals p WHERE p.id = NEW.principal_id
      AND p.kind = 'user' AND p.enterprise_id = r.enterprise_id AND p.deleted_at IS NULL)
    OR NEW.team_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM teams t WHERE t.id = NEW.team_id
      AND t.org_id = r.org_id AND t.deleted_at IS NULL) THEN
    RAISE EXCEPTION 'an approver of another enterprise or org' USING ERRCODE = 'check_violation', CONSTRAINT = 'approval_rule_approver';
  END IF;
  IF (SELECT count(*) FROM approval_rule_approvers WHERE rule_id = NEW.rule_id AND (principal_id IS NULL) = (NEW.principal_id IS NULL))
      >= (CASE WHEN NEW.principal_id IS NULL THEN 20 ELSE 50 END) THEN
    RAISE EXCEPTION 'too many approvers' USING ERRCODE = 'check_violation', CONSTRAINT = 'approval_rule_approvers_limit';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_approval_rules_limit(), hagane_approval_rule_approver_check() FROM PUBLIC;
CREATE TRIGGER approval_rules_limit BEFORE INSERT ON approval_rules FOR EACH ROW EXECUTE FUNCTION hagane_approval_rules_limit();
CREATE TRIGGER approval_rule_approver_check BEFORE INSERT ON approval_rule_approvers FOR EACH ROW
  EXECUTE FUNCTION hagane_approval_rule_approver_check();

-- +goose Down
DROP TABLE approval_rule_approvers;
DROP TABLE approval_rules;
DROP FUNCTION hagane_approval_rule_approver_check();
DROP FUNCTION hagane_approval_rules_limit();
