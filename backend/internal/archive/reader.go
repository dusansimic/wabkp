package archive

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/protobuf/proto"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
	"github.com/dusansimic/wabkp/backend/internal/storage"
)

func pgInt8(v int64) pgtype.Int8 { return pgtype.Int8{Int64: v, Valid: true} }

// Cursor is a position in the message order (ts, wa_id). The time has
// millisecond precision.
type Cursor struct {
	TsMs int64
	WaID string
}

// decodedSegment is a segment in memory. msgs are in time order (oldest first).
type decodedSegment struct {
	msgs []*archivev1.ArchivedMessage
	// cost is the size that counts against the cache limit.
	cost int64
}

// segmentCache is an LRU cache of decoded segments, bounded by the raw size.
type segmentCache struct {
	mu    sync.Mutex
	limit int64
	used  int64
	ll    *list.List // front = most recently used
	items map[int64]*list.Element
}

type cacheEntry struct {
	id  int64
	seg *decodedSegment
}

func newSegmentCache(limit int64) *segmentCache {
	return &segmentCache{limit: limit, ll: list.New(), items: map[int64]*list.Element{}}
}

func (c *segmentCache) get(id int64) (*decodedSegment, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[id]
	if !ok {
		return nil, false
	}
	c.ll.MoveToFront(el)
	return el.Value.(*cacheEntry).seg, true
}

func (c *segmentCache) put(id int64, seg *decodedSegment) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[id]; ok {
		c.ll.MoveToFront(el)
		return
	}
	if seg.cost > c.limit {
		return // does not fit at all
	}
	c.items[id] = c.ll.PushFront(&cacheEntry{id: id, seg: seg})
	c.used += seg.cost
	for c.used > c.limit {
		last := c.ll.Back()
		e := last.Value.(*cacheEntry)
		c.ll.Remove(last)
		delete(c.items, e.id)
		c.used -= e.seg.cost
	}
}

func (c *segmentCache) remove(id int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[id]; ok {
		c.used -= el.Value.(*cacheEntry).seg.cost
		c.ll.Remove(el)
		delete(c.items, id)
	}
}

// errSegmentGone means a segment object vanished, for example because the
// compactor replaced it after the reader listed the segments.
var errSegmentGone = errors.New("archive: segment object is gone")

// loadSegment returns the decoded messages of a segment, from the cache or from S3.
func (s *Service) loadSegment(ctx context.Context, seg sqlcgen.AppSegment) (*decodedSegment, error) {
	return s.loadSegmentCached(ctx, seg, true)
}

// loadSegmentCached is loadSegment. With keep false a segment that was read
// from S3 is not put in the cache. A long sequential read (export) uses this:
// it reads each segment once per pass and would only push out the segments
// that the viewer needs.
func (s *Service) loadSegmentCached(ctx context.Context, seg sqlcgen.AppSegment, keep bool) (*decodedSegment, error) {
	if d, ok := s.cache.get(seg.ID); ok {
		return d, nil
	}
	blob, err := s.objects.Get(ctx, seg.S3Key)
	if err != nil {
		if storage.IsNotFound(err) {
			return nil, fmt.Errorf("%w: %s", errSegmentGone, seg.S3Key)
		}
		return nil, err
	}
	if err := s.ensureDict(ctx, blob); err != nil {
		return nil, err
	}
	decoded, err := s.codec.DecodeSegment(blob)
	if err != nil {
		return nil, fmt.Errorf("segment %d: %w", seg.ID, err)
	}
	if len(decoded.Messages) != int(seg.MsgCount) {
		return nil, fmt.Errorf("segment %d: %w: %d messages, index says %d", seg.ID, ErrCorrupt, len(decoded.Messages), seg.MsgCount)
	}
	d := &decodedSegment{msgs: decoded.Messages, cost: seg.RawBytes}
	if keep {
		s.cache.put(seg.ID, d)
	}
	return d, nil
}

// ensureDict loads the dictionary named in the segment header, if needed.
func (s *Service) ensureDict(ctx context.Context, blob []byte) error {
	h, err := ParseHeader(blob)
	if err != nil {
		return err
	}
	if h.Flags&FlagDict == 0 || s.codec.HasDict(h.DictID) {
		return nil
	}
	d, err := s.q.GetZstdDict(ctx, int64(h.DictID))
	if err != nil {
		return fmt.Errorf("load dictionary %d: %w", h.DictID, err)
	}
	return s.codec.AddDict(h.DictID, d.Data)
}

// farFuture is the "no cursor" bound for segment queries.
var farFuture = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

// ReadChat returns up to limit messages of a chat that are older than the
// cursor (all messages if before is nil), newest first, in (ts, wa_id) order.
// It merges the staged rows with the sealed segments.
func (s *Service) ReadChat(ctx context.Context, chatID int64, before *Cursor, limit int) ([]*archivev1.ArchivedMessage, error) {
	if limit <= 0 {
		return nil, nil
	}
	var lastErr error
	for range 3 {
		msgs, err := s.readChat(ctx, chatID, before, limit)
		if !errors.Is(err, errSegmentGone) {
			return msgs, err
		}
		// A compaction replaced a segment. List the segments again.
		lastErr = err
	}
	return nil, lastErr
}

func (s *Service) readChat(ctx context.Context, chatID int64, before *Cursor, limit int) ([]*archivev1.ArchivedMessage, error) {
	pool, err := s.readStaged(ctx, chatID, before, limit)
	if err != nil {
		return nil, err
	}
	beforeTs := farFuture
	if before != nil {
		// Segments hold ms timestamps. A segment can have messages before the
		// cursor if its first message is not after it.
		beforeTs = time.UnixMilli(before.TsMs).Add(time.Millisecond)
	}
	segs, err := s.q.ListSegmentsBefore(ctx, sqlcgen.ListSegmentsBeforeParams{ChatID: chatID, BeforeTs: tsz(beforeTs)})
	if err != nil {
		return nil, fmt.Errorf("list segments: %w", err)
	}
	for _, seg := range segs {
		// segs are sorted by ts_to, newest first. When the pool is full and
		// this segment ends before the oldest pool message, so do all next ones.
		if len(pool) >= limit && seg.TsTo.Time.UnixMilli() < pool[limit-1].GetTsMs() {
			break
		}
		d, err := s.loadSegment(ctx, seg)
		if err != nil {
			return nil, err
		}
		for _, m := range slices.Backward(d.msgs) {
			if before != nil && !isBefore(m, before) {
				continue
			}
			pool = append(pool, m)
		}
		slices.SortStableFunc(pool, func(a, b *archivev1.ArchivedMessage) int { return compareMessages(b, a) })
		if len(pool) > limit {
			pool = pool[:limit]
		}
	}
	return pool, nil
}

func isBefore(m *archivev1.ArchivedMessage, c *Cursor) bool {
	if m.GetTsMs() != c.TsMs {
		return m.GetTsMs() < c.TsMs
	}
	return m.GetWaId() < c.WaID
}

// readStaged returns the newest staged messages older than the cursor, newest first.
func (s *Service) readStaged(ctx context.Context, chatID int64, before *Cursor, limit int) ([]*archivev1.ArchivedMessage, error) {
	var raws [][]byte
	if before == nil {
		rows, err := s.q.ListStagedNewest(ctx, sqlcgen.ListStagedNewestParams{ChatID: chatID, RowLimit: int32(limit)})
		if err != nil {
			return nil, fmt.Errorf("read staged rows: %w", err)
		}
		for _, r := range rows {
			raws = append(raws, r.Raw)
		}
	} else {
		rows, err := s.q.ListStagedBefore(ctx, sqlcgen.ListStagedBeforeParams{
			ChatID: chatID, BeforeTs: tsz(time.UnixMilli(before.TsMs)), BeforeWaID: before.WaID, RowLimit: int32(limit),
		})
		if err != nil {
			return nil, fmt.Errorf("read staged rows: %w", err)
		}
		for _, r := range rows {
			raws = append(raws, r.Raw)
		}
	}
	out := make([]*archivev1.ArchivedMessage, 0, len(raws))
	for _, raw := range raws {
		m := &archivev1.ArchivedMessage{}
		if err := proto.Unmarshal(raw, m); err != nil {
			return nil, fmt.Errorf("decode staged row: %w", err)
		}
		out = append(out, m)
	}
	// The database sorts by the exact ts. Sort again by the ms value.
	slices.SortStableFunc(out, func(a, b *archivev1.ArchivedMessage) int { return compareMessages(b, a) })
	return out, nil
}
