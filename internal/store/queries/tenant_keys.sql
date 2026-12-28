-- name: TenantKey :many
-- The caller's enterprise's KEK (customer-kms.md): no row when they may
-- not read it, found false when there is none. Times not yet are epoch.
SELECT t.found::boolean AS found, t.provider::text AS provider, t.key::text AS key, t.options::jsonb AS options,
  t.generation::int AS generation, t.state::text AS state, t.state_reason::text AS state_reason,
  coalesce(t.state_changed_at, 'epoch')::timestamptz AS state_changed_at, coalesce(t.last_checked_at, 'epoch')::timestamptz AS last_checked_at,
  t.last_error::text AS last_error, t.deks::int AS deks, t.retired::int AS retired,
  coalesce(t.created_at, 'epoch')::timestamptz AS created_at, coalesce(t.updated_at, 'epoch')::timestamptz AS updated_at
FROM hagane_tenant_key() t;

-- name: TenantKeyDEKs :many
-- The caller's enterprise's DEKs, wrapped, to rewrap.
SELECT d.id::uuid AS id, d.scope::text AS scope, d.scope_id::uuid AS scope_id, d.wrapped::bytea AS wrapped,
  d.current::boolean AS current, d.generation::int AS generation
FROM hagane_tenant_key_deks() d;

-- name: TenantKeyPut :one
-- Sets the KEK with every DEK rewrapped: '' when done, forbidden or changed.
SELECT hagane_tenant_key_put(sqlc.arg(provider)::text, sqlc.arg(key)::text, sqlc.arg(options)::jsonb,
  sqlc.arg(generation)::int, sqlc.arg(deks)::jsonb, sqlc.arg(at)::timestamptz)::text AS result;

-- name: TenantKeyCheck :one
-- A check of an enterprise's KEK: the state it turned to, or ''.
SELECT hagane_tenant_key_check(sqlc.arg(enterprise_id)::uuid, sqlc.arg(ok)::boolean, sqlc.arg(refused)::boolean,
  sqlc.arg(error)::text, sqlc.arg(at)::timestamptz)::text AS state;

-- name: TenantDEK :many
-- A DEK by id, with its enterprise's KEK.
SELECT d.enterprise_id::uuid AS enterprise_id, d.scope::text AS scope, d.scope_id::uuid AS scope_id,
  d.wrapped::bytea AS wrapped, d.dek_generation::int AS dek_generation, d.current::boolean AS current,
  d.provider::text AS provider, d.key::text AS key, d.options::jsonb AS options, d.generation::int AS generation,
  d.state::text AS state
FROM hagane_tenant_dek(sqlc.arg(id)::uuid) d;

-- name: TenantDEKCurrent :many
-- A scope's enterprise, its KEK, and its current DEK.
SELECT d.enterprise_id::uuid AS enterprise_id, d.has_key::boolean AS has_key, d.provider::text AS provider,
  d.key::text AS key, d.options::jsonb AS options, d.generation::int AS generation, d.state::text AS state,
  d.dek_id::uuid AS dek_id, d.wrapped::bytea AS wrapped
FROM hagane_tenant_dek_current(sqlc.arg(scope)::text, sqlc.arg(scope_id)::uuid) d;

-- name: TenantDEKCreate :one
-- A scope's first DEK: the current one's id.
SELECT hagane_tenant_dek_create(sqlc.arg(id)::uuid, sqlc.arg(scope)::text, sqlc.arg(scope_id)::uuid,
  sqlc.arg(wrapped)::bytea, sqlc.arg(generation)::int, sqlc.arg(at)::timestamptz)::uuid AS id;

-- name: TenantKeys :many
-- Every enterprise with a KEK, for the key worker.
SELECT t.enterprise_id::uuid AS enterprise_id, t.slug::text AS slug, t.provider::text AS provider, t.key::text AS key,
  t.options::jsonb AS options, t.generation::int AS generation, t.state::text AS state,
  t.state_reason::text AS state_reason, coalesce(t.state_changed_at, 'epoch')::timestamptz AS state_changed_at, t.failures::int AS failures,
  coalesce(t.last_checked_at, 'epoch')::timestamptz AS last_checked_at, t.last_error::text AS last_error,
  t.dek_id::uuid AS dek_id, coalesce(t.dek_scope, '')::text AS dek_scope, t.dek_scope_id::uuid AS dek_scope_id,
  t.wrapped::bytea AS wrapped
FROM hagane_tenant_keys() t;

-- name: TenantResealCandidates :many
-- Sealed values due to be sealed again under an enterprise's own key.
SELECT c.tbl::text AS tbl, c.pk::text AS pk, c.value::text AS value, c.aad::text AS aad, c.scope::text AS scope,
  c.scope_id::uuid AS scope_id
FROM hagane_tenant_reseal_candidates(sqlc.arg(lim)::int) c;

-- name: TenantResealPut :one
-- Puts one back, if the row still holds what was read.
SELECT hagane_tenant_reseal_put(sqlc.arg(tbl)::text, sqlc.arg(pk)::text, sqlc.arg(old)::text, sqlc.arg(new)::text)::boolean AS put;

-- name: TenantOrgEnterprise :one
-- The enterprise of the org with login, for git's lock.
SELECT enterprise_id::uuid FROM orgs WHERE lower(login) = lower(sqlc.arg(login)::text) AND deleted_at IS NULL;
