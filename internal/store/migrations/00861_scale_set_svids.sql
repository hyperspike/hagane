-- +goose Up
-- +goose StatementBegin

-- Whether the caller's credential manages s: it is s's credential, or was
-- rotated from it (at any remove), or s's credential is gone and the
-- caller is the principal that held it; or both are SVIDs of the same bot.
-- A scaler on SPIFFE presents a new JWT-SVID every few minutes, and each
-- is a credential of its own, while the one it registered with lives on
-- until it expires. A bot has one SPIFFE ID, so its SVIDs are one
-- workload's.
CREATE OR REPLACE FUNCTION hagane_scale_set_manages(s runner_scale_sets) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH RECURSIVE chain(id, depth) AS (
    SELECT c.rotated_from, 1 FROM credentials c WHERE c.id = hagane_current_credential() AND c.rotated_from IS NOT NULL
    UNION ALL
    SELECT c.rotated_from, ch.depth + 1 FROM credentials c JOIN chain ch ON c.id = ch.id
    WHERE c.rotated_from IS NOT NULL AND ch.depth < 1000)
  SELECT hagane_current_credential() IS NOT NULL AND (
    s.credential_id = hagane_current_credential()
    OR (s.credential_id IS NULL AND s.principal_id = hagane_current_principal())
    OR (s.credential_id IS NOT NULL AND EXISTS (SELECT 1 FROM chain WHERE chain.id = s.credential_id))
    OR (s.principal_id = hagane_current_principal() AND EXISTS (
          SELECT 1 FROM credentials mine, credentials held
          WHERE mine.id = hagane_current_credential() AND mine.kind = 'svid'
            AND held.id = s.credential_id AND held.kind = 'svid' AND held.principal_id = mine.principal_id)))
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_scale_set_manages(s runner_scale_sets) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH RECURSIVE chain(id, depth) AS (
    SELECT c.rotated_from, 1 FROM credentials c WHERE c.id = hagane_current_credential() AND c.rotated_from IS NOT NULL
    UNION ALL
    SELECT c.rotated_from, ch.depth + 1 FROM credentials c JOIN chain ch ON c.id = ch.id
    WHERE c.rotated_from IS NOT NULL AND ch.depth < 1000)
  SELECT hagane_current_credential() IS NOT NULL AND (
    s.credential_id = hagane_current_credential()
    OR (s.credential_id IS NULL AND s.principal_id = hagane_current_principal())
    OR (s.credential_id IS NOT NULL AND EXISTS (SELECT 1 FROM chain WHERE chain.id = s.credential_id)))
$$;
-- +goose StatementEnd
