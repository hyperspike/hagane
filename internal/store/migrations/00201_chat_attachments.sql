-- +goose Up
-- Attachments in channels and direct conversations (docs/design/chat.md,
-- Attachments).
--
-- An attachment is a repo's, as before (an issue's texts, a thread's
-- messages), or a channel's or direct conversation's. The rule is
-- comments': whoever can read a message that links to one reads it, and
-- until one does, only its uploader, while they can still read the
-- conversation. Uploading needs the right to write there. A channel's
-- count toward its org's quota, a direct conversation's toward each
-- uploader's (the server sets both). Unlinked ones expire after a day as
-- before, unless a legal hold keeps their conversation or their uploader.

ALTER TABLE attachments ALTER COLUMN repo_id DROP NOT NULL,
  ADD COLUMN conversation_id uuid REFERENCES conversations ON DELETE CASCADE,
  ADD CONSTRAINT attachments_owner CHECK (num_nonnulls(repo_id, conversation_id) = 1);
CREATE INDEX attachments_conversation ON attachments (conversation_id) WHERE conversation_id IS NOT NULL;

-- A conversation's attachments link from its messages alone, with no issue.
ALTER TABLE attachment_links ALTER COLUMN issue_id DROP NOT NULL,
  ADD CONSTRAINT attachment_links_source CHECK (issue_id IS NOT NULL OR chat_message_id IS NOT NULL);
DROP INDEX attachment_links_one;
CREATE UNIQUE INDEX attachment_links_one ON attachment_links
  (attachment_id, coalesce(issue_id, '00000000-0000-0000-0000-000000000000'),
   coalesce(comment_id, review_id, line_id, chat_message_id, '00000000-0000-0000-0000-000000000000'));

DROP POLICY attachment_links_read ON attachment_links;
CREATE POLICY attachment_links_read ON attachment_links FOR SELECT TO hagane_app
  USING ((issue_id IS NULL OR EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.deleted_at IS NULL
      AND hagane_reads_kind(hagane_request_repo_perms(i.repo_id), i.kind)))
    AND (comment_id IS NULL OR EXISTS (SELECT 1 FROM issue_comments c WHERE c.id = comment_id AND c.deleted_at IS NULL))
    AND (review_id IS NULL OR EXISTS (SELECT 1 FROM pull_reviews v WHERE v.id = review_id))
    AND (line_id IS NULL OR EXISTS (SELECT 1 FROM pull_review_comments l WHERE l.id = line_id AND l.deleted_at IS NULL))
    AND (chat_message_id IS NULL OR EXISTS (SELECT 1 FROM chat_messages m WHERE m.id = chat_message_id AND m.deleted_at IS NULL
      AND (issue_id IS NOT NULL OR hagane_chat_reads(m.conversation_id)))));

DROP POLICY attachments_read ON attachments;
CREATE POLICY attachments_read ON attachments FOR SELECT TO hagane_app
  USING (CASE WHEN repo_id IS NOT NULL THEN 'repo.metadata.read' = ANY(hagane_request_repo_perms(repo_id))
      ELSE hagane_chat_reads(conversation_id) END
    AND ((unlinked_at IS NOT NULL AND uploader_id = hagane_current_principal())
      OR EXISTS (SELECT 1 FROM attachment_links l WHERE l.attachment_id = attachments.id)));
DROP POLICY attachments_upload ON attachments;
CREATE POLICY attachments_upload ON attachments FOR INSERT TO hagane_app
  WITH CHECK (uploader_id = hagane_current_principal() AND unlinked_at IS NOT NULL
    AND CASE WHEN repo_id IS NOT NULL THEN 'repo.issues.create' = ANY(hagane_request_repo_perms(repo_id))
      ELSE hagane_chat_access(conversation_id) <> ''
        AND (SELECT v.kind FROM conversations v WHERE v.id = conversation_id) IN ('channel', 'direct') END);

-- +goose StatementBegin
-- What conversation c's attachments count toward, for one who may write
-- there: a channel's org's channels, or the caller's own uploads to direct
-- conversations. Nothing for a thread (its repo's quota) or a reader who
-- can't write.
CREATE FUNCTION hagane_chat_attachment_bytes(c uuid, OUT used bigint, OUT quota text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE v conversations; me uuid := hagane_current_principal();
BEGIN
  SELECT * INTO v FROM conversations x WHERE x.id = c;
  IF v.id IS NULL OR me IS NULL OR v.kind = 'thread' OR hagane_chat_access(c) = '' THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  IF v.kind = 'channel' THEN
    quota := 'org';
    SELECT coalesce(sum(a.size), 0)::bigint INTO used FROM attachments a JOIN conversations w ON w.id = a.conversation_id
    WHERE w.kind = 'channel' AND w.org_id = v.org_id;
  ELSE
    quota := 'uploader';
    SELECT coalesce(sum(a.size), 0)::bigint INTO used FROM attachments a JOIN conversations w ON w.id = a.conversation_id
    WHERE w.kind = 'direct' AND a.uploader_id = me;
  END IF;
END $$;

-- Records which attachments chat message mid, just written by the caller,
-- links to: in a thread its repo's, elsewhere its conversation's. named
-- are all it names, and seen those of them the caller can read.
CREATE OR REPLACE FUNCTION hagane_set_chat_attachments(mid uuid, named uuid[], seen uuid[]) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE m chat_messages; v conversations;
BEGIN
  SELECT * INTO m FROM chat_messages WHERE id = mid;
  SELECT * INTO v FROM conversations WHERE id = m.conversation_id;
  IF m.id IS NULL OR NOT hagane_chat_may_change(m, true) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  DELETE FROM attachment_links x WHERE x.chat_message_id = mid AND NOT x.attachment_id = ANY(named);
  IF v.kind = 'thread' THEN
    INSERT INTO attachment_links (attachment_id, issue_id, chat_message_id)
    SELECT a.id, v.issue_id, mid FROM attachments a WHERE a.id = ANY(named) AND a.id = ANY(seen) AND a.repo_id = v.repo_id
    ON CONFLICT DO NOTHING;
  ELSE
    INSERT INTO attachment_links (attachment_id, chat_message_id)
    SELECT a.id, mid FROM attachments a WHERE a.id = ANY(named) AND a.id = ANY(seen) AND a.conversation_id = v.id
    ON CONFLICT DO NOTHING;
  END IF;
  UPDATE attachments a SET unlinked_at = NULL
  WHERE a.id = ANY(named) AND a.unlinked_at IS NOT NULL AND EXISTS (SELECT 1 FROM attachment_links l WHERE l.attachment_id = a.id);
END $$;

-- Deletes up to lim attachments nothing has linked to since before, and
-- says how many. A legal hold on the repo, the conversation (any of its
-- people) or the uploader keeps them.
CREATE OR REPLACE FUNCTION hagane_expire_attachments(before timestamptz, lim int) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n bigint;
BEGIN
  PERFORM hagane_worker_only();
  WITH due AS (
    SELECT a.id FROM attachments a LEFT JOIN repos r ON r.id = a.repo_id
    WHERE a.unlinked_at < before AND NOT hagane_principal_held(a.uploader_id)
      AND CASE WHEN a.repo_id IS NOT NULL THEN NOT hagane_hold_covers(r.enterprise_id, r.org_id, r.id)
        ELSE NOT hagane_chat_conversation_held(a.conversation_id) END
    ORDER BY a.unlinked_at LIMIT lim FOR UPDATE OF a SKIP LOCKED)
  DELETE FROM attachments a USING due WHERE a.id = due.id;
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_chat_attachment_bytes(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_chat_attachment_bytes(uuid) TO hagane_app;

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_expire_attachments(before timestamptz, lim int) RETURNS bigint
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

CREATE OR REPLACE FUNCTION hagane_set_chat_attachments(mid uuid, named uuid[], seen uuid[]) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE m chat_messages; v conversations;
BEGIN
  SELECT * INTO m FROM chat_messages WHERE id = mid;
  SELECT * INTO v FROM conversations WHERE id = m.conversation_id;
  IF m.id IS NULL OR NOT hagane_chat_may_change(m, true) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  IF v.kind <> 'thread' THEN
    RETURN;
  END IF;
  DELETE FROM attachment_links x WHERE x.chat_message_id = mid AND NOT x.attachment_id = ANY(named);
  INSERT INTO attachment_links (attachment_id, issue_id, chat_message_id)
  SELECT a.id, v.issue_id, mid FROM attachments a WHERE a.id = ANY(named) AND a.id = ANY(seen) AND a.repo_id = v.repo_id
  ON CONFLICT DO NOTHING;
  UPDATE attachments a SET unlinked_at = NULL
  WHERE a.id = ANY(named) AND a.unlinked_at IS NOT NULL AND EXISTS (SELECT 1 FROM attachment_links l WHERE l.attachment_id = a.id);
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_chat_attachment_bytes(uuid);

DROP POLICY attachments_upload ON attachments;
CREATE POLICY attachments_upload ON attachments FOR INSERT TO hagane_app
  WITH CHECK (uploader_id = hagane_current_principal() AND unlinked_at IS NOT NULL
    AND 'repo.issues.create' = ANY(hagane_request_repo_perms(repo_id)));
DROP POLICY attachments_read ON attachments;
CREATE POLICY attachments_read ON attachments FOR SELECT TO hagane_app
  USING ('repo.metadata.read' = ANY(hagane_request_repo_perms(repo_id))
    AND ((unlinked_at IS NOT NULL AND uploader_id = hagane_current_principal())
      OR EXISTS (SELECT 1 FROM attachment_links l WHERE l.attachment_id = attachments.id)));
DROP POLICY attachment_links_read ON attachment_links;
CREATE POLICY attachment_links_read ON attachment_links FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.deleted_at IS NULL
      AND hagane_reads_kind(hagane_request_repo_perms(i.repo_id), i.kind))
    AND (comment_id IS NULL OR EXISTS (SELECT 1 FROM issue_comments c WHERE c.id = comment_id AND c.deleted_at IS NULL))
    AND (review_id IS NULL OR EXISTS (SELECT 1 FROM pull_reviews v WHERE v.id = review_id))
    AND (line_id IS NULL OR EXISTS (SELECT 1 FROM pull_review_comments l WHERE l.id = line_id AND l.deleted_at IS NULL))
    AND (chat_message_id IS NULL OR EXISTS (SELECT 1 FROM chat_messages m WHERE m.id = chat_message_id AND m.deleted_at IS NULL)));

DELETE FROM attachment_links WHERE issue_id IS NULL;
DROP INDEX attachment_links_one;
CREATE UNIQUE INDEX attachment_links_one ON attachment_links
  (attachment_id, issue_id, coalesce(comment_id, review_id, line_id, chat_message_id, '00000000-0000-0000-0000-000000000000'));
ALTER TABLE attachment_links DROP CONSTRAINT attachment_links_source, ALTER COLUMN issue_id SET NOT NULL;
DELETE FROM attachments WHERE conversation_id IS NOT NULL;
DROP INDEX attachments_conversation;
ALTER TABLE attachments DROP CONSTRAINT attachments_owner, DROP COLUMN conversation_id, ALTER COLUMN repo_id SET NOT NULL;
