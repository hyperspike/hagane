-- +goose Up
-- Licence policies (docs/design/licence-compliance.md): what the licences
-- of a repo's dependencies may be. One for the enterprise (org_id NULL)
-- and one per org; every one that applies to a repo does, and the most
-- restrictive wins, as with rulesets. Merging is blocked only where a
-- ruleset's licence_compliance rule applies.
--
--   rules:    [{"licence": SPDX id or expression, "action": allow | review | deny, "note": ...}, ...]
--   unlisted: the action for a known licence no rule names
--   unknown:  the action for a dependency version whose licence isn't known
--   ignored:  dependencies ("ecosystem:name") this policy exempts
CREATE TABLE licence_policies (
  id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id    uuid NOT NULL REFERENCES enterprises,
  org_id           uuid,
  rules            jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(rules) = 'array' AND jsonb_array_length(rules) <= 500),
  unlisted         text NOT NULL DEFAULT 'allow' CHECK (unlisted IN ('allow', 'review', 'deny')),
  unknown          text NOT NULL DEFAULT 'allow' CHECK (unknown IN ('allow', 'review', 'deny')),
  ignored          text[] NOT NULL DEFAULT '{}' CHECK (cardinality(ignored) <= 500),
  skip_development boolean NOT NULL DEFAULT false,
  updated_by       uuid REFERENCES principals,
  updated_at       timestamptz NOT NULL,
  FOREIGN KEY (org_id, enterprise_id) REFERENCES orgs (id, enterprise_id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX licence_policies_enterprise ON licence_policies (enterprise_id) WHERE org_id IS NULL;
CREATE UNIQUE INDEX licence_policies_org ON licence_policies (org_id) WHERE org_id IS NOT NULL;

-- Visible in the tenant, as rulesets are: a repo's reader is told what its
-- dependencies' licences break, and the API gates reading the policy
-- itself by the layer's rulesets permission. Written by who may write the
-- layer's rulesets.
ALTER TABLE licence_policies ENABLE ROW LEVEL SECURITY;
CREATE POLICY licence_policies_tenant ON licence_policies FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise());
CREATE POLICY licence_policies_insert ON licence_policies FOR INSERT TO hagane_app
  WITH CHECK (hagane_ruleset_writable(enterprise_id, org_id, NULL));
CREATE POLICY licence_policies_update ON licence_policies FOR UPDATE TO hagane_app
  USING (hagane_ruleset_writable(enterprise_id, org_id, NULL))
  WITH CHECK (hagane_ruleset_writable(enterprise_id, org_id, NULL));
CREATE POLICY licence_policies_delete ON licence_policies FOR DELETE TO hagane_app
  USING (hagane_ruleset_writable(enterprise_id, org_id, NULL));
GRANT SELECT, INSERT, UPDATE, DELETE ON licence_policies TO hagane_app;

-- +goose Down
DROP TABLE licence_policies;
