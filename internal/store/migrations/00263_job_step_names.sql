-- +goose Up
-- The run page's step names: the runner reports a job's steps by their
-- place, with no names, and the app can't read a job's payload, so each
-- job keeps its steps' names from its workflow, set when it's added.
-- Jobs from before have none, and the page numbers their steps.

ALTER TABLE workflow_jobs ADD COLUMN step_names text[];
GRANT SELECT (step_names) ON workflow_jobs TO hagane_app;

-- +goose StatementBegin
CREATE FUNCTION hagane_actions_job_step_names(job bigint, names text[]) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE workflow_jobs SET step_names = names[1:1000] WHERE id = job AND step_names IS NULL;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_actions_job_step_names(bigint, text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_job_step_names(bigint, text[]) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_actions_job_step_names(bigint, text[]);
ALTER TABLE workflow_jobs DROP COLUMN step_names;
