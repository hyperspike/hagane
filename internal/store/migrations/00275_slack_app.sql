-- +goose Up
-- The Slack app (docs/design/everyday.md, D12): one Slack app per Hagane,
-- its operator's (HAGANE_SLACK_*), installed in an org's workspace by the
-- org's admins. It unfurls links to what anyone may read, and answers
-- /hagane as the Slack user's linked Hagane account, to them alone.

CREATE TABLE slack_workspaces (
  org_id       uuid PRIMARY KEY REFERENCES orgs(id) ON DELETE CASCADE,
  team_id      text NOT NULL UNIQUE CHECK (team_id ~ '^[A-Z0-9]{1,32}$'),
  team_name    text NOT NULL DEFAULT '',
  bot_user_id  text NOT NULL DEFAULT '',
  bot_token    text NOT NULL, -- sealed, slack_workspaces/bot_token/<org id>
  installed_by uuid REFERENCES principals(id) ON DELETE SET NULL,
  installed_at timestamptz NOT NULL
);
ALTER TABLE slack_workspaces ENABLE ROW LEVEL SECURITY;
CREATE POLICY slack_workspaces_admin ON slack_workspaces FOR ALL TO hagane_app
  USING ('org.integrations.write' = ANY(hagane_request_org_perms(org_id)))
  WITH CHECK ('org.integrations.write' = ANY(hagane_request_org_perms(org_id)));
GRANT SELECT, INSERT, UPDATE, DELETE ON slack_workspaces TO hagane_app;

-- A Slack user's Hagane account, linked by them from both sides: /hagane
-- login in Slack, then the link it gives, opened signed in to Hagane.
CREATE TABLE slack_users (
  team_id       text NOT NULL REFERENCES slack_workspaces(team_id) ON DELETE CASCADE ON UPDATE CASCADE,
  slack_user_id text NOT NULL CHECK (slack_user_id ~ '^[A-Z0-9]{1,32}$'),
  principal_id  uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
  linked_at     timestamptz NOT NULL,
  PRIMARY KEY (team_id, slack_user_id)
);
CREATE INDEX slack_users_principal ON slack_users (principal_id);
ALTER TABLE slack_users ENABLE ROW LEVEL SECURITY;
CREATE POLICY slack_users_own ON slack_users FOR SELECT TO hagane_app USING (principal_id = hagane_current_principal());
GRANT SELECT ON slack_users TO hagane_app;

-- An install or a link under way: its state's hash, for an hour.
CREATE TABLE slack_flows (
  state_hash    bytea PRIMARY KEY,
  kind          text NOT NULL CHECK (kind IN ('install', 'link')),
  org_id        uuid REFERENCES orgs(id) ON DELETE CASCADE,
  principal_id  uuid REFERENCES principals(id) ON DELETE CASCADE,
  team_id       text,
  slack_user_id text,
  expires_at    timestamptz NOT NULL,
  CHECK (kind = 'install' AND org_id IS NOT NULL AND principal_id IS NOT NULL
      OR kind = 'link' AND team_id IS NOT NULL AND slack_user_id IS NOT NULL)
);
ALTER TABLE slack_flows ENABLE ROW LEVEL SECURITY;
CREATE POLICY slack_flows_install ON slack_flows FOR ALL TO hagane_app
  USING (kind = 'install' AND principal_id = hagane_current_principal()
    AND 'org.integrations.write' = ANY(hagane_request_org_perms(org_id)))
  WITH CHECK (kind = 'install' AND principal_id = hagane_current_principal()
    AND 'org.integrations.write' = ANY(hagane_request_org_perms(org_id)));
GRANT SELECT, INSERT, DELETE ON slack_flows TO hagane_app;

-- +goose StatementBegin
-- A workspace, for Slack's requests, which come as no one: its org, its
-- enterprise and its sealed token.
CREATE FUNCTION hagane_slack_workspace(team text)
RETURNS TABLE (org_id uuid, enterprise_id uuid, org_login text, bot_token text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT w.org_id, o.enterprise_id, o.login, w.bot_token FROM slack_workspaces w JOIN orgs o ON o.id = w.org_id AND o.deleted_at IS NULL
  WHERE w.team_id = team
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_slack_workspace(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_slack_workspace(text) TO hagane_app;

-- +goose StatementBegin
-- A Slack user's linked account: a person of the workspace's enterprise.
CREATE FUNCTION hagane_slack_user(team text, slack_user text) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT u.principal_id FROM slack_users u
  JOIN slack_workspaces w ON w.team_id = u.team_id
  JOIN orgs o ON o.id = w.org_id
  JOIN principals p ON p.id = u.principal_id AND p.enterprise_id = o.enterprise_id AND p.kind = 'user' AND p.deleted_at IS NULL AND p.frozen_at IS NULL
  WHERE u.team_id = team AND u.slack_user_id = slack_user
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_slack_user(text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_slack_user(text, text) TO hagane_app;

-- +goose StatementBegin
-- /hagane login: a link flow for the Slack user, as no one.
CREATE FUNCTION hagane_slack_link_begin(team text, slack_user text, hash bytea, until timestamptz) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  DELETE FROM slack_flows WHERE expires_at < now() - interval '1 day';
  INSERT INTO slack_flows (state_hash, kind, team_id, slack_user_id, expires_at)
  SELECT hash, 'link', team, slack_user, until WHERE EXISTS (SELECT 1 FROM slack_workspaces WHERE team_id = team)
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_slack_link_begin(text, text, bytea, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_slack_link_begin(text, text, bytea, timestamptz) TO hagane_app;

-- +goose StatementBegin
-- The link opened by the caller: their account, if they are a person of
-- the workspace's enterprise. The workspace's team name, or nothing.
CREATE FUNCTION hagane_slack_link_finish(hash bytea, at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE f slack_flows; name text;
BEGIN
  DELETE FROM slack_flows WHERE state_hash = hash AND kind = 'link' AND expires_at > at RETURNING * INTO f;
  IF NOT FOUND THEN
    RETURN NULL;
  END IF;
  SELECT w.team_name INTO name FROM slack_workspaces w JOIN orgs o ON o.id = w.org_id
  JOIN principals p ON p.id = hagane_current_principal() AND p.enterprise_id = o.enterprise_id AND p.kind = 'user'
  WHERE w.team_id = f.team_id;
  IF NOT FOUND THEN
    RETURN NULL;
  END IF;
  INSERT INTO slack_users (team_id, slack_user_id, principal_id, linked_at) VALUES (f.team_id, f.slack_user_id, hagane_current_principal(), at)
  ON CONFLICT (team_id, slack_user_id) DO UPDATE SET principal_id = EXCLUDED.principal_id, linked_at = EXCLUDED.linked_at;
  RETURN coalesce(name, '');
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_slack_link_finish(bytea, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_slack_link_finish(bytea, timestamptz) TO hagane_app;

-- +goose StatementBegin
-- /hagane logout, as no one.
CREATE FUNCTION hagane_slack_unlink(team text, slack_user text) RETURNS boolean
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH d AS (DELETE FROM slack_users WHERE team_id = team AND slack_user_id = slack_user RETURNING 1) SELECT EXISTS (SELECT 1 FROM d)
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_slack_unlink(text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_slack_unlink(text, text) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_slack_unlink(text, text);
DROP FUNCTION hagane_slack_link_finish(bytea, timestamptz);
DROP FUNCTION hagane_slack_link_begin(text, text, bytea, timestamptz);
DROP FUNCTION hagane_slack_user(text, text);
DROP FUNCTION hagane_slack_workspace(text);
DROP TABLE slack_flows;
DROP TABLE slack_users;
DROP TABLE slack_workspaces;
