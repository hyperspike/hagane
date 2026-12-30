-- name: Licence :one
SELECT coalesce(raw, '')::text AS raw, coalesce(seats, 0)::int AS seats, coalesce(installed_at, 'epoch')::timestamptz AS installed_at,
       coalesce(installed_by, '')::text AS installed_by, trial_started::timestamptz AS trial_started,
       seen_until::timestamptz AS seen_until, seats_used::int AS seats_used, enforced::boolean AS enforced
FROM hagane_licence();

-- name: LicenceInstall :one
SELECT hagane_licence_install(@raw::text, @id::uuid, @customer::text, @issued::timestamptz, @starts::timestamptz,
  @expires::timestamptz, @seats::int, @installed_by::text, @now::timestamptz, @force::boolean)::text;

-- name: LicenceSeen :one
SELECT hagane_licence_seen(@now::timestamptz)::timestamptz;

-- name: LicenceSeatRefused :exec
SELECT hagane_licence_seat_refused(@enterprise_id::uuid, @login::text, @via::text, @now::timestamptz);

-- name: LicenceEnforce :one
SELECT hagane_licence_enforce(@enforced::boolean, @now::timestamptz)::boolean;
