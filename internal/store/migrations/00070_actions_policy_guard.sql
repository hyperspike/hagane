-- +goose Up
-- The policy repo's guard (S4 A8). Its policy file loosens Actions for the
-- whole org, so its protection must be out of the org's reach: only an
-- enterprise ruleset with no bypass actors counts, which no org owner can
-- change, disable or bypass. This lists those that may apply to repo rid.
-- +goose StatementBegin
CREATE FUNCTION hagane_actions_policy_guards(rid uuid) RETURNS uuid[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN coalesce((SELECT array_agg(r.id ORDER BY r.id) FROM repos p JOIN orgs o ON o.id = p.org_id
    JOIN rulesets r ON r.enterprise_id = o.enterprise_id AND r.org_id IS NULL AND r.repo_id IS NULL
    WHERE p.id = rid AND r.deleted_at IS NULL AND r.enforcement = 'active' AND r.bypass = '[]'::jsonb), '{}');
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_actions_policy_guards(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_policy_guards(uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_actions_policy_guards(uuid);
