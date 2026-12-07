package archive

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
)

// stagedPageSize is the number of staged rows read at once while streaming.
const stagedPageSize = 1000

// StreamRange limits StreamChat to a time range. A zero value is "no limit".
// Both ends are included. Times have millisecond precision.
type StreamRange struct {
	FromMs int64
	ToMs   int64
}

// StreamChat calls fn for the messages of a chat in (ts, wa_id) order, oldest
// first. It merges the staged rows with the sealed segments, and it keeps
// only a few segments in memory, so it works for chats of any size. fn must not
// change the messages: they can be shared with the segment cache.
//
// If a compaction replaces a segment while the stream runs, StreamChat lists
// the segments of the chat again and continues after the last message that it
// sent. fn sees every message once, in order. It returns ErrSegmentGone only
// if this fails maxStreamResumes times in a row.
//
// Segments of a chat can overlap in time (late history is sealed after newer
// live messages). StreamChat merges them, so the order is always right.
func (s *Service) StreamChat(ctx context.Context, chatID int64, r StreamRange, fn func(*archivev1.ArchivedMessage) error) error {
	var last *archivev1.ArchivedMessage // the last message that fn got
	wrapped := func(m *archivev1.ArchivedMessage) error {
		if last != nil && compareMessages(m, last) <= 0 {
			return nil // sent before the restart
		}
		if err := fn(m); err != nil {
			return err
		}
		last = m
		return nil
	}
	for attempt := 0; ; attempt++ {
		err := s.streamChat(ctx, chatID, r, wrapped)
		if !errors.Is(err, errSegmentGone) || attempt >= maxStreamResumes {
			return err
		}
		s.log.Info("segment replaced while streaming, listing segments again", "chat", chatID, "attempt", attempt+1)
		if last != nil {
			r.FromMs = last.GetTsMs()
		}
	}
}

// maxStreamResumes limits the restarts of one StreamChat after a compaction.
const maxStreamResumes = 5

// ErrSegmentGone is returned by StreamChat when a compaction replaced a
// segment again and again while the stream was running.
var ErrSegmentGone = errSegmentGone

// msgSource is a sorted list of messages that is read forward.
type msgSource struct {
	head *archivev1.ArchivedMessage
	next func() (*archivev1.ArchivedMessage, error) // nil result: no more
}

func (m *msgSource) advance() error {
	h, err := m.next()
	if err != nil {
		return err
	}
	m.head = h
	return nil
}

func sliceSource(msgs []*archivev1.ArchivedMessage) *msgSource {
	i := 0
	return &msgSource{next: func() (*archivev1.ArchivedMessage, error) {
		if i >= len(msgs) {
			return nil, nil
		}
		i++
		return msgs[i-1], nil
	}}
}

func (s *Service) stagedSource(ctx context.Context, chatID int64, r StreamRange) *msgSource {
	afterTs := time.Unix(0, 0)
	if r.FromMs > 0 {
		afterTs = time.UnixMilli(r.FromMs - 1)
	}
	afterID := ""
	var page []*archivev1.ArchivedMessage
	done := false
	return &msgSource{next: func() (*archivev1.ArchivedMessage, error) {
		for len(page) == 0 {
			if done {
				return nil, nil
			}
			rows, err := s.q.ListStagedAfter(ctx, sqlcgen.ListStagedAfterParams{
				ChatID: chatID, AfterTs: tsz(afterTs), AfterWaID: afterID, RowLimit: stagedPageSize,
			})
			if err != nil {
				return nil, fmt.Errorf("read staged rows: %w", err)
			}
			if len(rows) < stagedPageSize {
				done = true
			}
			if len(rows) == 0 {
				return nil, nil
			}
			for _, row := range rows {
				m := &archivev1.ArchivedMessage{}
				if err := proto.Unmarshal(row.Raw, m); err != nil {
					return nil, fmt.Errorf("decode staged row: %w", err)
				}
				page = append(page, m)
			}
			last := rows[len(rows)-1]
			afterTs, afterID = last.Ts.Time, last.WaID
			// The database sorts by the exact time, we sort by the ms value.
			slices.SortStableFunc(page, compareMessages)
		}
		m := page[0]
		page = page[1:]
		return m, nil
	}}
}

func (s *Service) streamChat(ctx context.Context, chatID int64, r StreamRange, fn func(*archivev1.ArchivedMessage) error) error {
	all, err := s.q.ListSegmentsByChat(ctx, chatID)
	if err != nil {
		return fmt.Errorf("list segments: %w", err)
	}
	segs := all[:0:0]
	for _, seg := range all {
		if r.FromMs > 0 && seg.TsTo.Time.UnixMilli() < r.FromMs {
			continue
		}
		if r.ToMs > 0 && seg.TsFrom.Time.UnixMilli() > r.ToMs {
			continue
		}
		segs = append(segs, seg)
	}
	// ListSegmentsByChat sorts by ts_from, id already.

	staged := s.stagedSource(ctx, chatID, r)
	if err := staged.advance(); err != nil {
		return err
	}
	var active []*msgSource
	nextSeg := 0
	var prev *archivev1.ArchivedMessage
	for {
		// The smallest head of the open sources.
		var min *msgSource
		pick := func() {
			min = nil
			if staged.head != nil {
				min = staged
			}
			for _, a := range active {
				if a.head != nil && (min == nil || compareMessages(a.head, min.head) < 0) {
					min = a
				}
			}
		}
		pick()
		// Open every segment that can hold a message before the smallest head.
		for nextSeg < len(segs) && (min == nil || segs[nextSeg].TsFrom.Time.UnixMilli() <= min.head.GetTsMs()) {
			d, err := s.loadSegmentCached(ctx, segs[nextSeg], false)
			if err != nil {
				return err
			}
			nextSeg++
			src := sliceSource(d.msgs)
			if err := src.advance(); err != nil {
				return err
			}
			if src.head != nil {
				active = append(active, src)
			}
			pick()
		}
		if min == nil {
			return nil
		}
		m := min.head
		if err := min.advance(); err != nil {
			return err
		}
		if min != staged && min.head == nil {
			active = slices.DeleteFunc(active, func(a *msgSource) bool { return a == min })
		}
		if r.ToMs > 0 && m.GetTsMs() > r.ToMs {
			return nil
		}
		if r.FromMs > 0 && m.GetTsMs() < r.FromMs {
			continue
		}
		if prev != nil && prev.GetWaId() == m.GetWaId() && prev.GetTsMs() == m.GetTsMs() {
			continue // the same message in two places (a merge in progress)
		}
		prev = m
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fn(m); err != nil {
			return err
		}
	}
}

// ReadModifiers returns the messages that change the given messages: edits,
// revokes, reactions and poll votes whose target is in targets. They are in
// (ts, wa_id) order, oldest first. It finds them through the database index
// and reads only the segments that hold them.
func (s *Service) ReadModifiers(ctx context.Context, chatID int64, targets []string) ([]*archivev1.ArchivedMessage, error) {
	if len(targets) == 0 {
		return nil, nil
	}
	var lastErr error
	for range 3 {
		out, err := s.readModifiers(ctx, chatID, targets)
		if !errors.Is(err, errSegmentGone) {
			return out, err
		}
		lastErr = err
	}
	return nil, lastErr
}

func (s *Service) readModifiers(ctx context.Context, chatID int64, targets []string) ([]*archivev1.ArchivedMessage, error) {
	rows, err := s.q.ListModifierRefs(ctx, sqlcgen.ListModifierRefsParams{ChatID: chatID, Targets: targets})
	if err != nil {
		return nil, fmt.Errorf("list modifiers: %w", err)
	}
	out := make([]*archivev1.ArchivedMessage, len(rows))
	bySegment := map[int64]map[string]int{} // segment -> wa_id -> index in out
	for i, row := range rows {
		if len(row.Raw) > 0 {
			m := &archivev1.ArchivedMessage{}
			if err := proto.Unmarshal(row.Raw, m); err != nil {
				return nil, fmt.Errorf("decode staged row: %w", err)
			}
			out[i] = m
			continue
		}
		if !row.SegmentID.Valid {
			continue
		}
		ids := bySegment[row.SegmentID.Int64]
		if ids == nil {
			ids = map[string]int{}
			bySegment[row.SegmentID.Int64] = ids
		}
		ids[row.WaID] = i
	}
	for segID, ids := range bySegment {
		seg, err := s.q.GetSegment(ctx, segID)
		if err != nil {
			return nil, fmt.Errorf("get segment %d: %w", segID, errSegmentGone)
		}
		d, err := s.loadSegment(ctx, seg)
		if err != nil {
			return nil, err
		}
		for _, m := range d.msgs {
			if i, ok := ids[m.GetWaId()]; ok {
				out[i] = m
			}
		}
	}
	return slices.DeleteFunc(out, func(m *archivev1.ArchivedMessage) bool { return m == nil }), nil
}
