-- Attachments (docs/design/collaboration.md §5, C4): files people upload to
-- a repo and link from an issue, a pull request, a comment or a review. The
-- bytes are in the blob store.

-- +goose Up
CREATE TABLE attachments (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  repo_id      uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  uploader_id  uuid NOT NULL REFERENCES principals(id),
  name         text NOT NULL CHECK (length(name) BETWEEN 1 AND 255),
  -- What its bytes are when a browser may show them; else octet-stream.
  content_type text NOT NULL CHECK (content_type IN ('image/png', 'image/jpeg', 'image/gif', 'image/webp', 'application/octet-stream')),
  size         bigint NOT NULL CHECK (size > 0),
  blob_key     text NOT NULL UNIQUE,
  created_at   timestamptz NOT NULL,
  -- Since when nothing links to it; null while something does.
  unlinked_at  timestamptz
);
CREATE INDEX attachments_repo ON attachments (repo_id);
CREATE INDEX attachments_uploader ON attachments (uploader_id);
CREATE INDEX attachments_unlinked ON attachments (unlinked_at) WHERE unlinked_at IS NOT NULL;
-- A blob outlives its row only in blob_garbage, as an artifact block's (00062).
CREATE TRIGGER attachments_gone AFTER DELETE ON attachments
  FOR EACH ROW EXECUTE FUNCTION hagane_artifact_block_gone();

-- What links to one: an issue's own text, or a comment, review or line
-- comment on it.
CREATE TABLE attachment_links (
  attachment_id uuid NOT NULL REFERENCES attachments(id) ON DELETE CASCADE,
  issue_id      uuid NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
  comment_id    uuid REFERENCES issue_comments(id) ON DELETE CASCADE,
  review_id     uuid REFERENCES pull_reviews(id) ON DELETE CASCADE,
  line_id       uuid REFERENCES pull_review_comments(id) ON DELETE CASCADE,
  CHECK (num_nonnulls(comment_id, review_id, line_id) <= 1)
);
CREATE UNIQUE INDEX attachment_links_one ON attachment_links
  (attachment_id, issue_id, coalesce(comment_id, review_id, line_id, '00000000-0000-0000-0000-000000000000'));
CREATE INDEX attachment_links_issue ON attachment_links (issue_id);
CREATE INDEX attachment_links_comment ON attachment_links (comment_id) WHERE comment_id IS NOT NULL;
CREATE INDEX attachment_links_review ON attachment_links (review_id) WHERE review_id IS NOT NULL;
CREATE INDEX attachment_links_line ON attachment_links (line_id) WHERE line_id IS NOT NULL;

-- However a link goes (a discarded review's cascade included), what it was
-- the last to name is unlinked.
-- +goose StatementBegin
CREATE FUNCTION hagane_attachment_unlinked() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  UPDATE attachments a SET unlinked_at = now()
  WHERE a.id = OLD.attachment_id AND a.unlinked_at IS NULL
    AND NOT EXISTS (SELECT 1 FROM attachment_links l WHERE l.attachment_id = a.id);
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER attachment_links_gone AFTER DELETE ON attachment_links
  FOR EACH ROW EXECUTE FUNCTION hagane_attachment_unlinked();

-- Whoever reads what links to an attachment reads it, and nobody else: the
-- policies of issues (confidential ones included), comments and reviews
-- (someone's pending one included) apply inside this one. One that nothing
-- links to is its uploader's.
ALTER TABLE attachment_links ENABLE ROW LEVEL SECURITY;
CREATE POLICY attachment_links_read ON attachment_links FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.deleted_at IS NULL
      AND hagane_reads_kind(hagane_request_repo_perms(i.repo_id), i.kind))
    AND (comment_id IS NULL OR EXISTS (SELECT 1 FROM issue_comments c WHERE c.id = comment_id AND c.deleted_at IS NULL))
    AND (review_id IS NULL OR EXISTS (SELECT 1 FROM pull_reviews v WHERE v.id = review_id))
    AND (line_id IS NULL OR EXISTS (SELECT 1 FROM pull_review_comments l WHERE l.id = line_id AND l.deleted_at IS NULL)));
GRANT SELECT ON attachment_links TO hagane_app;
ALTER TABLE attachments ENABLE ROW LEVEL SECURITY;
CREATE POLICY attachments_read ON attachments FOR SELECT TO hagane_app
  USING ('repo.metadata.read' = ANY(hagane_request_repo_perms(repo_id))
    AND ((unlinked_at IS NOT NULL AND uploader_id = hagane_current_principal())
      OR EXISTS (SELECT 1 FROM attachment_links l WHERE l.attachment_id = attachments.id)));
CREATE POLICY attachments_upload ON attachments FOR INSERT TO hagane_app
  WITH CHECK (uploader_id = hagane_current_principal() AND unlinked_at IS NOT NULL
    AND 'repo.issues.create' = ANY(hagane_request_repo_perms(repo_id)));
GRANT SELECT, INSERT ON attachments TO hagane_app;

-- +goose StatementBegin
-- The bytes a repo's attachments take, for those who may add to them.
CREATE FUNCTION hagane_attachment_bytes(rid uuid) RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(sum(a.size), 0)::bigint FROM attachments a
  WHERE a.repo_id = rid AND 'repo.issues.create' = ANY(hagane_request_repo_perms(rid))
$$;

-- Records which attachments a text the caller has just written links to:
-- named are all it names, and seen those of them the caller can read. One
-- they can't read isn't linked, since that would show it to the text's
-- readers; one linked already stays.
CREATE FUNCTION hagane_set_attachments(src uuid, comment_ uuid, review_ uuid, line_ uuid, named uuid[], seen uuid[]) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE sr uuid; perms text[]; part uuid := coalesce(comment_, review_, line_); me uuid := hagane_current_principal();
BEGIN
  SELECT i.repo_id INTO sr FROM issues i WHERE i.id = src;
  perms := hagane_request_repo_perms(sr);
  IF sr IS NULL OR me IS NULL OR NOT hagane_sees_issue(src)
     OR NOT ('repo.issues.create' = ANY(perms) OR 'repo.pulls.create' = ANY(perms))
     OR (comment_ IS NOT NULL AND NOT EXISTS (SELECT 1 FROM issue_comments c WHERE c.id = comment_ AND c.issue_id = src))
     OR (review_ IS NOT NULL AND NOT EXISTS (SELECT 1 FROM pull_reviews v WHERE v.id = review_ AND v.issue_id = src AND (v.state <> 'pending' OR v.author_id = me)))
     OR (line_ IS NOT NULL AND NOT EXISTS (SELECT 1 FROM pull_review_comments l WHERE l.id = line_ AND l.issue_id = src AND (NOT l.pending OR l.author_id = me))) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  DELETE FROM attachment_links x WHERE x.issue_id = src AND coalesce(x.comment_id, x.review_id, x.line_id) IS NOT DISTINCT FROM part
    AND NOT x.attachment_id = ANY(named);
  INSERT INTO attachment_links (attachment_id, issue_id, comment_id, review_id, line_id)
  SELECT a.id, src, comment_, review_, line_ FROM attachments a WHERE a.id = ANY(named) AND a.id = ANY(seen) AND a.repo_id = sr
  ON CONFLICT DO NOTHING;
  UPDATE attachments a SET unlinked_at = NULL
  WHERE a.id = ANY(named) AND a.unlinked_at IS NOT NULL AND EXISTS (SELECT 1 FROM attachment_links l WHERE l.attachment_id = a.id);
END $$;

-- Deletes up to lim attachments nothing has linked to since before, and
-- says how many. A legal hold on the repo or the uploader keeps them.
CREATE FUNCTION hagane_expire_attachments(before timestamptz, lim int) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n bigint;
BEGIN
  PERFORM hagane_worker_only();
  WITH due AS (
    SELECT a.id FROM attachments a JOIN repos r ON r.id = a.repo_id
    WHERE a.unlinked_at < before AND NOT hagane_hold_covers(r.enterprise_id, r.org_id, r.id) AND NOT hagane_principal_held(a.uploader_id)
    ORDER BY a.unlinked_at LIMIT lim FOR UPDATE OF a SKIP LOCKED)
  DELETE FROM attachments a USING due WHERE a.id = due.id;
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_attachment_bytes(uuid), hagane_set_attachments(uuid, uuid, uuid, uuid, uuid[], uuid[]),
  hagane_expire_attachments(timestamptz, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_attachment_bytes(uuid), hagane_set_attachments(uuid, uuid, uuid, uuid, uuid[], uuid[]),
  hagane_expire_attachments(timestamptz, int) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_expire_attachments(timestamptz, int);
DROP FUNCTION hagane_set_attachments(uuid, uuid, uuid, uuid, uuid[], uuid[]);
DROP FUNCTION hagane_attachment_bytes(uuid);
DROP POLICY attachments_read ON attachments;
DROP TABLE attachment_links;
DROP FUNCTION hagane_attachment_unlinked();
DROP TABLE attachments;
