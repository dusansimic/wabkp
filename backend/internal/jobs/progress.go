package jobs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	"github.com/dusansimic/wabkp/backend/internal/ingest"
)

// MediaCounts count media files of a job by state.
type MediaCounts struct {
	// Pending is every file that is not stored yet and still may be:
	// pending, downloading and waiting for a phone answer.
	Pending     int64
	Stored      int64
	Failed      int64
	Unavailable int64
	Skipped     int64
}

func (c *MediaCounts) add(state string, n int64) {
	switch state {
	case "pending", "downloading", "retry_requested":
		c.Pending += n
	case "stored":
		c.Stored += n
	case "failed":
		c.Failed += n
	case "unavailable":
		c.Unavailable += n
	case "skipped":
		c.Skipped += n
	}
}

// Progress are the counters of one job.
type Progress struct {
	// StagedMessages are messages not sealed into a segment. SealedMessages are in segments.
	StagedMessages int64
	SealedMessages int64
	Media          MediaCounts
	// MediaByKind has the counts per message kind number.
	MediaByKind map[int16]*MediaCounts
	// MediaBytes is the size of the stored files.
	MediaBytes int64
}

// Progress returns the counters of the jobs of the chats, one aggregate query
// for all of them. Chats without data have zero counters.
func (s *Service) Progress(ctx context.Context, chatIDs []int64) (map[int64]*Progress, error) {
	out := make(map[int64]*Progress, len(chatIDs))
	for _, id := range chatIDs {
		out[id] = &Progress{MediaByKind: map[int16]*MediaCounts{}}
	}
	if len(chatIDs) == 0 {
		return out, nil
	}
	rows, err := s.q.JobProgress(ctx, chatIDs)
	if err != nil {
		return nil, fmt.Errorf("job progress: %w", err)
	}
	for _, r := range rows {
		p := out[r.ChatID]
		if p == nil {
			continue
		}
		switch r.Metric {
		case "staged":
			p.StagedMessages = r.N
		case "sealed":
			p.SealedMessages = r.N
		case "media":
			p.Media.add(r.State, r.N)
			k := p.MediaByKind[r.Kind]
			if k == nil {
				k = &MediaCounts{}
				p.MediaByKind[r.Kind] = k
			}
			k.add(r.State, r.N)
			p.MediaBytes += r.Bytes
		}
	}
	return out, nil
}

// OnStaged is the ingest.StagedHook. After a live message or a history answer
// was staged for a chat with a job, it skips media that the job does not want
// and queues the downloads of the rest. A live message is handled with a
// lookup of its media row only, so the live path stays fast.
func (s *Service) OnStaged(ctx context.Context, chatID int64, live bool, msgs []ingest.NormalizedMessage) error {
	job, err := s.q.GetBackupJobByChat(ctx, chatID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // no job: nothing to do
	}
	if err != nil {
		return err
	}
	if !live {
		return s.reconcileMedia(ctx, job, nil, true)
	}
	var hashes [][]byte
	for _, m := range msgs {
		for _, ref := range m.Media {
			hashes = append(hashes, ref.FileSHA256)
		}
	}
	if len(hashes) == 0 {
		return nil
	}
	chat, err := s.q.GetChat(ctx, chatID)
	if err != nil {
		return err
	}
	rows, err := s.q.ListMediaByHashes(ctx, listMediaParams(chat.AccountID, hashes))
	if err != nil {
		return fmt.Errorf("find media rows: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	return s.reconcileMedia(ctx, job, ids, true)
}

func listMediaParams(accountID int64, hashes [][]byte) sqlcgen.ListMediaByHashesParams {
	return sqlcgen.ListMediaByHashesParams{AccountID: accountID, Hashes: hashes}
}
