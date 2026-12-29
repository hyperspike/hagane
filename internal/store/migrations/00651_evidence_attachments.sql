-- +goose Up
-- Evidence, A2 (docs/design/evidence.md): an image in a Markdown version
-- is read as the version is. 00650 linked it through the version, so it
-- follows the issue and goes when the evidence is deleted; here it is also
-- not read by an agent the version is hidden from, on a repo that hides
-- files from agents (hagane_agent_evidence_hidden), as the version's body
-- isn't. An attachment named by another text the agent may read stays
-- readable through that link.

DROP POLICY attachment_links_read ON attachment_links;
CREATE POLICY attachment_links_read ON attachment_links FOR SELECT TO hagane_app
  USING ((issue_id IS NULL OR EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.deleted_at IS NULL
      AND hagane_reads_kind(hagane_request_repo_perms(i.repo_id), i.kind)))
    AND (comment_id IS NULL OR EXISTS (SELECT 1 FROM issue_comments c WHERE c.id = comment_id AND c.deleted_at IS NULL))
    AND (review_id IS NULL OR EXISTS (SELECT 1 FROM pull_reviews v WHERE v.id = review_id))
    AND (line_id IS NULL OR EXISTS (SELECT 1 FROM pull_review_comments l WHERE l.id = line_id AND l.deleted_at IS NULL))
    AND (chat_message_id IS NULL OR EXISTS (SELECT 1 FROM chat_messages m WHERE m.id = chat_message_id AND m.deleted_at IS NULL
      AND (issue_id IS NOT NULL OR hagane_chat_reads(m.conversation_id))))
    AND (evidence_version_id IS NULL OR EXISTS (SELECT 1 FROM evidence_versions ev JOIN evidence e ON e.id = ev.artifact_id
      WHERE ev.id = evidence_version_id AND e.deleted_at IS NULL
        AND NOT ev.id = ANY(hagane_agent_evidence_hidden(ev.repo_id, ARRAY[ev.id])))));

-- +goose Down
DROP POLICY attachment_links_read ON attachment_links;
CREATE POLICY attachment_links_read ON attachment_links FOR SELECT TO hagane_app
  USING ((issue_id IS NULL OR EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.deleted_at IS NULL
      AND hagane_reads_kind(hagane_request_repo_perms(i.repo_id), i.kind)))
    AND (comment_id IS NULL OR EXISTS (SELECT 1 FROM issue_comments c WHERE c.id = comment_id AND c.deleted_at IS NULL))
    AND (review_id IS NULL OR EXISTS (SELECT 1 FROM pull_reviews v WHERE v.id = review_id))
    AND (line_id IS NULL OR EXISTS (SELECT 1 FROM pull_review_comments l WHERE l.id = line_id AND l.deleted_at IS NULL))
    AND (chat_message_id IS NULL OR EXISTS (SELECT 1 FROM chat_messages m WHERE m.id = chat_message_id AND m.deleted_at IS NULL
      AND (issue_id IS NOT NULL OR hagane_chat_reads(m.conversation_id))))
    AND (evidence_version_id IS NULL OR EXISTS (SELECT 1 FROM evidence_versions ev JOIN evidence e ON e.id = ev.artifact_id
      WHERE ev.id = evidence_version_id AND e.deleted_at IS NULL)));
