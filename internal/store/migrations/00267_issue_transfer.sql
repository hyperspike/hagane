-- +goose Up
-- Issue transfer (docs/design/everyday.md, D5): an issue moves to another
-- repo of the same enterprise, taking a new number there. Its old place
-- forwards to it.
CREATE TABLE issue_forwards (
  repo_id  uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  number   bigint NOT NULL,
  issue_id uuid NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
  at       timestamptz NOT NULL,
  PRIMARY KEY (repo_id, number)
);
CREATE INDEX issue_forwards_issue ON issue_forwards (issue_id);
ALTER TABLE issue_forwards ENABLE ROW LEVEL SECURITY;
-- Found by whoever reads the old repo's issues; where it leads is theirs
-- to see only if they see the issue.
CREATE POLICY issue_forwards_read ON issue_forwards FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) AND EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id));
GRANT SELECT ON issue_forwards TO hagane_app;

-- +goose StatementBegin
-- Moves issue iid to repo target, as the request: it must triage both.
-- Labels and the milestone carry over by name where the target has them;
-- assignees who can't read the target are dropped; the type and field
-- values go when the target's owner isn't the same. Returns the new number,
-- or raises: HG409 with a reason the server shows.
CREATE FUNCTION hagane_issue_transfer(iid uuid, target uuid) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  i issues;
  src repos;
  dst repos;
  n bigint;
  rank_src int;
  rank_dst int;
BEGIN
  SELECT * INTO i FROM issues WHERE id = iid AND deleted_at IS NULL FOR UPDATE;
  IF i.id IS NULL OR NOT hagane_sees_issue(iid) THEN
    RAISE EXCEPTION 'no such issue' USING ERRCODE = 'HG404';
  END IF;
  SELECT * INTO src FROM repos WHERE id = i.repo_id;
  SELECT * INTO dst FROM repos WHERE id = target AND deleted_at IS NULL;
  IF dst.id IS NULL OR NOT 'repo.issues.read' = ANY(hagane_request_repo_perms(dst.id)) THEN
    RAISE EXCEPTION 'no such repository' USING ERRCODE = 'HG404';
  END IF;
  IF NOT 'repo.issues.triage' = ANY(hagane_request_repo_perms(src.id)) OR NOT 'repo.issues.triage' = ANY(hagane_request_repo_perms(dst.id)) THEN
    RAISE EXCEPTION 'Transferring an issue needs repo.issues.triage on both repositories.' USING ERRCODE = 'HG403';
  END IF;
  IF dst.id = src.id THEN
    RAISE EXCEPTION 'The issue is in that repository already.' USING ERRCODE = 'HG409';
  END IF;
  IF i.kind <> 'issue' THEN
    RAISE EXCEPTION 'A pull request can''t be transferred.' USING ERRCODE = 'HG409';
  END IF;
  IF (SELECT enterprise_id FROM orgs WHERE id = src.org_id) <> (SELECT enterprise_id FROM orgs WHERE id = dst.org_id) THEN
    RAISE EXCEPTION 'An issue moves only within its enterprise.' USING ERRCODE = 'HG409';
  END IF;
  rank_src := array_position(ARRAY['private', 'internal', 'public'], src.visibility);
  rank_dst := array_position(ARRAY['private', 'internal', 'public'], dst.visibility);
  IF rank_dst > rank_src THEN
    RAISE EXCEPTION 'An issue can''t move to a repository more people can see.' USING ERRCODE = 'HG409';
  END IF;
  IF dst.archived THEN
    RAISE EXCEPTION 'That repository is archived.' USING ERRCODE = 'HG409';
  END IF;
  IF hagane_hold_covers(src.enterprise_id, src.org_id, src.id) THEN
    RAISE EXCEPTION 'a legal hold covers the repository' USING ERRCODE = 'HGHLD';
  END IF;
  IF EXISTS (SELECT 1 FROM agent_tasks WHERE issue_id = iid) THEN
    RAISE EXCEPTION 'An issue an agent has worked on stays where its tasks ran.' USING ERRCODE = 'HG409';
  END IF;
  IF i.imported_at IS NOT NULL AND EXISTS (SELECT 1 FROM import_repos WHERE repo_id = src.id) THEN
    RAISE EXCEPTION 'An issue imported into this repository stays in it: a sync would bring it back.' USING ERRCODE = 'HG409';
  END IF;

  n := hagane_next_issue_number(dst.id);
  INSERT INTO issue_forwards (repo_id, number, issue_id, at) VALUES (src.id, i.number, iid, now())
  ON CONFLICT (repo_id, number) DO UPDATE SET issue_id = EXCLUDED.issue_id, at = EXCLUDED.at;
  -- Where it lived before forwards on too.
  UPDATE issue_forwards SET at = now() WHERE issue_id = iid;

  -- Labels by name; the rest go.
  CREATE TEMP TABLE IF NOT EXISTS pg_temp.transfer_labels (old uuid, new uuid) ON COMMIT DROP;
  DELETE FROM pg_temp.transfer_labels;
  INSERT INTO pg_temp.transfer_labels
  SELECT il.label_id, nl.id FROM issue_labels il JOIN labels ol ON ol.id = il.label_id
  LEFT JOIN labels nl ON nl.repo_id = dst.id AND lower(nl.name) = lower(ol.name) AND nl.archived_at IS NULL
  WHERE il.issue_id = iid;
  DELETE FROM issue_labels WHERE issue_id = iid;
  INSERT INTO issue_labels (issue_id, label_id) SELECT DISTINCT iid, new FROM pg_temp.transfer_labels WHERE new IS NOT NULL;

  DELETE FROM issue_assignees a WHERE a.issue_id = iid AND NOT 'repo.issues.read' = ANY(hagane_principal_repo_perms(a.principal_id, dst.id));
  DELETE FROM issue_pins WHERE issue_id = iid;
  IF dst.org_id <> src.org_id THEN
    DELETE FROM issue_field_values WHERE issue_id = iid;
  END IF;

  UPDATE issues SET repo_id = dst.id, number = n, updated_at = now(),
    milestone_id = (SELECT m.id FROM milestones m JOIN milestones om ON om.id = i.milestone_id
                    WHERE m.repo_id = dst.id AND lower(m.title) = lower(om.title)),
    type_id = CASE WHEN dst.org_id = src.org_id THEN type_id END
  WHERE id = iid;
  UPDATE issue_comments SET repo_id = dst.id WHERE issue_id = iid;
  UPDATE issue_events SET repo_id = dst.id WHERE issue_id = iid;
  UPDATE issue_edits SET repo_id = dst.id WHERE issue_id = iid;
  UPDATE reactions SET repo_id = dst.id WHERE issue_id = iid;
  UPDATE issue_field_values SET repo_id = dst.id WHERE issue_id = iid;
  UPDATE project_items SET repo_id = dst.id WHERE issue_id = iid;
  UPDATE conversations SET repo_id = dst.id WHERE issue_id = iid;
  UPDATE emergency_overrides SET repo_id = dst.id WHERE issue_id = iid;
  INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, data, at)
  VALUES (iid, dst.id, 'transferred', hagane_current_principal(),
    jsonb_build_object('from_number', i.number), now());
  RETURN n;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_issue_transfer(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_issue_transfer(uuid, uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_issue_transfer(uuid, uuid);
DROP TABLE issue_forwards;
