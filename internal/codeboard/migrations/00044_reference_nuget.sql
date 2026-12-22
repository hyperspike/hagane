-- +goose Up
-- NuGet packages' source comes from the GitHub tree at the commit their
-- nuspec records, the package itself verified by the registry's hash
-- ("sourcelink"; docs/decisions/reference-graphs.md).
ALTER TABLE reference_fetches DROP CONSTRAINT reference_fetches_verified_check;
ALTER TABLE reference_fetches ADD CONSTRAINT reference_fetches_verified_check
    CHECK (verified IN ('sumdb', 'proxy', 'index', 'integrity', 'digest', 'checksum', 'sourcelink'));
