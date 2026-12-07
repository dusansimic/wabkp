package archive

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/klauspost/compress/dict"
	"github.com/klauspost/compress/zstd"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	"github.com/dusansimic/wabkp/backend/internal/queue"
)

// Dictionary training rules (plan section 06).
const (
	// DictSize is the size of a trained dictionary.
	DictSize = 64 << 10
	// MaxDictSamples is the number of records used to train.
	MaxDictSamples = 20000
	// MinDictMessages is the number of messages an account needs before the
	// first dictionary is trained.
	MinDictMessages = 2000
	// RetrainFactor: a new dictionary is trained when the message count is
	// this many times the count at the last training.
	RetrainFactor = 10

	// maxSampleRecord skips records that are big. They would waste the
	// dictionary on rare content.
	maxSampleRecord = 16 << 10
	// stagedSamplePerChat limits how many staged rows of one chat are used.
	stagedSamplePerChat = 200
)

// NeedsTraining tells if an account needs a new dictionary. dictMessageCount is
// the message count at the last training (ignored if hasDict is false).
func NeedsTraining(messageCount int64, hasDict bool, dictMessageCount int64) bool {
	if !hasDict {
		return messageCount >= MinDictMessages
	}
	return messageCount >= RetrainFactor*max(dictMessageCount, 1)
}

// zstdDictIDBase is added to the database ID of a dictionary to get the zstd
// dictionary ID. Zstd reserves IDs below 32768.
const zstdDictIDBase = 32768

// TrainDict builds a 64 KB zstd dictionary from serialized ArchivedMessage
// records. dbID is the ID of the zstd_dicts row.
func TrainDict(samples [][]byte, dbID int64) ([]byte, error) {
	if len(samples) == 0 {
		return nil, errors.New("archive: no samples to train a dictionary")
	}
	return dict.BuildZstdDict(samples, dict.Options{
		MaxDictSize: DictSize,
		HashBytes:   6,
		ZstdDictID:  zstdDictIDBase + uint32(dbID),
		ZstdLevel:   zstd.SpeedBestCompression,
	})
}

// dictFor returns the ID of the dictionary to seal with for the account (0 if
// the account has none yet). It never trains: when the rules say that a new
// dictionary is due, it queues the task TaskTrainDict and goes on with the
// dictionary it has. The dictionary is registered in the codec.
func (s *Service) dictFor(ctx context.Context, accountID int64) (uint32, error) {
	latest, err := s.q.GetLatestZstdDict(ctx, accountID)
	hasDict := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("get dictionary: %w", err)
	}
	if hasDict && !s.codec.HasDict(uint32(latest.ID)) {
		if err := s.codec.AddDict(uint32(latest.ID), latest.Data); err != nil {
			return 0, err
		}
	}
	// The message count is taken once per account and run (see dictCache).
	count, err := s.q.CountAccountMessages(ctx, accountID)
	if err != nil {
		return 0, fmt.Errorf("count messages: %w", err)
	}
	if NeedsTraining(count, hasDict, latest.MessageCount) {
		s.enqueueTrainDict(ctx, accountID)
	}
	if hasDict {
		return uint32(latest.ID), nil
	}
	return 0, nil
}

type trainPayload struct {
	AccountID int64 `json:"account_id"`
}

// enqueueTrainDict queues a training task for the account. The dedup key
// keeps one task per account. A failure is only logged: the next seal run
// tries again.
func (s *Service) enqueueTrainDict(ctx context.Context, accountID int64) {
	if s.queue == nil {
		return
	}
	_, err := s.queue.Enqueue(ctx, queue.EnqueueOptions{
		Kind: TaskTrainDict, Payload: trainPayload{AccountID: accountID},
		DedupKey: fmt.Sprintf("%s:%d", TaskTrainDict, accountID), MaxAttempts: 3,
	})
	if err != nil && ctx.Err() == nil {
		s.log.Warn("queue dictionary training", "account", accountID, "error", err)
	}
}

func (s *Service) runTrainDict(ctx context.Context, task queue.Task) error {
	var p trainPayload
	if err := task.Decode(&p); err != nil {
		return err
	}
	_, err := s.TrainDictIfDue(ctx, p.AccountID)
	return err
}

// TrainDictIfDue trains a new dictionary for the account if the rules say so
// and returns its ID (0 if nothing was trained). The queue task
// TaskTrainDict calls it.
func (s *Service) TrainDictIfDue(ctx context.Context, accountID int64) (uint32, error) {
	mu := s.accountLock(accountID)
	mu.Lock()
	defer mu.Unlock()

	latest, err := s.q.GetLatestZstdDict(ctx, accountID)
	hasDict := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("get dictionary: %w", err)
	}
	count, err := s.q.CountAccountMessages(ctx, accountID)
	if err != nil {
		return 0, fmt.Errorf("count messages: %w", err)
	}
	if !NeedsTraining(count, hasDict, latest.MessageCount) {
		return 0, nil
	}
	return s.trainDict(ctx, accountID, count)
}

// trainDict samples records, trains, stores and registers a dictionary. It
// returns 0 if there are too few samples.
func (s *Service) trainDict(ctx context.Context, accountID, messageCount int64) (uint32, error) {
	samples, err := s.dictSamples(ctx, accountID)
	if err != nil {
		return 0, err
	}
	if len(samples) < 100 {
		return 0, nil
	}
	dbID, err := s.q.ReserveZstdDictID(ctx)
	if err != nil {
		return 0, fmt.Errorf("reserve dictionary ID: %w", err)
	}
	data, err := TrainDict(samples, dbID)
	if err != nil {
		return 0, fmt.Errorf("build dictionary: %w", err)
	}
	if err := s.q.InsertZstdDict(ctx, sqlcgen.InsertZstdDictParams{
		ID: dbID, AccountID: accountID, Size: int32(len(data)), SampleCount: int32(len(samples)),
		MessageCount: messageCount, Data: data,
	}); err != nil {
		return 0, fmt.Errorf("store dictionary: %w", err)
	}
	if err := s.codec.AddDict(uint32(dbID), data); err != nil {
		return 0, err
	}
	s.log.Info("trained dictionary", "account", accountID, "dict", dbID, "samples", len(samples),
		"bytes", len(data), "messages", messageCount)
	return uint32(dbID), nil
}

// dictSamples collects serialized records for training: staged rows first
// (a few from each chat), then records of the newest segments. Thumbnails are
// removed from the samples, because they would fill the dictionary with data
// that does not compress.
func (s *Service) dictSamples(ctx context.Context, accountID int64) ([][]byte, error) {
	rows, err := s.q.ListStagedSample(ctx, sqlcgen.ListStagedSampleParams{
		AccountID: accountID, PerChat: stagedSamplePerChat, RowLimit: MaxDictSamples,
	})
	if err != nil {
		return nil, fmt.Errorf("sample staged rows: %w", err)
	}
	samples := make([][]byte, 0, MaxDictSamples)
	add := func(rec []byte) {
		if len(samples) >= MaxDictSamples {
			return
		}
		stripped, err := StripThumbnails(rec)
		if err != nil || len(stripped) > maxSampleRecord {
			return
		}
		samples = append(samples, stripped)
	}
	for _, raw := range rows {
		add(raw)
	}
	if len(samples) >= MaxDictSamples {
		return samples, nil
	}
	segs, err := s.q.ListRecentSegmentsByAccount(ctx, sqlcgen.ListRecentSegmentsByAccountParams{AccountID: accountID, RowLimit: 20})
	if err != nil {
		return nil, fmt.Errorf("list segments for samples: %w", err)
	}
	for _, seg := range segs {
		if len(samples) >= MaxDictSamples {
			break
		}
		decoded, err := s.loadSegment(ctx, seg)
		if err != nil {
			s.log.Warn("skip segment for dictionary samples", "segment", seg.ID, "error", err)
			continue
		}
		step := max(len(decoded.msgs)/(MaxDictSamples/len(segs)+1), 1)
		for i := 0; i < len(decoded.msgs); i += step {
			rec, err := marshalRecord(decoded.msgs[i])
			if err != nil {
				continue
			}
			add(rec)
		}
	}
	return samples, nil
}
