package server

import (
	"context"
	"net/http"
	"net/url"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Attachments in channels and direct conversations (00201,
// docs/design/chat.md, Attachments). A thread's are its repo's
// (createAttachment); these are the conversation's. Who reads one is the
// row-security policy's to say: whoever reads a message linking to it.

const (
	// DefaultChatAttachmentQuota is what an org's channels' attachments
	// may take.
	DefaultChatAttachmentQuota = 10 << 30
	// directAttachmentQuota is what one person's attachments in direct
	// conversations may take.
	directAttachmentQuota = 1 << 30
)

func (s *Server) CreateConversationAttachment(ctx context.Context, req api.CreateConversationAttachmentRequestObject) (api.CreateConversationAttachmentResponseObject, error) {
	c, err := s.conversation(ctx, req.ConversationId, true, true)
	if err != nil {
		return nil, err
	}
	if c.thread() {
		return nil, problem(http.StatusConflict, "thread", "A thread's attachments are its repository's: upload them there.")
	}
	if s.blobs == nil {
		return nil, noAttachments()
	}
	name, b, err := readUpload(req.Params.Name, req.Body)
	if err != nil {
		return nil, err
	}
	used, err := q(ctx).ChatAttachmentBytes(ctx, c.row.ID)
	if err != nil {
		return nil, chatRefused(err)
	}
	// As for a repo's, uploads at once may each see room for themselves.
	limit, full := s.chatAttachmentQuota, "The organization's chat attachments are full."
	if used.Quota == "uploader" {
		limit, full = directAttachmentQuota, "Your attachments in direct conversations are full."
	}
	if used.Used+int64(len(b)) > limit {
		return nil, problem(http.StatusConflict, "quota", full)
	}
	if used.Quota == "org" {
		if err := s.orgStorageFull(ctx, c.row.OrgID, int64(len(b))); err != nil {
			return nil, err
		}
	}
	id := uuid.New()
	key := "attachments/chat/" + c.row.ID.String() + "/" + id.String()
	out := attachmentOut(id, name, b)
	if err := q(ctx).CreateChatAttachment(ctx, db.CreateChatAttachmentParams{ID: id, ConversationID: c.row.ID,
		UploaderID: uuid.MustParse(c.sc.p.ID), Name: name, ContentType: out.ContentType, Size: out.Size, BlobKey: key, At: s.now()}); err != nil {
		return nil, chatRefused(err)
	}
	if err := s.putAttachment(ctx, key, b); err != nil {
		return nil, err
	}
	stateFrom(ctx).detail = map[string]any{"attachment": id, "conversation": c.row.ID, "name": name, "size": out.Size}
	return api.CreateConversationAttachment201JSONResponse(out), nil
}

func (s *Server) GetConversationAttachment(ctx context.Context, req api.GetConversationAttachmentRequestObject) (api.GetConversationAttachmentResponseObject, error) {
	if s.blobs == nil {
		return nil, noAttachments()
	}
	if principalFrom(ctx) == nil {
		return nil, notFound()
	}
	a, err := q(ctx).GetChatAttachment(ctx, db.GetChatAttachmentParams{ConversationID: req.ConversationId, ID: req.AttachmentId})
	if store.NotFound(err) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	out, ok, err := s.serveAttachment(ctx, a, req.Params.IfNoneMatch)
	if err != nil {
		return nil, err
	}
	if !ok {
		return api.GetConversationAttachment304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: out.etag}}, nil
	}
	return out, nil
}

func (b attachmentBody) VisitGetConversationAttachmentResponse(w http.ResponseWriter) error {
	return b.VisitGetAttachmentResponse(w)
}

// conversationAttachments is where a channel's or direct conversation's
// /attachments/{id} links go.
func conversationAttachments(ctx context.Context, id uuid.UUID) string {
	return mountFrom(ctx) + "/conversations/" + url.PathEscape(id.String()) + "/attachments/"
}
