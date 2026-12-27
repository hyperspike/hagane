-- Packages, R4 (docs/design/registry.md §8): collecting the storage
-- registry's blobs while it runs. Postgres knows every blob a repo has
-- (package_blobs) and every manifest (package_manifests, and the deleted
-- ones still queued in package_garbage). A blob in the bucket that none of
-- them names is garbage, and Hagane deletes it there itself.
--
-- The race is a push that reuses a blob as it's being deleted: distribution
-- finds the bytes there, keeps them, and Hagane records the blob after
-- distribution answers. So before the door forwards anything that may
-- store or name a blob (an upload's last request, a mount, a manifest), it
-- takes a lease on its digest, and drops it once it has recorded what
-- distribution did. The collector deletes a digest only under an exclusive
-- lock on it, with no lease and nothing naming it; a lease is taken under
-- the same lock, shared. Either the lease comes first, and the collector
-- leaves the blob, or the deletion does, and the push stores it again.
-- A lease a crash left behind stops counting after a day.

-- +goose Up
CREATE TABLE package_leases (
  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  digest     text NOT NULL,
  taken_at   timestamptz NOT NULL
);
CREATE INDEX package_leases_digest ON package_leases (digest);
ALTER TABLE package_leases ENABLE ROW LEVEL SECURITY; -- no policies: the functions are the way in

CREATE INDEX package_blobs_digest ON package_blobs (digest);
CREATE INDEX package_manifests_digest ON package_manifests (digest);
CREATE INDEX package_garbage_digest ON package_garbage (digest);

-- +goose StatementBegin
-- Takes a lease on digests, for a push the caller may make to repo rid,
-- and gives its id.
CREATE FUNCTION hagane_package_lease(rid uuid, digests text[], now_at timestamptz) RETURNS bigint[]
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE d text; ids bigint[] := '{}'; id_ bigint;
BEGIN
  PERFORM hagane_package_writes(rid);
  FOREACH d IN ARRAY (SELECT array_agg(DISTINCT x ORDER BY x) FROM unnest(digests) x) LOOP
    PERFORM pg_advisory_xact_lock_shared(hashtextextended('package-blob:' || d, 0));
    INSERT INTO package_leases (digest, taken_at) VALUES (d, now_at) RETURNING id INTO id_;
    ids := ids || id_;
  END LOOP;
  RETURN ids;
END $$;

-- Drops leases; and those a crash left, a day old.
CREATE FUNCTION hagane_package_unlease(ids bigint[], now_at timestamptz) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  DELETE FROM package_leases l WHERE l.id = ANY(ids) OR l.taken_at < now_at - interval '1 day'
$$;

-- For the collector: of digests, those nothing names. A layer freed since
-- freed_since may still be named by a push (hagane_package_blob), so it
-- stays; so does one with a lease less than a day old.
CREATE FUNCTION hagane_package_unnamed(digests text[], freed_since timestamptz, now_at timestamptz) RETURNS text[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN ARRAY(SELECT d FROM unnest(digests) d
    WHERE NOT EXISTS (SELECT 1 FROM package_blobs b WHERE b.digest = d AND (b.freed_at IS NULL OR b.freed_at > freed_since))
      AND NOT EXISTS (SELECT 1 FROM package_manifests m WHERE m.digest = d)
      AND NOT EXISTS (SELECT 1 FROM package_garbage g WHERE g.digest = d)
      AND NOT EXISTS (SELECT 1 FROM package_leases l WHERE l.digest = d AND l.taken_at > now_at - interval '1 day')
    ORDER BY d);
END $$;

-- For the collector: locks digest_ against leases until the transaction
-- ends, and says whether nothing names it still.
CREATE FUNCTION hagane_package_collect(digest_ text, freed_since timestamptz, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  PERFORM pg_advisory_xact_lock(hashtextextended('package-blob:' || digest_, 0));
  RETURN cardinality(hagane_package_unnamed(ARRAY[digest_], freed_since, now_at)) = 1;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_package_lease(uuid, text[], timestamptz), hagane_package_unlease(bigint[], timestamptz),
  hagane_package_unnamed(text[], timestamptz, timestamptz), hagane_package_collect(text, timestamptz, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_package_lease(uuid, text[], timestamptz), hagane_package_unlease(bigint[], timestamptz),
  hagane_package_unnamed(text[], timestamptz, timestamptz), hagane_package_collect(text, timestamptz, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_package_collect(text, timestamptz, timestamptz);
DROP FUNCTION hagane_package_unnamed(text[], timestamptz, timestamptz);
DROP FUNCTION hagane_package_unlease(bigint[], timestamptz);
DROP FUNCTION hagane_package_lease(uuid, text[], timestamptz);
DROP INDEX package_garbage_digest;
DROP INDEX package_manifests_digest;
DROP INDEX package_blobs_digest;
DROP TABLE package_leases;
