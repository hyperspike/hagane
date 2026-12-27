-- The dependency proxy's upstreams (00305) aren't in an org's export: a
-- password is sealed to this installation, and the cache is a copy of
-- other registries'. 00277's hagane_export_left_out counts them.

-- +goose Up
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_left_out(oid uuid) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN hagane_org_import_left('slack_workspaces', (SELECT count(*) FROM slack_workspaces w WHERE w.org_id = oid),
      'a Slack workspace is installed for one org, with its bot''s token, which never leaves Hagane: connect Slack again in the new org')
    || hagane_org_import_left('jira_connections', (SELECT count(*) FROM jira_connections c WHERE c.org_id = oid),
      'a Jira connection holds its OAuth secret, which never leaves Hagane: connect Jira again in the new org')
    || hagane_org_import_left('package_upstreams', (SELECT count(*) FROM package_upstreams u WHERE u.org_id = oid),
      'a dependency proxy upstream''s password is sealed to this Hagane, and its cache is a copy of another registry''s: set the upstreams again in the new org');
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_left_out(oid uuid) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN hagane_org_import_left('slack_workspaces', (SELECT count(*) FROM slack_workspaces w WHERE w.org_id = oid),
      'a Slack workspace is installed for one org, with its bot''s token, which never leaves Hagane: connect Slack again in the new org')
    || hagane_org_import_left('jira_connections', (SELECT count(*) FROM jira_connections c WHERE c.org_id = oid),
      'a Jira connection holds its OAuth secret, which never leaves Hagane: connect Jira again in the new org');
END $$;
-- +goose StatementEnd
