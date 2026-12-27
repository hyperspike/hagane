-- +goose Up
-- Org labels (docs/design/everyday.md, D5): an org's labels show in every
-- repo of the org, and a change to one shows everywhere. Each repo holds a
-- copy (labels.org_label_id), so issues, filters, search and webhooks treat
-- it as any other label; these triggers keep the copies in step. A repo's
-- own label of the same name, made first, keeps the org's hidden there.
CREATE TABLE org_labels (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id      uuid NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
  name        text NOT NULL CHECK (length(name) BETWEEN 1 AND 50 AND name !~ '[[:cntrl:]]'),
  color       text NOT NULL CHECK (color ~ '^#[0-9a-f]{6}$'),
  description text NOT NULL DEFAULT '' CHECK (length(description) <= 200),
  exclusive   boolean NOT NULL DEFAULT false,
  created_at  timestamptz NOT NULL,
  updated_at  timestamptz NOT NULL
);
CREATE UNIQUE INDEX org_labels_name ON org_labels (org_id, lower(name));
ALTER TABLE org_labels ENABLE ROW LEVEL SECURITY;
CREATE POLICY org_labels_read ON org_labels FOR SELECT TO hagane_app USING (hagane_reads_org_planning(org_id));
CREATE POLICY org_labels_write ON org_labels FOR ALL TO hagane_app
  USING ('org.labels.write' = ANY(hagane_request_planning_perms(org_id)))
  WITH CHECK ('org.labels.write' = ANY(hagane_request_planning_perms(org_id)));
GRANT SELECT, INSERT, UPDATE, DELETE ON org_labels TO hagane_app;

ALTER TABLE labels ADD COLUMN org_label_id uuid REFERENCES org_labels(id) ON DELETE CASCADE;
CREATE UNIQUE INDEX labels_org_copy ON labels (repo_id, org_label_id) WHERE org_label_id IS NOT NULL;
CREATE INDEX labels_org_label ON labels (org_label_id) WHERE org_label_id IS NOT NULL;

-- +goose StatementBegin
-- Copies org label ol into every live repo of its org that has no label of
-- its name, or into repo only.
CREATE FUNCTION hagane_org_label_copy(ol org_labels, repo uuid) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  INSERT INTO labels (repo_id, name, color, description, exclusive, created_at, updated_at, org_label_id)
  SELECT r.id, ol.name, ol.color, ol.description, ol.exclusive, now(), now(), ol.id
  FROM repos r
  WHERE r.org_id = ol.org_id AND r.deleted_at IS NULL AND (repo IS NULL OR r.id = repo)
    AND NOT EXISTS (SELECT 1 FROM labels l WHERE l.repo_id = r.id AND lower(l.name) = lower(ol.name))
$$;

CREATE FUNCTION hagane_org_labels_sync() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    PERFORM hagane_org_label_copy(NEW, NULL);
    RETURN NULL;
  END IF;
  -- A rename onto a repo's own label's name: that repo's copy stays, under
  -- its old name, as the repo's own.
  IF lower(NEW.name) <> lower(OLD.name) THEN
    UPDATE labels c SET org_label_id = NULL
    WHERE c.org_label_id = NEW.id
      AND EXISTS (SELECT 1 FROM labels l WHERE l.repo_id = c.repo_id AND l.id <> c.id AND lower(l.name) = lower(NEW.name));
  END IF;
  UPDATE labels SET name = NEW.name, color = NEW.color, description = NEW.description, exclusive = NEW.exclusive, updated_at = now()
  WHERE org_label_id = NEW.id;
  -- Repos whose own label hid the old name may show the new one.
  PERFORM hagane_org_label_copy(NEW, NULL);
  RETURN NULL;
END $$;

-- A new repo, or one moved into the org, gets its labels; one moved out
-- keeps the old org's as its own.
CREATE FUNCTION hagane_repo_org_labels() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ol org_labels;
BEGIN
  IF TG_OP = 'UPDATE' THEN
    UPDATE labels SET org_label_id = NULL WHERE repo_id = NEW.id AND org_label_id IS NOT NULL;
  END IF;
  FOR ol IN SELECT * FROM org_labels WHERE org_id = NEW.org_id LOOP
    PERFORM hagane_org_label_copy(ol, NEW.id);
  END LOOP;
  RETURN NULL;
END $$;

-- A repo's own label deleted: an org label of its name shows in its place.
CREATE FUNCTION hagane_label_deleted() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ol org_labels;
BEGIN
  IF OLD.org_label_id IS NOT NULL THEN
    RETURN NULL;
  END IF;
  SELECT o.* INTO ol FROM org_labels o JOIN repos r ON r.org_id = o.org_id
  WHERE r.id = OLD.repo_id AND lower(o.name) = lower(OLD.name);
  IF ol.id IS NOT NULL THEN
    PERFORM hagane_org_label_copy(ol, OLD.repo_id);
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_org_label_copy(org_labels, uuid), hagane_org_labels_sync(), hagane_repo_org_labels(), hagane_label_deleted() FROM PUBLIC;
CREATE TRIGGER org_labels_sync AFTER INSERT OR UPDATE ON org_labels FOR EACH ROW EXECUTE FUNCTION hagane_org_labels_sync();
CREATE TRIGGER repos_org_labels_new AFTER INSERT ON repos FOR EACH ROW EXECUTE FUNCTION hagane_repo_org_labels();
CREATE TRIGGER repos_org_labels_moved AFTER UPDATE OF org_id ON repos
  FOR EACH ROW WHEN (NEW.org_id <> OLD.org_id) EXECUTE FUNCTION hagane_repo_org_labels();
CREATE TRIGGER labels_deleted AFTER DELETE ON labels FOR EACH ROW EXECUTE FUNCTION hagane_label_deleted();

-- +goose Down
DROP TRIGGER labels_deleted ON labels;
DROP TRIGGER repos_org_labels_moved ON repos;
DROP TRIGGER repos_org_labels_new ON repos;
DROP TRIGGER org_labels_sync ON org_labels;
DROP FUNCTION hagane_label_deleted();
DROP FUNCTION hagane_repo_org_labels();
DROP FUNCTION hagane_org_labels_sync();
DROP FUNCTION hagane_org_label_copy(org_labels, uuid);
DROP INDEX labels_org_label;
DROP INDEX labels_org_copy;
ALTER TABLE labels DROP COLUMN org_label_id;
DROP TABLE org_labels;
