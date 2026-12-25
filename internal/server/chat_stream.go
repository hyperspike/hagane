package server

// Following chat (streamChat, and the SPA's socket in CH1's sync hub).
// Every change to a message sends NOTIFY hagane_chat with its
// conversation; RunChatFeed wakes the followers of that conversation.
// Each read is its own short transaction as the caller, as a job log's
// is, so a follower holds no connection while it waits, and a
// conversation it can no longer read goes quiet.
//
// A conversation's changes hold its row's lock while they number (00169),
// so they commit in the order of their numbers: the cursor keeps one
// number per conversation, and nothing committed late is skipped.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// chatPage is the most messages one read sends; more follow at once.
const chatPage = 100

// RunChatFeed relays NOTIFY hagane_chat to the followers until ctx ends,
// listening again after losing its connection (and waking everyone, since
// notices may have been missed meanwhile).
func (s *Server) RunChatFeed(ctx context.Context) {
	for {
		err := s.listenChat(ctx)
		s.chat.live.Store(false)
		s.chat.wake(uuid.Nil, true)
		if ctx.Err() != nil {
			return
		}
		slog.Warn("chat: lost the notification connection", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (s *Server) listenChat(ctx context.Context) error {
	pc, err := s.store.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	conn := pc.Hijack()
	defer conn.Close(context.WithoutCancel(ctx))
	if _, err := conn.Exec(ctx, "LISTEN hagane_chat"); err != nil {
		return err
	}
	s.chat.live.Store(true)
	s.chat.wake(uuid.Nil, true)
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		c, err := uuid.Parse(n.Payload)
		s.chat.wake(c, err != nil)
	}
}

// chatCursor is where a follower is in each conversation.
type chatCursor map[uuid.UUID]int64

func (c chatCursor) String() string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func parseChatCursor(s string) (chatCursor, error) {
	c := chatCursor{}
	if s == "" {
		return c, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil {
		return nil, invalid("cursor", "Not a cursor streamChat gave.")
	}
	return c, nil
}

// chatFollow is one follower's state: where it is, and how far it has
// heard that the caller read.
type chatFollow struct {
	convs []uuid.UUID
	at    chatCursor
	read  map[uuid.UUID]int64
}

func (s *Server) StreamChat(ctx context.Context, req api.StreamChatRequestObject) (api.StreamChatResponseObject, error) {
	if principalFrom(ctx) == nil {
		return nil, problem(http.StatusUnauthorized, "unauthenticated", "Sign in.")
	}
	convs := slices.Compact(slices.SortedFunc(slices.Values(req.Params.Conversation), func(a, b uuid.UUID) int { return compareUUID(a, b) }))
	f, err := s.startChatFollow(ctx, convs, string(req.Params.Cursor))
	if err != nil {
		return nil, err
	}
	caller := txFrom(ctx).caller
	pr, pw := io.Pipe()
	go func() {
		enc := json.NewEncoder(pw)
		pw.CloseWithError(s.followChat(ctx, caller, f, func(e api.ChatEvent) error { return enc.Encode(e) }))
	}()
	return api.StreamChat200ApplicationxNdjsonResponse{Body: pr}, nil
}

func compareUUID(a, b uuid.UUID) int {
	for i := range a {
		if a[i] != b[i] {
			return int(a[i]) - int(b[i])
		}
	}
	return 0
}

// startChatFollow begins following convs in the request's transaction, so
// one the caller can't read is a 404 rather than a quiet stream. Without a
// cursor, a conversation is followed from now.
func (s *Server) startChatFollow(ctx context.Context, convs []uuid.UUID, cursor string) (*chatFollow, error) {
	at, err := parseChatCursor(cursor)
	if err != nil {
		return nil, err
	}
	readable, err := q(ctx).ChatReadable(ctx, convs)
	if err != nil {
		return nil, internalError(err)
	}
	if len(readable) != len(convs) {
		return nil, problem(http.StatusNotFound, "not_found", "There is no such conversation, or you can't read it.")
	}
	for c := range at {
		if !slices.Contains(convs, c) {
			delete(at, c)
		}
	}
	last, err := q(ctx).ChatLastSeqs(ctx, convs)
	if err != nil {
		return nil, internalError(err)
	}
	for _, c := range convs {
		if _, ok := at[c]; !ok {
			at[c] = 0
			for _, l := range last {
				if l.ConversationID == c {
					at[c] = l.Seq
				}
			}
		}
	}
	marks, err := q(ctx).ChatMarkers(ctx, convs)
	if err != nil {
		return nil, internalError(err)
	}
	f := &chatFollow{convs: convs, at: at, read: map[uuid.UUID]int64{}}
	for _, m := range marks {
		f.read[m.ConversationID] = m.Pos
	}
	return f, nil
}

// followChat sends f's events until the caller can read none of its
// conversations, the stream has lasted streamFor, send fails, or ctx ends.
func (s *Server) followChat(ctx context.Context, caller store.Caller, f *chatFollow, send func(api.ChatEvent) error) error {
	end := time.NewTimer(streamFor)
	defer end.Stop()
	wake, unsubscribe := s.chat.subscribe(f.convs...)
	defer unsubscribe()
	quiet := time.Time{} // the first keepalive goes at once: the client knows it's following
	for {
		evs, full, err := s.readChat(ctx, caller, f)
		if err != nil {
			return nil // gone, or no longer the caller's: following again says which
		}
		for _, e := range evs {
			if err := send(e); err != nil {
				return err
			}
			quiet = time.Now()
		}
		if full {
			continue
		}
		if time.Since(quiet) >= streamKeepalive {
			if err := send(api.ChatEvent{Type: api.ChatEventTypeKeepalive, Cursor: f.at.String()}); err != nil {
				return err
			}
			quiet = time.Now()
		}
		every := streamPoll
		if s.chat.live.Load() {
			every = streamRecheck
		}
		recheck := time.NewTimer(min(every, streamKeepalive-time.Since(quiet)))
		select {
		case <-ctx.Done():
			recheck.Stop()
			return ctx.Err()
		case <-end.C:
			recheck.Stop()
			return nil
		case <-wake:
		case <-recheck.C:
		}
		recheck.Stop()
	}
}

// readChat reads what changed in f's conversations since its cursor, as
// the caller, moving the cursor past it; full says there may be more.
func (s *Server) readChat(ctx context.Context, caller store.Caller, f *chatFollow) ([]api.ChatEvent, bool, error) {
	tx, qs, err := s.store.Tx(ctx, caller, true)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	ctx = context.WithValue(ctx, txKey, &reqTx{tx: tx, q: qs, caller: caller})
	readable, err := qs.ChatReadable(ctx, f.convs)
	if err != nil {
		return nil, false, err
	}
	if len(readable) == 0 {
		return nil, false, errChatGone
	}
	afters := make([]int64, len(readable))
	for i, c := range readable {
		afters[i] = f.at[c]
	}
	rows, err := qs.ChatChanges(ctx, db.ChatChangesParams{Conversations: readable, Afters: afters, Lim: chatPage})
	if err != nil {
		return nil, false, err
	}
	sc := scope{p: principalFrom(ctx)}
	access := map[uuid.UUID]string{}
	var evs []api.ChatEvent
	for _, r := range rows {
		a, ok := access[r.ConversationID]
		if !ok {
			if a, err = qs.ChatThreadAccess(ctx, r.ConversationID); err != nil {
				return nil, false, err
			}
			access[r.ConversationID] = a
		}
		ms, err := chatMessagesAPI(ctx, sc, a, []chatRow{chatRow(r)})
		if err != nil {
			return nil, false, err
		}
		f.at[r.ConversationID] = max(f.at[r.ConversationID], r.Seq)
		evs = append(evs, api.ChatEvent{Type: api.ChatEventTypeMessage, Cursor: f.at.String(), Message: ms[0], ConversationId: r.ConversationID})
	}
	marks, err := qs.ChatMarkers(ctx, readable)
	if err != nil {
		return nil, false, err
	}
	for _, m := range marks {
		if m.Pos != f.read[m.ConversationID] {
			f.read[m.ConversationID] = m.Pos
			evs = append(evs, api.ChatEvent{Type: api.ChatEventTypeRead, Cursor: f.at.String(), ConversationId: m.ConversationID, ReadPos: m.Pos})
		}
	}
	return evs, len(rows) == chatPage, nil
}

var errChatGone = problem(http.StatusNotFound, "not_found", "No conversation followed can be read.")
