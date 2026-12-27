-- +goose Up
-- Time tracking (docs/design/everyday.md, D10): an issue's estimate and
-- the time spent on it, set in the API or by /estimate and /spend in a
-- comment. Both are the triagers'; whoever reads the issue reads them.

CREATE TABLE issue_estimates (
  issue_id   uuid PRIMARY KEY REFERENCES issues(id) ON DELETE CASCADE,
  repo_id    uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  minutes    int NOT NULL CHECK (minutes > 0 AND minutes <= 10000000),
  set_by     uuid REFERENCES principals(id) ON DELETE SET NULL,
  at         timestamptz NOT NULL
);
CREATE TABLE issue_time_entries (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  issue_id   uuid NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
  repo_id    uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  principal_id uuid REFERENCES principals(id) ON DELETE SET NULL,
  -- Negative takes time back, as GitLab's /spend -1h.
  minutes    int NOT NULL CHECK (minutes <> 0 AND minutes BETWEEN -1000000 AND 1000000),
  spent_on   date NOT NULL,
  note       text NOT NULL DEFAULT '' CHECK (length(note) <= 500),
  comment_id uuid REFERENCES issue_comments(id) ON DELETE SET NULL,
  created_at timestamptz NOT NULL,
  seq        bigint GENERATED ALWAYS AS IDENTITY
);
CREATE INDEX issue_time_entries_issue ON issue_time_entries (issue_id, created_at, seq);
CREATE INDEX issue_time_entries_principal ON issue_time_entries (principal_id);

ALTER TABLE issue_estimates ENABLE ROW LEVEL SECURITY;
ALTER TABLE issue_time_entries ENABLE ROW LEVEL SECURITY;
CREATE POLICY issue_estimates_read ON issue_estimates FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id));
CREATE POLICY issue_estimates_write ON issue_estimates FOR ALL TO hagane_app
  USING ('repo.issues.triage' = ANY(hagane_request_repo_perms(repo_id)))
  WITH CHECK ('repo.issues.triage' = ANY(hagane_request_repo_perms(repo_id))
    AND EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.repo_id = issue_estimates.repo_id));
CREATE POLICY issue_time_entries_read ON issue_time_entries FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id));
CREATE POLICY issue_time_entries_write ON issue_time_entries FOR ALL TO hagane_app
  USING ('repo.issues.triage' = ANY(hagane_request_repo_perms(repo_id)))
  WITH CHECK ('repo.issues.triage' = ANY(hagane_request_repo_perms(repo_id))
    AND EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.repo_id = issue_time_entries.repo_id));
GRANT SELECT, INSERT, UPDATE, DELETE ON issue_estimates, issue_time_entries TO hagane_app;

-- +goose StatementBegin
-- A transferred issue (00267) takes its time with it.
CREATE FUNCTION hagane_issue_time_moved() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  UPDATE issue_estimates SET repo_id = NEW.repo_id WHERE issue_id = NEW.id;
  UPDATE issue_time_entries SET repo_id = NEW.repo_id WHERE issue_id = NEW.id;
  RETURN NULL;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_issue_time_moved() FROM PUBLIC;
CREATE TRIGGER issues_time_moved AFTER UPDATE OF repo_id ON issues FOR EACH ROW WHEN (NEW.repo_id IS DISTINCT FROM OLD.repo_id)
  EXECUTE FUNCTION hagane_issue_time_moved();

-- +goose Down
DROP TRIGGER issues_time_moved ON issues;
DROP FUNCTION hagane_issue_time_moved();
DROP TABLE issue_time_entries;
DROP TABLE issue_estimates;
