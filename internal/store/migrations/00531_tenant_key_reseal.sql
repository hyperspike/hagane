-- +goose Up
-- Lazy re-encryption under an enterprise's own key (customer-kms.md §5).
--
-- The key worker asks for a batch of sealed values that are due: those
-- under a retired DEK (after a rotation), and those the instance's store
-- sealed in an enterprise that has a KEK of its own since (so setting one
-- brings what was there before under it). For each it gets what the value
-- is bound to (its associated data, as the code that seals it builds it)
-- and the scope whose DEK it goes under. It opens and seals the value
-- again and puts it back only if the row still holds what it read.
--
-- Not here: import_app_flows and org_import_sources, whose secrets last
-- only as long as a sign-in or an import.

-- +goose StatementBegin
CREATE FUNCTION hagane_tenant_reseal_due(value text, eid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE
    WHEN value ~ '^hgs1:dek:[0-9a-f-]{36}:' THEN EXISTS (SELECT 1 FROM tenant_deks d JOIN tenant_keys k ON k.enterprise_id = d.enterprise_id
      WHERE d.id = split_part(value, ':', 3)::uuid AND NOT d.current AND k.state = 'available')
    WHEN value LIKE 'hgs1:%' THEN EXISTS (SELECT 1 FROM tenant_keys k WHERE k.enterprise_id = eid AND k.state = 'available')
    ELSE false END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Up to lim due values from each sealed column, for the key worker.
CREATE FUNCTION hagane_tenant_reseal_candidates(lim int)
RETURNS TABLE (tbl text, pk text, value text, aad text, scope text, scope_id uuid)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY (SELECT 'identity_providers', p.id::text, p.client_secret, 'hagane:identity_providers.client_secret:' || p.id,
      'enterprise', p.enterprise_id
    FROM identity_providers p WHERE hagane_tenant_reseal_due(p.client_secret, p.enterprise_id) LIMIT lim);
  RETURN QUERY (SELECT 'saml_sp_keys', s.id::text, s.sealed_key, 'hagane:saml_sp_keys.sealed_key:' || s.provider_id || ':' || s.id,
      'enterprise', p.enterprise_id
    FROM saml_sp_keys s JOIN identity_providers p ON p.id = s.provider_id
    WHERE hagane_tenant_reseal_due(s.sealed_key, p.enterprise_id) LIMIT lim);
  RETURN QUERY (SELECT 'audit_streams', a.id::text, a.secret, 'hagane:audit_streams.secret:' || a.id, 'enterprise', a.enterprise_id
    FROM audit_streams a WHERE hagane_tenant_reseal_due(a.secret, a.enterprise_id) LIMIT lim);
  RETURN QUERY (SELECT 'webhooks', w.id::text, w.secret, 'hagane:webhooks.secret:' || w.id,
      CASE WHEN w.org_id IS NULL THEN 'enterprise' ELSE 'org' END, coalesce(w.org_id, w.enterprise_id)
    FROM webhooks w WHERE hagane_tenant_reseal_due(w.secret, w.enterprise_id) LIMIT lim);
  RETURN QUERY (SELECT 'actions_secrets', s.org_id || '/' || coalesce(s.repo_id::text, '') || '/' || s.name, s.sealed,
      'hagane:actions_secrets.sealed:' || coalesce(s.repo_id, s.org_id) || '/' || s.name, 'org', s.org_id
    FROM actions_secrets s WHERE hagane_tenant_reseal_due(s.sealed, s.enterprise_id) LIMIT lim);
  RETURN QUERY (SELECT 'environment_inputs', i.environment_id || '/' || i.name, i.value,
      'hagane:environment_inputs.value:' || i.environment_id || '/' || i.name, 'org', r.org_id
    FROM environment_inputs i JOIN environments e ON e.id = i.environment_id JOIN repos r ON r.id = e.repo_id
    WHERE i.kind = 'secret' AND hagane_tenant_reseal_due(i.value, e.enterprise_id) LIMIT lim);
  RETURN QUERY (SELECT 'import_connections', c.id::text, c.secret, 'hagane:import_connections.secret:' || c.id,
      'enterprise', c.enterprise_id
    FROM import_connections c WHERE hagane_tenant_reseal_due(c.secret, c.enterprise_id) LIMIT lim);
  RETURN QUERY (SELECT 'repo_mirrors', m.id::text, m.secret, 'hagane:repo_mirrors.secret:' || m.id, 'org', r.org_id
    FROM repo_mirrors m JOIN repos r ON r.id = m.repo_id WHERE hagane_tenant_reseal_due(m.secret, r.enterprise_id) LIMIT lim);
  RETURN QUERY (SELECT 'jira_connections', j.org_id::text, j.secret, 'hagane:jira_connections.secret:' || j.org_id, 'org', j.org_id
    FROM jira_connections j WHERE hagane_tenant_reseal_due(j.secret, j.enterprise_id) LIMIT lim);
  RETURN QUERY (SELECT 'slack_workspaces', s.org_id::text, s.bot_token, 'hagane:slack_workspaces.bot_token:' || s.org_id, 'org', s.org_id
    FROM slack_workspaces s JOIN orgs o ON o.id = s.org_id WHERE hagane_tenant_reseal_due(s.bot_token, o.enterprise_id) LIMIT lim);
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Puts back a value sealed again, if the row still holds old: whether it
-- did.
CREATE FUNCTION hagane_tenant_reseal_put(tbl text, pk text, old text, new text) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  IF NOT starts_with(new, 'hgs1:dek:') THEN
    RAISE EXCEPTION 'not sealed under a DEK';
  END IF;
  CASE tbl
  WHEN 'identity_providers' THEN UPDATE identity_providers SET client_secret = new WHERE id::text = pk AND client_secret = old;
  WHEN 'saml_sp_keys' THEN UPDATE saml_sp_keys SET sealed_key = new WHERE id::text = pk AND sealed_key = old;
  WHEN 'audit_streams' THEN UPDATE audit_streams SET secret = new WHERE id::text = pk AND secret = old;
  WHEN 'webhooks' THEN UPDATE webhooks SET secret = new WHERE id::text = pk AND secret = old;
  WHEN 'actions_secrets' THEN UPDATE actions_secrets SET sealed = new
    WHERE org_id || '/' || coalesce(repo_id::text, '') || '/' || name = pk AND sealed = old;
  WHEN 'environment_inputs' THEN UPDATE environment_inputs SET value = new
    WHERE kind = 'secret' AND environment_id || '/' || name = pk AND value = old;
  WHEN 'import_connections' THEN UPDATE import_connections SET secret = new WHERE id::text = pk AND secret = old;
  WHEN 'repo_mirrors' THEN UPDATE repo_mirrors SET secret = new WHERE id::text = pk AND secret = old;
  WHEN 'jira_connections' THEN UPDATE jira_connections SET secret = new WHERE org_id::text = pk AND secret = old;
  WHEN 'slack_workspaces' THEN UPDATE slack_workspaces SET bot_token = new WHERE org_id::text = pk AND bot_token = old;
  ELSE RAISE EXCEPTION 'no sealed column %', tbl;
  END CASE;
  RETURN FOUND;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_tenant_reseal_due(text, uuid), hagane_tenant_reseal_candidates(int),
  hagane_tenant_reseal_put(text, text, text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_tenant_reseal_candidates(int), hagane_tenant_reseal_put(text, text, text, text) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_tenant_reseal_put(text, text, text, text);
DROP FUNCTION hagane_tenant_reseal_candidates(int);
DROP FUNCTION hagane_tenant_reseal_due(text, uuid);
