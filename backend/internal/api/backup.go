package api

import (
	"context"
	"errors"
	"fmt"
	"time"

	connect "connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	wabkpv1 "github.com/dusansimic/wabkp/backend/gen/wabkp/v1"
	"github.com/dusansimic/wabkp/backend/gen/wabkp/v1/wabkpv1connect"
	"github.com/dusansimic/wabkp/backend/internal/jobs"
)

// DefaultProgressInterval is the time between two pushes of WatchProgress.
const DefaultProgressInterval = 2 * time.Second

// JobManager is the part of jobs.Service that BackupService uses.
type JobManager interface {
	CreateJobs(ctx context.Context, chatIDs []int64, cfg jobs.Config) ([]sqlcgen.AppBackupJob, error)
	UpdateJob(ctx context.Context, id int64, cfg jobs.Config) (sqlcgen.AppBackupJob, error)
	Pause(ctx context.Context, id int64) (sqlcgen.AppBackupJob, error)
	Resume(ctx context.Context, id int64) (sqlcgen.AppBackupJob, error)
	RunSnapshotAgain(ctx context.Context, id int64) (sqlcgen.AppBackupJob, error)
	RetryFailedMedia(ctx context.Context, id int64) (int, error)
	DeleteJob(ctx context.Context, id int64, deleteData bool) error
	Progress(ctx context.Context, chatIDs []int64) (map[int64]*jobs.Progress, error)
}

// BackupService implements wabkp.v1.BackupService.
type BackupService struct {
	wabkpv1connect.UnimplementedBackupServiceHandler
	Jobs    JobManager
	Queries *sqlcgen.Queries
	// Done ends the progress streams when it is closed (server shutdown). Optional.
	Done <-chan struct{}
	// ProgressInterval is the time between two pushes. Default 2 seconds.
	ProgressInterval time.Duration
}

var _ wabkpv1connect.BackupServiceHandler = BackupService{}

var modeToName = map[wabkpv1.JobMode]string{
	wabkpv1.JobMode_JOB_MODE_CONTINUOUS: jobs.ModeContinuous,
	wabkpv1.JobMode_JOB_MODE_SNAPSHOT:   jobs.ModeSnapshot,
}

var modeFromName = map[string]wabkpv1.JobMode{
	jobs.ModeContinuous: wabkpv1.JobMode_JOB_MODE_CONTINUOUS,
	jobs.ModeSnapshot:   wabkpv1.JobMode_JOB_MODE_SNAPSHOT,
}

var stateFromName = map[string]wabkpv1.JobState{
	jobs.StateCreated:     wabkpv1.JobState_JOB_STATE_CREATED,
	jobs.StateImporting:   wabkpv1.JobState_JOB_STATE_IMPORTING,
	jobs.StateDeepHistory: wabkpv1.JobState_JOB_STATE_DEEP_HISTORY,
	jobs.StateMedia:       wabkpv1.JobState_JOB_STATE_MEDIA,
	jobs.StateLive:        wabkpv1.JobState_JOB_STATE_LIVE,
	jobs.StateDone:        wabkpv1.JobState_JOB_STATE_DONE,
	jobs.StateFailed:      wabkpv1.JobState_JOB_STATE_FAILED,
}

// contentKinds lists the checklist items in the order of their bits. The bit
// of kind K (K = 1..8) is K-1. Profile pictures have no bit.
var contentKinds = []wabkpv1.ContentKind{
	wabkpv1.ContentKind_CONTENT_KIND_TEXT,
	wabkpv1.ContentKind_CONTENT_KIND_PHOTOS,
	wabkpv1.ContentKind_CONTENT_KIND_VIDEOS,
	wabkpv1.ContentKind_CONTENT_KIND_VIDEO_NOTES,
	wabkpv1.ContentKind_CONTENT_KIND_VOICE_NOTES,
	wabkpv1.ContentKind_CONTENT_KIND_AUDIO_FILES,
	wabkpv1.ContentKind_CONTENT_KIND_DOCUMENTS,
	wabkpv1.ContentKind_CONTENT_KIND_STICKERS,
}

// configFromProto checks a job config and converts it.
func configFromProto(c *wabkpv1.JobConfig) (jobs.Config, error) {
	mode, ok := modeToName[c.GetMode()]
	if !ok {
		return jobs.Config{}, connect.NewError(connect.CodeInvalidArgument, "mode is required")
	}
	cfg := jobs.Config{Mode: mode, FetchOlder: c.GetFetchOlder(), Kinds: jobs.BitText}
	for _, k := range c.GetKinds() {
		switch {
		case k == wabkpv1.ContentKind_CONTENT_KIND_PROFILE_PICTURES:
			cfg.IncludeAvatars = true
		case k >= wabkpv1.ContentKind_CONTENT_KIND_TEXT && k <= wabkpv1.ContentKind_CONTENT_KIND_STICKERS:
			cfg.Kinds |= 1 << (int(k) - 1)
		default:
			return jobs.Config{}, connect.NewError(connect.CodeInvalidArgument, "unknown content kind")
		}
	}
	if c.From != nil {
		t := c.From.AsTime()
		cfg.From = &t
	}
	if c.To != nil {
		t := c.To.AsTime()
		cfg.To = &t
	}
	return cfg, nil
}

func configProto(j sqlcgen.AppBackupJob) *wabkpv1.JobConfig {
	out := &wabkpv1.JobConfig{Mode: modeFromName[j.Mode], FetchOlder: j.FetchOlder}
	for i, k := range contentKinds {
		if j.ContentKinds&(1<<i) != 0 {
			out.Kinds = append(out.Kinds, k)
		}
	}
	if j.IncludeAvatars {
		out.Kinds = append(out.Kinds, wabkpv1.ContentKind_CONTENT_KIND_PROFILE_PICTURES)
	}
	if j.FromTs.Valid {
		out.From = timestamppb.New(j.FromTs.Time)
	}
	if j.ToTs.Valid {
		out.To = timestamppb.New(j.ToTs.Time)
	}
	return out
}

func jobProto(j sqlcgen.AppBackupJob, chatName, chatKind string, accountID int64, accountName, accountStatus, accountDetail string) *wabkpv1.Job {
	out := &wabkpv1.Job{
		Id:                  j.ID,
		ChatId:              j.ChatID,
		ChatName:            chatName,
		ChatKind:            chatKindFromName[chatKind],
		AccountId:           accountID,
		AccountName:         accountName,
		AccountStatus:       accountStatus,
		AccountStatusDetail: accountDetail,
		Config:              configProto(j),
		State:               stateFromName[j.State],
		StateDetail:         j.StateDetail,
		Paused:              j.Paused,
		CreatedAt:           timestamppb.New(j.CreatedAt.Time),
	}
	if j.LastRunAt.Valid {
		out.LastRunAt = timestamppb.New(j.LastRunAt.Time)
	}
	return out
}

func viewProto(r sqlcgen.ListBackupJobsViewRow) *wabkpv1.Job {
	name := r.AccountName
	if name == "" {
		name = r.AccountJid
	}
	return jobProto(sqlcgen.AppBackupJob{
		ID: r.ID, ChatID: r.ChatID, Mode: r.Mode, ContentKinds: r.ContentKinds, FromTs: r.FromTs, ToTs: r.ToTs,
		FetchOlder: r.FetchOlder, IncludeAvatars: r.IncludeAvatars, State: r.State, StateDetail: r.StateDetail,
		Paused: r.Paused, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, LastRunAt: r.LastRunAt,
	}, r.ChatName, r.ChatKind, r.AccountID, name, r.AccountStatus, r.AccountStatusDetail)
}

func countsProto(c jobs.MediaCounts) *wabkpv1.MediaCounts {
	return &wabkpv1.MediaCounts{Pending: c.Pending, Stored: c.Stored, Failed: c.Failed, Unavailable: c.Unavailable, Skipped: c.Skipped}
}

func progressProto(jobID int64, p *jobs.Progress) *wabkpv1.JobProgress {
	if p == nil {
		p = &jobs.Progress{}
	}
	out := &wabkpv1.JobProgress{
		JobId: jobID, StagedMessages: p.StagedMessages, SealedMessages: p.SealedMessages,
		Media: countsProto(p.Media), MediaBytes: p.MediaBytes,
	}
	for kind, c := range p.MediaByKind {
		out.MediaByKind = append(out.MediaByKind, &wabkpv1.MediaKindCounts{MessageKind: int32(kind), Counts: countsProto(*c)})
	}
	// Stable order for the client.
	for i := range out.MediaByKind {
		for j := i + 1; j < len(out.MediaByKind); j++ {
			if out.MediaByKind[j].MessageKind < out.MediaByKind[i].MessageKind {
				out.MediaByKind[i], out.MediaByKind[j] = out.MediaByKind[j], out.MediaByKind[i]
			}
		}
	}
	return out
}

// backupErr maps errors of the jobs package to Connect errors.
func backupErr(err error) error {
	var has *jobs.AlreadyHasJobError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &has):
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Sprintf("these chats already have a backup job: %v", has.ChatIDs))
	case errors.Is(err, jobs.ErrJobNotFound), errors.Is(err, jobs.ErrChatNotFound):
		return connect.NewError(connect.CodeNotFound, err.Error())
	case errors.Is(err, jobs.ErrInvalidConfig):
		return connect.NewError(connect.CodeInvalidArgument, err.Error())
	case errors.Is(err, jobs.ErrWrongState):
		return connect.NewError(connect.CodeFailedPrecondition, err.Error())
	}
	return internalErr(err)
}

// job loads one job with its chat and account data.
func (s BackupService) job(ctx context.Context, id int64) (*wabkpv1.Job, error) {
	rows, err := s.Queries.ListBackupJobsView(ctx, sqlcgen.ListBackupJobsViewParams{Ids: []int64{id}})
	if err != nil {
		return nil, internalErr(err)
	}
	if len(rows) == 0 {
		return nil, connect.NewError(connect.CodeNotFound, "job not found")
	}
	return viewProto(rows[0]), nil
}

// CreateJobs creates one job per chat.
func (s BackupService) CreateJobs(ctx context.Context, req *wabkpv1.CreateJobsRequest) (*wabkpv1.CreateJobsResponse, error) {
	cfg, err := configFromProto(req.GetConfig())
	if err != nil {
		return nil, err
	}
	if len(req.GetChatIds()) == 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, "chat_ids is required")
	}
	created, err := s.Jobs.CreateJobs(ctx, req.GetChatIds(), cfg)
	if err != nil {
		return nil, backupErr(err)
	}
	ids := make([]int64, len(created))
	for i, j := range created {
		ids[i] = j.ID
	}
	rows, err := s.Queries.ListBackupJobsView(ctx, sqlcgen.ListBackupJobsViewParams{Ids: ids})
	if err != nil {
		return nil, internalErr(err)
	}
	out := &wabkpv1.CreateJobsResponse{}
	for _, r := range rows {
		out.Jobs = append(out.Jobs, viewProto(r))
	}
	return out, nil
}

// UpdateJob changes the config of a job.
func (s BackupService) UpdateJob(ctx context.Context, req *wabkpv1.UpdateJobRequest) (*wabkpv1.UpdateJobResponse, error) {
	cfg, err := configFromProto(req.GetConfig())
	if err != nil {
		return nil, err
	}
	if _, err := s.Jobs.UpdateJob(ctx, req.GetId(), cfg); err != nil {
		return nil, backupErr(err)
	}
	job, err := s.job(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	return &wabkpv1.UpdateJobResponse{Job: job}, nil
}

// PauseJob pauses a job.
func (s BackupService) PauseJob(ctx context.Context, req *wabkpv1.PauseJobRequest) (*wabkpv1.PauseJobResponse, error) {
	if _, err := s.Jobs.Pause(ctx, req.GetId()); err != nil {
		return nil, backupErr(err)
	}
	job, err := s.job(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	return &wabkpv1.PauseJobResponse{Job: job}, nil
}

// ResumeJob resumes a paused job.
func (s BackupService) ResumeJob(ctx context.Context, req *wabkpv1.ResumeJobRequest) (*wabkpv1.ResumeJobResponse, error) {
	if _, err := s.Jobs.Resume(ctx, req.GetId()); err != nil {
		return nil, backupErr(err)
	}
	job, err := s.job(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	return &wabkpv1.ResumeJobResponse{Job: job}, nil
}

// RunSnapshotAgain imports a finished snapshot job again.
func (s BackupService) RunSnapshotAgain(ctx context.Context, req *wabkpv1.RunSnapshotAgainRequest) (*wabkpv1.RunSnapshotAgainResponse, error) {
	if _, err := s.Jobs.RunSnapshotAgain(ctx, req.GetId()); err != nil {
		return nil, backupErr(err)
	}
	job, err := s.job(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	return &wabkpv1.RunSnapshotAgainResponse{Job: job}, nil
}

// RetryFailedMedia queues the failed media files of a job again.
func (s BackupService) RetryFailedMedia(ctx context.Context, req *wabkpv1.RetryFailedMediaRequest) (*wabkpv1.RetryFailedMediaResponse, error) {
	n, err := s.Jobs.RetryFailedMedia(ctx, req.GetId())
	if err != nil {
		return nil, backupErr(err)
	}
	return &wabkpv1.RetryFailedMediaResponse{Queued: int64(n)}, nil
}

// DeleteJob deletes a job, with its data if asked.
func (s BackupService) DeleteJob(ctx context.Context, req *wabkpv1.DeleteJobRequest) (*wabkpv1.DeleteJobResponse, error) {
	if err := s.Jobs.DeleteJob(ctx, req.GetId(), req.GetDeleteData()); err != nil {
		return nil, backupErr(err)
	}
	return &wabkpv1.DeleteJobResponse{}, nil
}

// ListJobs lists the jobs, newest first.
func (s BackupService) ListJobs(ctx context.Context, req *wabkpv1.ListJobsRequest) (*wabkpv1.ListJobsResponse, error) {
	rows, err := s.Queries.ListBackupJobsView(ctx, sqlcgen.ListBackupJobsViewParams{AccountID: req.GetAccountId()})
	if err != nil {
		return nil, internalErr(err)
	}
	out := &wabkpv1.ListJobsResponse{Jobs: make([]*wabkpv1.Job, len(rows))}
	for i, r := range rows {
		out.Jobs[i] = viewProto(r)
	}
	return out, nil
}

// GetJobProgress returns the counters of one job.
func (s BackupService) GetJobProgress(ctx context.Context, req *wabkpv1.GetJobProgressRequest) (*wabkpv1.GetJobProgressResponse, error) {
	job, err := s.job(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	prog, err := s.Jobs.Progress(ctx, []int64{job.GetChatId()})
	if err != nil {
		return nil, internalErr(err)
	}
	return &wabkpv1.GetJobProgressResponse{Job: job, Progress: progressProto(job.GetId(), prog[job.GetChatId()])}, nil
}

// snapshot builds the answer of one push.
func (s BackupService) snapshot(ctx context.Context, accountID int64) (*wabkpv1.WatchProgressResponse, error) {
	rows, err := s.Queries.ListBackupJobsView(ctx, sqlcgen.ListBackupJobsViewParams{AccountID: accountID})
	if err != nil {
		return nil, err
	}
	chatIDs := make([]int64, len(rows))
	for i, r := range rows {
		chatIDs[i] = r.ChatID
	}
	prog, err := s.Jobs.Progress(ctx, chatIDs)
	if err != nil {
		return nil, err
	}
	out := &wabkpv1.WatchProgressResponse{Jobs: make([]*wabkpv1.JobWithProgress, len(rows))}
	for i, r := range rows {
		out.Jobs[i] = &wabkpv1.JobWithProgress{Job: viewProto(r), Progress: progressProto(r.ID, prog[r.ChatID])}
	}
	return out, nil
}

// WatchProgress pushes all jobs with their progress every two seconds until
// the client closes the stream or the server stops.
func (s BackupService) WatchProgress(ctx context.Context, req *wabkpv1.WatchProgressRequest, stream wabkpv1connect.BackupServiceWatchProgressServerStream) error {
	interval := s.ProgressInterval
	if interval <= 0 {
		interval = DefaultProgressInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		msg, err := s.snapshot(ctx, req.GetAccountId())
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return internalErr(err)
		}
		if err := stream.Send(msg); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-s.Done:
			return nil
		case <-ticker.C:
		}
	}
}
