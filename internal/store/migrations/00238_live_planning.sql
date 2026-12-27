-- +goose Up
-- Live planning (LD1, docs/design/live-documents.md): a project's boards,
-- tables and roadmaps update as others change them, with no CRDT. Any
-- change to a project, or to an issue on one, wakes whoever follows the
-- project over the sync hub, which tells their tabs to read it again.
--
-- The wake rides the chat feed's channel (hagane_chat), keyed by the
-- project's id: a project's id is never a conversation's or a principal's.
-- Postgres sends one notice per project and transaction, however many rows
-- change. A wake says only that something changed; what each reader sees
-- is read again under their own permissions.

-- +goose StatementBegin
-- Wakes the project a row of the project's own tables belongs to.
CREATE FUNCTION hagane_project_notify() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE r jsonb := to_jsonb(CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END);
BEGIN
  PERFORM pg_notify('hagane_chat', coalesce(r->>'project_id', CASE WHEN TG_TABLE_NAME = 'projects' THEN r->>'id' END));
  RETURN NULL;
END $$;

-- Wakes every project an issue is on, for a change to the issue or to its
-- labels, assignees, fields or pull request.
CREATE FUNCTION hagane_project_issue_notify() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r jsonb := to_jsonb(CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END); iid uuid; pid uuid;
BEGIN
  iid := (CASE WHEN TG_TABLE_NAME = 'issues' THEN r->>'id' ELSE r->>'issue_id' END)::uuid;
  FOR pid IN SELECT DISTINCT x.project_id FROM project_items x WHERE x.issue_id = iid LOOP
    PERFORM pg_notify('hagane_chat', pid::text);
  END LOOP;
  RETURN NULL;
END $$;
-- +goose StatementEnd

CREATE TRIGGER projects_live AFTER UPDATE OR DELETE ON projects FOR EACH ROW EXECUTE FUNCTION hagane_project_notify();
CREATE TRIGGER project_fields_live AFTER INSERT OR UPDATE OR DELETE ON project_fields FOR EACH ROW EXECUTE FUNCTION hagane_project_notify();
CREATE TRIGGER project_items_live AFTER INSERT OR UPDATE OR DELETE ON project_items FOR EACH ROW EXECUTE FUNCTION hagane_project_notify();
CREATE TRIGGER project_item_values_live AFTER INSERT OR UPDATE OR DELETE ON project_item_values FOR EACH ROW EXECUTE FUNCTION hagane_project_notify();
CREATE TRIGGER project_views_live AFTER INSERT OR UPDATE OR DELETE ON project_views FOR EACH ROW EXECUTE FUNCTION hagane_project_notify();
CREATE TRIGGER project_view_ranks_live AFTER INSERT OR UPDATE OR DELETE ON project_view_ranks FOR EACH ROW EXECUTE FUNCTION hagane_project_notify();
CREATE TRIGGER issues_live AFTER UPDATE ON issues FOR EACH ROW EXECUTE FUNCTION hagane_project_issue_notify();
CREATE TRIGGER issue_labels_live AFTER INSERT OR DELETE ON issue_labels FOR EACH ROW EXECUTE FUNCTION hagane_project_issue_notify();
CREATE TRIGGER issue_assignees_live AFTER INSERT OR DELETE ON issue_assignees FOR EACH ROW EXECUTE FUNCTION hagane_project_issue_notify();
CREATE TRIGGER issue_field_values_live AFTER INSERT OR UPDATE OR DELETE ON issue_field_values FOR EACH ROW EXECUTE FUNCTION hagane_project_issue_notify();
CREATE TRIGGER pulls_live AFTER UPDATE ON pulls FOR EACH ROW EXECUTE FUNCTION hagane_project_issue_notify();

-- +goose Down
DROP TRIGGER pulls_live ON pulls;
DROP TRIGGER issue_field_values_live ON issue_field_values;
DROP TRIGGER issue_assignees_live ON issue_assignees;
DROP TRIGGER issue_labels_live ON issue_labels;
DROP TRIGGER issues_live ON issues;
DROP TRIGGER project_view_ranks_live ON project_view_ranks;
DROP TRIGGER project_views_live ON project_views;
DROP TRIGGER project_item_values_live ON project_item_values;
DROP TRIGGER project_items_live ON project_items;
DROP TRIGGER project_fields_live ON project_fields;
DROP TRIGGER projects_live ON projects;
DROP FUNCTION hagane_project_issue_notify();
DROP FUNCTION hagane_project_notify();
