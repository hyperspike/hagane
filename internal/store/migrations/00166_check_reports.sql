-- +goose Up
-- Test and coverage reports read from files uploaded to a check run by
-- its creator (docs/design/check-runs.md, slice 3). The file isn't kept:
-- its counts are, and each covered file's lines.
CREATE TABLE check_run_reports (
  id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  check_run_id   uuid NOT NULL REFERENCES check_runs(id) ON DELETE CASCADE,
  repo_id        uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  format         text NOT NULL CHECK (format IN ('junit', 'cobertura', 'lcov', 'go')),
  tests_total    int NOT NULL DEFAULT 0 CHECK (tests_total >= 0),
  tests_failed   int NOT NULL DEFAULT 0 CHECK (tests_failed >= 0),
  tests_errored  int NOT NULL DEFAULT 0 CHECK (tests_errored >= 0),
  tests_skipped  int NOT NULL DEFAULT 0 CHECK (tests_skipped >= 0),
  tests_seconds  double precision NOT NULL DEFAULT 0 CHECK (tests_seconds >= 0),
  lines_covered  int NOT NULL DEFAULT 0 CHECK (lines_covered >= 0),
  lines_total    int NOT NULL DEFAULT 0 CHECK (lines_total >= lines_covered),
  -- More failures, or covered files, than were kept.
  truncated      boolean NOT NULL DEFAULT false,
  creator_id     uuid REFERENCES principals(id) ON DELETE SET NULL,
  created_at     timestamptz NOT NULL
);
CREATE INDEX check_run_reports_run ON check_run_reports (check_run_id, created_at);

CREATE TABLE check_run_coverage (
  report_id  uuid NOT NULL REFERENCES check_run_reports(id) ON DELETE CASCADE,
  repo_id    uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  path       text NOT NULL CHECK (length(path) BETWEEN 1 AND 4096),
  covered    int[] NOT NULL,
  missed     int[] NOT NULL,
  PRIMARY KEY (report_id, path)
);

ALTER TABLE check_run_reports ENABLE ROW LEVEL SECURITY;
CREATE POLICY check_run_reports_read ON check_run_reports FOR SELECT TO hagane_app
  USING ('repo.contents.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY check_run_reports_insert ON check_run_reports FOR INSERT TO hagane_app
  WITH CHECK (creator_id = hagane_current_principal() AND EXISTS (SELECT 1 FROM check_runs c
    WHERE c.id = check_run_reports.check_run_id AND c.repo_id = check_run_reports.repo_id
      AND c.creator_id = hagane_current_principal() AND 'repo.statuses.write' = ANY(hagane_request_repo_perms(c.repo_id))));
GRANT SELECT, INSERT ON check_run_reports TO hagane_app;

ALTER TABLE check_run_coverage ENABLE ROW LEVEL SECURITY;
CREATE POLICY check_run_coverage_read ON check_run_coverage FOR SELECT TO hagane_app
  USING ('repo.contents.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY check_run_coverage_insert ON check_run_coverage FOR INSERT TO hagane_app
  WITH CHECK (EXISTS (SELECT 1 FROM check_run_reports r WHERE r.id = check_run_coverage.report_id
    AND r.repo_id = check_run_coverage.repo_id AND r.creator_id = hagane_current_principal()
    AND 'repo.statuses.write' = ANY(hagane_request_repo_perms(r.repo_id))));
GRANT SELECT, INSERT ON check_run_coverage TO hagane_app;

-- +goose Down
DROP TABLE check_run_coverage, check_run_reports;
