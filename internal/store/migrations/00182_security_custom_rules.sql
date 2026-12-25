-- +goose Up
-- Custom detection rules (docs/design/security-signals.md §4.4): an
-- enterprise's, or an org's, which see only signals with its org_id. A
-- rule is data, as built-ins are: definition is the API's
-- SecurityRuleDefinition, checked by the server before it's stored. A
-- custom rule keeps its own mode and exclusions here; built-ins keep
-- theirs in security_rule_settings. Ids are unique in the enterprise and
-- never a built-in's (the server checks that).

CREATE TABLE security_rules (
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  org_id        uuid REFERENCES orgs ON DELETE CASCADE,
  id            text NOT NULL CHECK (id ~ '^[a-z0-9][a-z0-9-]{1,62}$'),
  definition    jsonb NOT NULL,
  mode          text NOT NULL CHECK (mode IN ('off', 'notify', 'enforce')),
  exclusions    uuid[] NOT NULL DEFAULT '{}',
  created_at    timestamptz NOT NULL,
  created_by    uuid REFERENCES principals ON DELETE SET NULL,
  updated_at    timestamptz NOT NULL,
  updated_by    uuid REFERENCES principals ON DELETE SET NULL,
  PRIMARY KEY (enterprise_id, id)
);
CREATE INDEX security_rules_org ON security_rules (org_id) WHERE org_id IS NOT NULL;
ALTER TABLE security_rules ENABLE ROW LEVEL SECURITY;

-- +goose StatementBegin
-- The custom rules scope oid's security readers see: the enterprise's
-- (oid NULL) see every one; an org's see the enterprise's own and the
-- org's.
CREATE FUNCTION hagane_security_rules(oid uuid)
RETURNS TABLE (org_login text, id text, definition jsonb, mode text, exclusions text[], created_at timestamptz,
  updated_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_security_may(oid, CASE WHEN oid IS NULL THEN 'enterprise.security.read' ELSE 'org.security.read' END) THEN
    RETURN;
  END IF;
  RETURN QUERY SELECT coalesce(o.login::text, ''), r.id, r.definition, r.mode,
    ARRAY(SELECT p.login::text FROM principals p WHERE p.id = ANY(r.exclusions) ORDER BY lower(p.login)), r.created_at, r.updated_at
  FROM security_rules r LEFT JOIN orgs o ON o.id = r.org_id
  WHERE r.enterprise_id = hagane_current_enterprise() AND (oid IS NULL OR r.org_id IS NULL OR r.org_id = oid)
  ORDER BY r.org_id NULLS FIRST, r.id;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Makes (create_) or replaces a custom rule of scope oid. NULL definition,
-- mode or exclusions leave those as they are. '' when done; 'forbidden';
-- 'exists' (create_, the id is taken); 'not_found' (not create_, no such
-- rule in this scope: an org can't change the enterprise's); or
-- 'unknown:<login>'.
CREATE FUNCTION hagane_put_security_rule(oid uuid, rid text, def jsonb, mode_ text, exclusions_ text[], create_ boolean,
  at_ timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  eid uuid := hagane_current_enterprise();
  ids uuid[];
  missing text;
BEGIN
  IF NOT hagane_security_may(oid, CASE WHEN oid IS NULL THEN 'enterprise.security.write' ELSE 'org.security.write' END) THEN
    RETURN 'forbidden';
  END IF;
  IF exclusions_ IS NOT NULL THEN
    SELECT l INTO missing FROM unnest(exclusions_) l
    WHERE NOT EXISTS (SELECT 1 FROM principals p WHERE lower(p.login) = lower(l) AND p.enterprise_id = eid AND p.deleted_at IS NULL)
    LIMIT 1;
    IF missing IS NOT NULL THEN
      RETURN 'unknown:' || missing;
    END IF;
    ids := ARRAY(SELECT p.id FROM principals p WHERE lower(p.login) IN (SELECT lower(l) FROM unnest(exclusions_) l)
                 AND p.enterprise_id = eid AND p.deleted_at IS NULL);
  END IF;
  IF create_ THEN
    INSERT INTO security_rules (enterprise_id, org_id, id, definition, mode, exclusions, created_at, created_by, updated_at, updated_by)
    VALUES (eid, oid, rid, def, coalesce(mode_, 'notify'), coalesce(ids, '{}'), at_, hagane_current_principal(), at_,
      hagane_current_principal())
    ON CONFLICT (enterprise_id, id) DO NOTHING;
    RETURN CASE WHEN FOUND THEN '' ELSE 'exists' END;
  END IF;
  UPDATE security_rules r SET definition = coalesce(def, r.definition), mode = coalesce(mode_, r.mode),
    exclusions = coalesce(ids, r.exclusions), updated_at = at_, updated_by = hagane_current_principal()
  WHERE r.enterprise_id = eid AND r.id = rid AND r.org_id IS NOT DISTINCT FROM oid;
  RETURN CASE WHEN FOUND THEN '' ELSE 'not_found' END;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Deletes scope oid's custom rule rid: '', 'forbidden' or 'not_found'.
-- Its findings stay.
CREATE FUNCTION hagane_delete_security_rule(oid uuid, rid text) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_security_may(oid, CASE WHEN oid IS NULL THEN 'enterprise.security.write' ELSE 'org.security.write' END) THEN
    RETURN 'forbidden';
  END IF;
  DELETE FROM security_rules r WHERE r.enterprise_id = hagane_current_enterprise() AND r.id = rid AND r.org_id IS NOT DISTINCT FROM oid;
  RETURN CASE WHEN FOUND THEN '' ELSE 'not_found' END;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Every custom rule, for the detector.
CREATE FUNCTION hagane_security_rules_all()
RETURNS TABLE (enterprise_id uuid, org_id uuid, id text, definition jsonb, mode text, exclusions uuid[], updated_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT r.enterprise_id, r.org_id, r.id, r.definition, r.mode, r.exclusions, r.updated_at FROM security_rules r;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The enterprise's settings for the built-ins, for an org's security
-- readers: its rules read the org's signals too, and the org's owners see
-- how (they change them only as the enterprise's).
CREATE FUNCTION hagane_security_rule_settings_for(oid uuid)
RETURNS TABLE (rule_id text, mode text, thresholds integer[], exclusions text[], updated_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_security_may(oid, 'org.security.read') THEN
    RETURN;
  END IF;
  RETURN QUERY SELECT s.rule_id, s.mode, s.thresholds,
    ARRAY(SELECT p.login::text FROM principals p WHERE p.id = ANY(s.exclusions) ORDER BY lower(p.login)), s.updated_at
  FROM security_rule_settings s WHERE s.enterprise_id = hagane_current_enterprise();
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_security_rule_settings_for(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_security_rule_settings_for(uuid) TO hagane_app;

REVOKE ALL ON FUNCTION hagane_security_rules(uuid), hagane_put_security_rule(uuid, text, jsonb, text, text[], boolean, timestamptz),
  hagane_delete_security_rule(uuid, text), hagane_security_rules_all() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_security_rules(uuid), hagane_put_security_rule(uuid, text, jsonb, text, text[], boolean, timestamptz),
  hagane_delete_security_rule(uuid, text), hagane_security_rules_all() TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_security_rule_settings_for(uuid);
DROP FUNCTION hagane_security_rules_all();
DROP FUNCTION hagane_delete_security_rule(uuid, text);
DROP FUNCTION hagane_put_security_rule(uuid, text, jsonb, text, text[], boolean, timestamptz);
DROP FUNCTION hagane_security_rules(uuid);
DROP TABLE security_rules;
