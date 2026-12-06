package archive

import (
	"context"
	"errors"
	"fmt"
)

// DeleteChatSegments removes all sealed messages of a chat: the segment rows,
// the sealed message rows and the S3 objects. Staged rows stay. Job delete
// uses it. The rows go first (one transaction), then the objects. If an
// object delete fails, the object is an orphan that the sweep removes later.
func (s *Service) DeleteChatSegments(ctx context.Context, chatID int64) error {
	mu := s.chatLock(chatID)
	mu.Lock()
	defer mu.Unlock()

	keys, err := s.q.ListSegmentKeysByChat(ctx, chatID)
	if err != nil {
		return fmt.Errorf("list segments: %w", err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	q := s.q.WithTx(tx)
	if err := q.DeleteSealedMessagesByChat(ctx, chatID); err != nil {
		return fmt.Errorf("delete sealed messages: %w", err)
	}
	if err := q.DeleteSegmentsByChat(ctx, chatID); err != nil {
		return fmt.Errorf("delete segments: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	return s.deleteObjects(ctx, keys)
}

func (s *Service) deleteObjects(ctx context.Context, keys []string) error {
	var errs []error
	for _, k := range keys {
		if err := s.objects.Delete(ctx, k); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// OnAccountDelete is a delete hook of the account manager. If deleteData is
// true it removes the segments (objects and rows), the sealed message rows and
// the dictionaries of the account. Register it before the ingest hook: the
// ingest hook deletes the chats, and the segment keys are found through them.
// Inbox objects are removed by the ingest hook.
func (s *Service) OnAccountDelete(ctx context.Context, accountID int64, deleteData bool) error {
	if !deleteData {
		return nil
	}
	segs, err := s.q.ListSegmentsByAccount(ctx, accountID)
	if err != nil {
		return fmt.Errorf("list segments: %w", err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	q := s.q.WithTx(tx)
	if err := q.DeleteSealedMessagesByAccount(ctx, accountID); err != nil {
		return fmt.Errorf("delete sealed messages: %w", err)
	}
	if err := q.DeleteSegmentsByAccount(ctx, accountID); err != nil {
		return fmt.Errorf("delete segments: %w", err)
	}
	// All segments are gone, so the dictionaries are not needed any more.
	if err := q.DeleteZstdDictsByAccount(ctx, accountID); err != nil {
		return fmt.Errorf("delete dictionaries: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	for _, seg := range segs {
		s.cache.remove(seg.ID)
	}
	keys := make([]string, len(segs))
	for i, seg := range segs {
		keys[i] = seg.S3Key
	}
	return s.deleteObjects(ctx, keys)
}
