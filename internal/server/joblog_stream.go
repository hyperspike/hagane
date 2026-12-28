package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
)

// Following a job's log (streamJobLogs). The runner's log writes NOTIFY
// hagane_job_log with the task (actions.Service.notifyLog); RunJobLogFeed
// listens and wakes the streams following that task. Each read is its own
// short transaction as the caller, so a stream holds no connection while
// it waits, and stops once the caller may no longer read the job.

const (
	// streamFor is how long one stream lasts before the client follows again.
	streamFor = 10 * time.Minute
	// streamKeepalive is how long a stream goes quiet before an empty JobLog.
	streamKeepalive = 15 * time.Second
	// streamRecheck is how often a stream reads anyway: the feed may have
	// missed a notice, and a job cancelled without its runner sends none.
	streamRecheck = 5 * time.Second
	// streamPoll is streamRecheck with no feed running.
	streamPoll = time.Second
)

// feed is who is waiting on what: a job log's task, or a conversation.
type feed[K comparable] struct {
	mu   sync.Mutex
	subs map[K]map[chan struct{}]struct{}
	live atomic.Bool
}

// subscribe gives one channel woken by any of keys.
func (f *feed[K]) subscribe(keys ...K) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.subs == nil {
		f.subs = map[K]map[chan struct{}]struct{}{}
	}
	for _, k := range keys {
		if f.subs[k] == nil {
			f.subs[k] = map[chan struct{}]struct{}{}
		}
		f.subs[k][ch] = struct{}{}
	}
	return ch, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, k := range keys {
			delete(f.subs[k], ch)
			if len(f.subs[k]) == 0 {
				delete(f.subs, k)
			}
		}
	}
}

// wake tells key's followers, or everyone's for all.
func (f *feed[K]) wake(key K, all bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, chs := range f.subs {
		if !all && k != key {
			continue
		}
		for ch := range chs {
			select {
			case ch <- struct{}{}:
			default: // it has a wake pending already
			}
		}
	}
}

// RunJobLogFeed relays NOTIFY hagane_job_log to the streams until ctx ends,
// listening again after losing its connection (and waking every stream,
// since notices may have been missed meanwhile).
func (s *Server) RunJobLogFeed(ctx context.Context) {
	for {
		err := s.listenJobLogs(ctx)
		s.logs.live.Store(false)
		s.logs.wake(0, true)
		if ctx.Err() != nil {
			return
		}
		slog.Warn("job logs: lost the notification connection", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (s *Server) listenJobLogs(ctx context.Context) error {
	pc, err := s.store.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	// The connection is in LISTEN mode for good: don't give it back.
	conn := pc.Hijack()
	defer conn.Close(context.WithoutCancel(ctx))
	if _, err := conn.Exec(ctx, "LISTEN hagane_job_log"); err != nil {
		return err
	}
	s.logs.live.Store(true)
	s.logs.wake(0, true)
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		task, err := strconv.ParseInt(n.Payload, 10, 64)
		s.logs.wake(task, err != nil)
	}
}

func (s *Server) StreamJobLogs(ctx context.Context, req api.StreamJobLogsRequestObject) (api.StreamJobLogsResponseObject, error) {
	from, err := logCursor(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	rid := uuid.MustParse(s.repoFrom(ctx).ID)
	if err := s.ciHidden(ctx, nil, &req.JobId, nil); err != nil {
		return nil, err
	}
	// The first read is in the request's transaction, so a job that isn't
	// there, or can't be read, is a 404 rather than an empty stream.
	first, task, err := jobLog(ctx, q(ctx), rid, req.JobId, req.Params.Attempt, from, logMaxLimit)
	if err != nil {
		return nil, err
	}
	caller := txFrom(ctx).caller
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(s.followJobLog(ctx, pw, caller, rid, req.JobId, req.Params.Attempt, first, task))
	}()
	return api.StreamJobLogs200ApplicationxNdjsonResponse{Body: pr}, nil
}

// followJobLog writes JobLogs to w until one is complete, the caller can't
// read the job any more, the stream has lasted streamFor, or the client
// goes (w's reader is closed, or ctx ends).
func (s *Server) followJobLog(ctx context.Context, w io.Writer, caller store.Caller, rid uuid.UUID, job int64, attempt int,
	page api.JobLog, task int64) error {
	enc := json.NewEncoder(w)
	end := time.NewTimer(streamFor)
	defer end.Stop()
	var wake <-chan struct{}
	var unsubscribe func()
	defer func() {
		if unsubscribe != nil {
			unsubscribe()
		}
	}()
	var quiet time.Time // zero: the first page goes at once
	for {
		if len(page.Lines) > 0 || time.Since(quiet) >= streamKeepalive || page.Complete {
			if err := enc.Encode(page); err != nil {
				return err
			}
			quiet = time.Now()
		}
		if page.Complete {
			return nil
		}
		// A full page has more after it: read on without waiting.
		if len(page.Lines) < logMaxLimit {
			if task != 0 && unsubscribe == nil {
				wake, unsubscribe = s.logs.subscribe(task)
			}
			every := streamPoll
			if s.logs.live.Load() {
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
		from, err := logCursor(page.NextCursor)
		if err != nil {
			return err
		}
		next, t, err := s.readJobLog(ctx, caller, rid, job, attempt, from)
		if err != nil {
			// Gone, or no longer the caller's to read: the stream ends, and
			// following it again says which.
			return nil
		}
		if t != task && unsubscribe != nil {
			unsubscribe()
			unsubscribe = nil
		}
		page, task = next, t
	}
}

func (s *Server) readJobLog(ctx context.Context, caller store.Caller, rid uuid.UUID, job int64, attempt int, from int64) (api.JobLog, int64, error) {
	tx, qs, err := s.store.Tx(ctx, caller, true)
	if err != nil {
		return api.JobLog{}, 0, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	return jobLog(ctx, qs, rid, job, attempt, from, logMaxLimit)
}
