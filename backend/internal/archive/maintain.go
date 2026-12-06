package archive

import (
	"context"
	"fmt"
	"time"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
	"github.com/dusansimic/wabkp/backend/internal/storage"
)

// CompactMaxRawBytes: only segments smaller than this (raw size) are merged.
const CompactMaxRawBytes = 256 << 10

// CompactResult is the outcome of Compact.
type CompactResult struct {
	// Merged is the number of old segments that were replaced.
	Merged int
	// Created is the number of new segments.
	Created int
}

type monthKey struct {
	chatID int64
	year   int
	month  time.Month
}

// Compact merges small segments of one chat that lie in one calendar month
// (UTC). Order for each merge: upload the new object, then one transaction
// (insert the new segment, move the messages, delete the old segment rows),
// then delete the old objects. A crash leaves at most orphan objects.
func (s *Service) Compact(ctx context.Context) (CompactResult, error) {
	small, err := s.q.ListSmallSegments(ctx, CompactMaxRawBytes)
	if err != nil {
		return CompactResult{}, fmt.Errorf("list small segments: %w", err)
	}
	groups := map[monthKey][]sqlcgen.AppSegment{}
	var order []monthKey
	for _, seg := range small {
		from, to := seg.TsFrom.Time.UTC(), seg.TsTo.Time.UTC()
		if from.Year() != to.Year() || from.Month() != to.Month() {
			continue // spans two months
		}
		k := monthKey{seg.ChatID, from.Year(), from.Month()}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], seg)
	}
	var total CompactResult
	var firstErr error
	cache := dictCache{}
	for _, k := range order {
		for _, batch := range splitMergeBatches(groups[k]) {
			if ctx.Err() != nil {
				return total, ctx.Err()
			}
			if len(batch) < 2 {
				continue
			}
			if err := s.mergeSegments(ctx, k.chatID, batch, cache); err != nil {
				s.log.Error("merge segments", "chat", k.chatID, "error", err)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			total.Merged += len(batch)
			total.Created++
		}
	}
	if total.Created > 0 {
		s.log.Info("compacted segments", "merged", total.Merged, "created", total.Created)
	}
	return total, firstErr
}

// splitMergeBatches cuts a list of segments (in time order) into batches that
// fit in one segment (messages and raw bytes).
func splitMergeBatches(segs []sqlcgen.AppSegment) [][]sqlcgen.AppSegment {
	var out [][]sqlcgen.AppSegment
	var cur []sqlcgen.AppSegment
	var msgs int
	var raw int64
	for _, seg := range segs {
		if len(cur) > 0 && (msgs+int(seg.MsgCount) > MaxSegmentMessages || raw+seg.RawBytes > MaxSegmentRawBytes) {
			out = append(out, cur)
			cur, msgs, raw = nil, 0, 0
		}
		cur = append(cur, seg)
		msgs += int(seg.MsgCount)
		raw += seg.RawBytes
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

func (s *Service) mergeSegments(ctx context.Context, chatID int64, olds []sqlcgen.AppSegment, cache dictCache) error {
	mu := s.chatLock(chatID)
	mu.Lock()
	defer mu.Unlock()

	chat, err := s.q.GetChat(ctx, chatID)
	if err != nil {
		return fmt.Errorf("get chat %d: %w", chatID, err)
	}
	var msgs []*archivev1.ArchivedMessage
	oldIDs := make([]int64, 0, len(olds))
	tsFrom, tsTo := olds[0].TsFrom.Time, olds[0].TsTo.Time
	for _, seg := range olds {
		d, err := s.loadSegment(ctx, seg)
		if err != nil {
			return err
		}
		msgs = append(msgs, d.msgs...)
		oldIDs = append(oldIDs, seg.ID)
		if seg.TsFrom.Time.Before(tsFrom) {
			tsFrom = seg.TsFrom.Time
		}
		if seg.TsTo.Time.After(tsTo) {
			tsTo = seg.TsTo.Time
		}
	}
	// Copy the slice order. The cached slices must not change.
	sorted := append([]*archivev1.ArchivedMessage(nil), msgs...)
	sortMessages(sorted)
	waIDs := make([]string, len(sorted))
	for i, m := range sorted {
		waIDs[i] = m.GetWaId()
	}
	raw, err := marshalSegment(sorted)
	if err != nil {
		return fmt.Errorf("marshal merged segment: %w", err)
	}
	dictID, err := s.dictOf(ctx, cache, chat.AccountID)
	if err != nil {
		return err
	}
	blob, err := s.codec.Encode(dictID, raw)
	if err != nil {
		return fmt.Errorf("encode merged segment: %w", err)
	}
	segID, err := s.q.ReserveSegmentID(ctx)
	if err != nil {
		return fmt.Errorf("reserve segment ID: %w", err)
	}
	key := s.segmentKey(chat.AccountID, chatID, segID)
	if err := s.objects.Put(ctx, key, blob, "application/octet-stream"); err != nil {
		return fmt.Errorf("upload merged segment: %w", err)
	}
	if s.afterUpload != nil {
		if err := s.afterUpload(); err != nil {
			return err
		}
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	q := s.q.WithTx(tx)
	if err := q.InsertSegment(ctx, sqlcgen.InsertSegmentParams{
		ID: segID, ChatID: chatID, TsFrom: tsz(tsFrom), TsTo: tsz(tsTo), MsgCount: int32(len(sorted)),
		RawBytes: int64(len(raw)), StoredBytes: int64(len(blob)), DictID: int64(dictID), S3Key: key,
	}); err != nil {
		return fmt.Errorf("insert merged segment: %w", err)
	}
	moved, err := q.ReassignMessages(ctx, sqlcgen.ReassignMessagesParams{
		NewSegmentID: pgInt8(segID), ChatID: chatID, OldIds: oldIDs, WaIds: waIDs,
	})
	if err != nil {
		return fmt.Errorf("move messages: %w", err)
	}
	if int(moved) != len(sorted) {
		return fmt.Errorf("%w: moved %d of %d rows", errRowsChanged, moved, len(sorted))
	}
	deleted, err := q.DeleteSegments(ctx, oldIDs)
	if err != nil {
		return fmt.Errorf("delete old segments: %w", err)
	}
	if int(deleted) != len(oldIDs) {
		return fmt.Errorf("%w: deleted %d of %d segments", errRowsChanged, deleted, len(oldIDs))
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}

	// The rows are gone, so a failed delete only leaves an orphan for the sweep.
	for _, seg := range olds {
		s.cache.remove(seg.ID)
		if err := s.objects.Delete(ctx, seg.S3Key); err != nil {
			s.log.Warn("delete merged segment object", "key", seg.S3Key, "error", err)
		}
	}
	s.log.Info("segments merged", "chat", chatID, "old", len(olds), "segment", segID, "messages", len(sorted),
		"raw_bytes", len(raw), "stored_bytes", len(blob), "ratio", ratio(int64(len(raw)), int64(len(blob))))
	return nil
}

// SweepResult is the outcome of SweepOrphans.
type SweepResult struct {
	Checked int
	Deleted int
}

// SweepOrphans deletes archive objects that have no segment row and are older
// than the minimum age (1 hour by default). Such objects stay when a seal
// fails after the upload.
func (s *Service) SweepOrphans(ctx context.Context) (SweepResult, error) {
	var res SweepResult
	cutoff := s.now().Add(-s.orphanMinAge)
	err := s.objects.List(ctx, s.prefix+"archive/", func(page []storage.Object) error {
		var keys []string
		for _, o := range page {
			if o.LastModified.Before(cutoff) {
				keys = append(keys, o.Key)
			}
		}
		res.Checked += len(page)
		if len(keys) == 0 {
			return nil
		}
		known, err := s.q.ListExistingSegmentKeys(ctx, keys)
		if err != nil {
			return fmt.Errorf("check segment keys: %w", err)
		}
		have := make(map[string]struct{}, len(known))
		for _, k := range known {
			have[k] = struct{}{}
		}
		for _, k := range keys {
			if _, ok := have[k]; ok {
				continue
			}
			if err := s.objects.Delete(ctx, k); err != nil {
				return err
			}
			res.Deleted++
			s.log.Info("deleted orphan segment object", "key", k)
		}
		return nil
	})
	return res, err
}
