package archive

import (
	"context"
	"errors"
	"fmt"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
	"github.com/dusansimic/wabkp/backend/internal/queue"
)

// Seal policy (plan section 06).
const (
	// SealMinRows: seal a chat when it has this many staged rows.
	SealMinRows = 5000
	// SealMinBytes: or this many raw bytes.
	SealMinBytes = 4 << 20
	// SealMaxAge: or when the oldest staged row is older than this.
	SealMaxAge = 24 * time.Hour
	// MediaWait: a row whose media is not final stays staged for this long.
	MediaWait = 7 * 24 * time.Hour
)

type sealPayload struct {
	ChatID int64 `json:"chat_id"`
}

// SealResult is the outcome of a seal run.
type SealResult struct {
	Segments    int
	Messages    int
	RawBytes    int64
	StoredBytes int64
}

func (r *SealResult) add(o SealResult) {
	r.Segments += o.Segments
	r.Messages += o.Messages
	r.RawBytes += o.RawBytes
	r.StoredBytes += o.StoredBytes
}

// ShouldSeal applies the seal policy to the staged rows of a chat.
func ShouldSeal(count, rawBytes int64, oldest, now time.Time) bool {
	if count <= 0 {
		return false
	}
	return count >= SealMinRows || rawBytes >= SealMinBytes || now.Sub(oldest) >= SealMaxAge
}

func (s *Service) runSeal(ctx context.Context, task queue.Task) error {
	var p sealPayload
	if len(task.Payload) > 0 {
		if err := task.Decode(&p); err != nil {
			return err
		}
	}
	var err error
	if p.ChatID > 0 {
		_, err = s.SealChatNow(ctx, p.ChatID)
	} else {
		_, err = s.SealDue(ctx)
	}
	return err
}

// dictCache remembers the dictionary of each account during one run, so the
// message count is taken once per account.
type dictCache map[int64]uint32

func (s *Service) dictOf(ctx context.Context, cache dictCache, accountID int64) (uint32, error) {
	if id, ok := cache[accountID]; ok {
		return id, nil
	}
	id, err := s.dictFor(ctx, accountID)
	if err != nil {
		return 0, err
	}
	cache[accountID] = id
	return id, nil
}

// SealDue seals the chats that the seal policy selects. A failed chat does
// not stop the others. The first error is returned at the end.
func (s *Service) SealDue(ctx context.Context) (SealResult, error) {
	stats, err := s.q.ListStagedStats(ctx)
	if err != nil {
		return SealResult{}, fmt.Errorf("list staged stats: %w", err)
	}
	var total SealResult
	var firstErr error
	cache := dictCache{}
	now := s.now()
	for _, st := range stats {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		if !ShouldSeal(st.StagedCount, st.RawBytes, st.OldestTs.Time, now) {
			continue
		}
		res, err := s.sealChat(ctx, st.ChatID, cache)
		total.add(res)
		if err != nil {
			s.log.Error("seal chat", "chat", st.ChatID, "error", err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	if total.Segments > 0 {
		s.log.Info("sealed", "segments", total.Segments, "messages", total.Messages,
			"raw_bytes", total.RawBytes, "stored_bytes", total.StoredBytes)
	}
	return total, firstErr
}

// SealChatNow seals the staged rows of one chat now, whatever the policy says.
// Rows whose media is not final (and younger than 7 days) stay staged. P5
// calls it when a snapshot import has finished.
func (s *Service) SealChatNow(ctx context.Context, chatID int64) (SealResult, error) {
	return s.sealChat(ctx, chatID, dictCache{})
}

func (s *Service) sealChat(ctx context.Context, chatID int64, cache dictCache) (SealResult, error) {
	mu := s.chatLock(chatID)
	mu.Lock()
	defer mu.Unlock()

	chat, err := s.q.GetChat(ctx, chatID)
	if err != nil {
		return SealResult{}, fmt.Errorf("get chat %d: %w", chatID, err)
	}
	dictID, err := s.dictOf(ctx, cache, chat.AccountID)
	if err != nil {
		return SealResult{}, err
	}
	var total SealResult
	for {
		res, err := s.sealBatch(ctx, chat, dictID)
		total.add(res)
		if err != nil {
			return total, err
		}
		if res.Messages == 0 {
			return total, nil
		}
	}
}

// sealBatch makes one segment from the oldest sealable rows. It returns an
// empty result if there is nothing to seal.
//
// Order: build, upload to S3, then one transaction that inserts the segment
// row and sets segment_id and raw = NULL of the messages. A failure after the
// upload leaves an object without a row. The orphan sweep deletes it.
func (s *Service) sealBatch(ctx context.Context, chat sqlcgen.AppChat, dictID uint32) (SealResult, error) {
	rows, err := s.q.ListSealableRows(ctx, sqlcgen.ListSealableRowsParams{
		ChatID: chat.ID, MediaCutoff: tsz(s.now().Add(-MediaWait)), RowLimit: MaxSegmentMessages,
	})
	if err != nil {
		return SealResult{}, fmt.Errorf("list rows to seal: %w", err)
	}
	if len(rows) == 0 {
		return SealResult{}, nil
	}

	var b segmentBuilder
	waIDs := make([]string, 0, len(rows))
	for _, r := range rows {
		rec := r.Raw
		if r.MediaState == "stored" {
			// The full file is stored, so the inline thumbnail is not needed.
			if stripped, err := StripThumbnails(rec); err != nil {
				s.log.Warn("strip thumbnails failed, row kept as is", "chat", chat.ID, "wa_id", r.WaID, "error", err)
			} else {
				rec = stripped
			}
		}
		if len(waIDs) > 0 && len(b.buf)+len(rec)+8 > MaxSegmentRawBytes {
			break
		}
		b.add(rec)
		waIDs = append(waIDs, r.WaID)
	}
	n := len(waIDs)
	tsFrom, tsTo := rows[0].Ts.Time, rows[n-1].Ts.Time

	blob, err := s.codec.Encode(dictID, b.buf)
	if err != nil {
		return SealResult{}, fmt.Errorf("encode segment: %w", err)
	}
	segID, err := s.q.ReserveSegmentID(ctx)
	if err != nil {
		return SealResult{}, fmt.Errorf("reserve segment ID: %w", err)
	}
	key := s.segmentKey(chat.AccountID, chat.ID, segID)
	if err := s.objects.Put(ctx, key, blob, "application/octet-stream"); err != nil {
		return SealResult{}, fmt.Errorf("upload segment: %w", err)
	}
	if s.afterUpload != nil {
		if err := s.afterUpload(); err != nil {
			return SealResult{}, err
		}
	}

	if err := s.commitSeal(ctx, chat.ID, segID, key, dictID, waIDs, tsFrom, tsTo, int64(len(b.buf)), int64(len(blob))); err != nil {
		return SealResult{}, err
	}
	s.log.Info("segment sealed", "chat", chat.ID, "segment", segID, "messages", n, "raw_bytes", len(b.buf),
		"stored_bytes", len(blob), "ratio", ratio(int64(len(b.buf)), int64(len(blob))), "dict", dictID)
	return SealResult{Segments: 1, Messages: n, RawBytes: int64(len(b.buf)), StoredBytes: int64(len(blob))}, nil
}

var errRowsChanged = errors.New("archive: staged rows changed while sealing")

func (s *Service) commitSeal(ctx context.Context, chatID, segID int64, key string, dictID uint32,
	waIDs []string, tsFrom, tsTo time.Time, rawBytes, storedBytes int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	q := s.q.WithTx(tx)
	if err := q.InsertSegment(ctx, sqlcgen.InsertSegmentParams{
		ID: segID, ChatID: chatID, TsFrom: tsz(tsFrom), TsTo: tsz(tsTo), MsgCount: int32(len(waIDs)),
		RawBytes: rawBytes, StoredBytes: storedBytes, DictID: int64(dictID), S3Key: key,
	}); err != nil {
		return fmt.Errorf("insert segment: %w", err)
	}
	n, err := q.SealMessages(ctx, sqlcgen.SealMessagesParams{SegmentID: pgInt8(segID), ChatID: chatID, WaIds: waIDs})
	if err != nil {
		return fmt.Errorf("mark messages sealed: %w", err)
	}
	if int(n) != len(waIDs) {
		return fmt.Errorf("%w: %d of %d rows", errRowsChanged, n, len(waIDs))
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func ratio(raw, stored int64) float64 {
	if stored <= 0 {
		return 0
	}
	return float64(int(float64(raw)/float64(stored)*100)) / 100
}

// marshalRecord serializes one message of a segment.
func marshalRecord(m *archivev1.ArchivedMessage) ([]byte, error) {
	return proto.MarshalOptions{Deterministic: true}.Marshal(m)
}
