package export

import (
	"archive/zip"
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
	"github.com/dusansimic/wabkp/backend/internal/archive"
	"github.com/dusansimic/wabkp/backend/internal/storage"
)

// Format is an output format of an export.
type Format string

// The export formats.
const (
	FormatJSON Format = "json"
	FormatTXT  Format = "txt"
	FormatHTML Format = "html"
)

// Valid tells if f is a known format.
func (f Format) Valid() bool { return f == FormatJSON || f == FormatTXT || f == FormatHTML }

// Chat is a chat of an export.
type Chat struct {
	ID        int64
	AccountID int64
	JID       string
	Name      string
	Kind      string
}

// Params describe an export.
type Params struct {
	Chats   []Chat
	Formats []Format
	// ContentKinds is the mask of wanted message kinds (see KindBit).
	ContentKinds int
	// From and To limit the messages by time. A zero time is "no limit".
	From, To time.Time
	// Location is the zone of the times in the files. Nil means UTC.
	Location *time.Location
}

// MediaRow is a media file of the database.
type MediaRow struct {
	Mimetype   string
	FileLength int64
	S3Key      string
	State      string
}

// Store gives the builder the data of the chats.
type Store interface {
	NameQueries
	// StreamChat calls fn for the messages of a chat in (ts, wa_id) order.
	StreamChat(ctx context.Context, chatID int64, r archive.StreamRange, fn func(*archivev1.ArchivedMessage) error) error
	// MediaFiles returns the media rows of an account by the hex of the
	// plaintext hash. Hashes without a row are missing in the result.
	MediaFiles(ctx context.Context, accountID int64, shas []string) (map[string]MediaRow, error)
}

// Objects opens the media files. storage.Store does.
type Objects interface {
	Open(ctx context.Context, key, rangeHeader string) (*storage.ObjectBody, error)
}

// Progress is the state of a running export.
type Progress struct {
	ChatsDone int
	// Messages is the number of exported messages (of the first format pass).
	Messages int64
	// Media is the number of media files in the ZIP.
	Media int64
	// Bytes is the number of ZIP bytes written so far.
	Bytes int64
}

// Builder makes the ZIP of an export.
type Builder struct {
	Store   Store
	Objects Objects
	Log     *slog.Logger
	// Now gives the time for ZIP entries and "exported at". Default time.Now.
	Now func() time.Time
	// OnProgress is called every few seconds and after each chat. An error
	// stops the export (for example: the export was deleted).
	OnProgress func(Progress) error
	// ProgressInterval is the time between progress calls. Default 2 seconds.
	ProgressInterval time.Duration
	// BatchSize is the number of messages that are resolved together. Default 500.
	BatchSize int
}

// countingWriter counts the bytes that go to the ZIP stream.
type countingWriter struct {
	w io.Writer
	n atomic.Int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n.Add(int64(n))
	return n, err
}

// run is the state of one Build call.
type run struct {
	b      *Builder
	p      *Params
	zw     *zip.Writer
	cw     *countingWriter
	now    time.Time
	loc    *time.Location
	fromMs int64
	toMs   int64

	// written has the media files that are in the ZIP, by hash. A hash that is
	// not here has no file: it is "not available" in the text output.
	written map[string]*MediaFile
	// skipped has the hashes that were looked at and have no usable file.
	skipped map[string]bool

	prog     Progress
	lastTick time.Time
	summary  []chatSummary
}

// chatSummary is what the index page needs of a chat.
type chatSummary struct {
	Chat   Chat
	Slug   string
	Count  int64
	First  time.Time
	Last   time.Time
	Months []string
}

// Build writes the ZIP to w and returns the final counters. It reads each chat in several passes, so memory
// stays small: the passes keep an index of the modifiers (edits, reactions) of
// one chat and a batch of messages.
//
// The ZIP has a single stream of entries, so each text file is written in its
// own pass over the chat, after the media pass of the chat.
func (b *Builder) Build(ctx context.Context, p Params, w io.Writer) (Progress, error) {
	if len(p.Chats) == 0 {
		return Progress{}, errors.New("export: no chats")
	}
	if len(p.Formats) == 0 {
		return Progress{}, errors.New("export: no formats")
	}
	for _, f := range p.Formats {
		if !f.Valid() {
			return Progress{}, fmt.Errorf("export: unknown format %q", f)
		}
	}
	if b.Now == nil {
		b.Now = time.Now
	}
	if b.Log == nil {
		b.Log = slog.New(slog.DiscardHandler)
	}
	if b.BatchSize <= 0 {
		b.BatchSize = 500
	}
	if b.ProgressInterval <= 0 {
		b.ProgressInterval = 2 * time.Second
	}
	r := &run{
		b: b, p: &p, loc: cmp.Or(p.Location, time.UTC),
		written: map[string]*MediaFile{}, skipped: map[string]bool{},
	}
	if !p.From.IsZero() {
		r.fromMs = p.From.UnixMilli()
	}
	if !p.To.IsZero() {
		r.toMs = p.To.UnixMilli()
	}
	r.now = b.Now().In(r.loc)
	r.cw = &countingWriter{w: w}
	r.zw = zip.NewWriter(r.cw)

	if err := r.textFile("README.txt", func(w io.Writer) error {
		_, err := io.WriteString(w, readme(p.Formats, r.loc.String()))
		return err
	}); err != nil {
		return r.prog, err
	}
	used := map[string]bool{}
	for _, chat := range p.Chats {
		slug := chatSlug(chat)
		for used[slug] {
			slug += "-x"
		}
		used[slug] = true
		if err := r.chat(ctx, chat, slug); err != nil {
			return r.prog, fmt.Errorf("chat %d: %w", chat.ID, err)
		}
		r.prog.ChatsDone++
		if err := r.tick(true); err != nil {
			return r.prog, err
		}
	}
	if slices.Contains(p.Formats, FormatHTML) {
		if err := r.writeIndexHTML(); err != nil {
			return r.prog, err
		}
	}
	if err := r.zw.Close(); err != nil {
		return r.prog, fmt.Errorf("close zip: %w", err)
	}
	r.prog.Bytes = r.cw.n.Load()
	return r.prog, r.tick(true)
}

// tick reports the progress, at most once per interval unless forced.
func (r *run) tick(force bool) error {
	if r.b.OnProgress == nil {
		return nil
	}
	if !force && time.Since(r.lastTick) < r.b.ProgressInterval {
		return nil
	}
	r.lastTick = time.Now()
	r.prog.Bytes = r.cw.n.Load()
	return r.b.OnProgress(r.prog)
}

// entryWriter is an open text entry of the ZIP with a buffer.
type entryWriter struct {
	*bufio.Writer
}

// Close flushes the buffer. The ZIP closes the entry when the next one starts.
func (e *entryWriter) Close() error { return e.Flush() }

// openEntry starts a Deflate entry. Close the writer before you start another
// entry or write media.
func (r *run) openEntry(name string) (*entryWriter, error) {
	w, err := r.zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: r.now})
	if err != nil {
		return nil, err
	}
	return &entryWriter{bufio.NewWriterSize(w, 64<<10)}, nil
}

// textFile adds a Deflate entry that fn writes.
func (r *run) textFile(name string, fn func(io.Writer) error) error {
	ew, err := r.openEntry(name)
	if err != nil {
		return err
	}
	if err := fn(ew); err != nil {
		return err
	}
	return ew.Close()
}

func (r *run) chat(ctx context.Context, chat Chat, slug string) error {
	cr := &chatRun{
		run: r, chat: chat, slug: slug, idx: NewIndex(),
		names:   NewNames(r.b.Store, chat.AccountID),
		senders: map[string]bool{},
	}
	if err := cr.index(ctx); err != nil {
		return err
	}
	if cr.count > 0 {
		if err := cr.writeMedia(ctx); err != nil {
			return err
		}
	}
	countMessages := true
	for _, f := range r.p.Formats {
		var err error
		switch f {
		case FormatJSON:
			err = cr.writeJSON(ctx, countMessages)
		case FormatTXT:
			err = cr.writeTXT(ctx, countMessages)
		case FormatHTML:
			err = cr.writeHTML(ctx, countMessages)
		}
		if err != nil {
			return err
		}
		countMessages = false
	}
	r.summary = append(r.summary, chatSummary{
		Chat: chat, Slug: slug, Count: cr.count, First: cr.first, Last: cr.last, Months: cr.months,
	})
	return nil
}

// chatRun is the state for one chat.
type chatRun struct {
	*run
	chat  Chat
	slug  string
	idx   *Index
	names *Names

	// Found by the index pass.
	count   int64
	first   time.Time
	last    time.Time
	months  []string // yyyy-mm, ascending
	senders map[string]bool
}

// wanted tells if a base message is in the export.
func (cr *chatRun) wanted(m *archivev1.ArchivedMessage) bool {
	if IsModifier(m) || !KindWanted(cr.p.ContentKinds, m.GetKind()) {
		return false
	}
	if cr.fromMs > 0 && m.GetTsMs() < cr.fromMs {
		return false
	}
	if cr.toMs > 0 && m.GetTsMs() > cr.toMs {
		return false
	}
	return true
}

// index is the first pass: it collects the modifiers, and counts the
// messages and the months.
func (cr *chatRun) index(ctx context.Context) error {
	// A modifier is always newer than its target, so nothing before From is needed.
	err := cr.b.Store.StreamChat(ctx, cr.chat.ID, archive.StreamRange{FromMs: cr.fromMs}, func(m *archivev1.ArchivedMessage) error {
		if IsModifier(m) {
			cr.idx.Add(m)
			return nil
		}
		if !cr.wanted(m) {
			return nil
		}
		ts := time.UnixMilli(m.GetTsMs()).In(cr.loc)
		if cr.count == 0 {
			cr.first = ts
		}
		cr.last = ts
		cr.count++
		month := ts.Format("2006-01")
		if len(cr.months) == 0 || cr.months[len(cr.months)-1] != month {
			cr.months = append(cr.months, month)
		}
		if !m.GetFromMe() && m.GetSenderJid() != "" {
			cr.senders[m.GetSenderJid()] = true
		}
		return nil
	})
	return err
}

// views streams the messages of the export as views, in time order.
func (cr *chatRun) views(ctx context.Context, countMessages bool, fn func(*View) error) error {
	batch := make([]*Merged, 0, cr.b.BatchSize)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := cr.loadNames(ctx, batch); err != nil {
			return err
		}
		for _, mg := range batch {
			if err := fn(cr.view(mg)); err != nil {
				return err
			}
		}
		if countMessages {
			cr.prog.Messages += int64(len(batch))
		}
		batch = batch[:0]
		return cr.tick(false)
	}
	err := cr.b.Store.StreamChat(ctx, cr.chat.ID, archive.StreamRange{FromMs: cr.fromMs, ToMs: cr.toMs}, func(m *archivev1.ArchivedMessage) error {
		if !cr.wanted(m) {
			return nil
		}
		batch = append(batch, cr.idx.Apply(m))
		if len(batch) >= cr.b.BatchSize {
			return flush()
		}
		return nil
	})
	if err != nil {
		return err
	}
	return flush()
}

func (cr *chatRun) loadNames(ctx context.Context, batch []*Merged) error {
	var jids []string
	for _, mg := range batch {
		if !mg.Msg.GetFromMe() {
			jids = append(jids, mg.Msg.GetSenderJid())
		}
		if mg.Reply != nil {
			jids = append(jids, mg.Reply.SenderJID)
		}
		for _, rc := range mg.Reactions {
			for _, s := range rc.Senders {
				jids = append(jids, s.JID)
			}
		}
	}
	return cr.names.Load(ctx, jids)
}

func (cr *chatRun) sender(jid string, fromMe bool) SenderView {
	return SenderView{JID: jid, Name: cr.names.Name(jid, fromMe), FromMe: fromMe}
}

// editHistory moves the times of the edits to the zone of the export.
func (cr *chatRun) editHistory(list []Edit) []Edit {
	if len(list) == 0 {
		return nil
	}
	out := make([]Edit, len(list))
	for i, e := range list {
		out[i] = Edit{Ts: e.Ts.In(cr.loc), Text: e.Text}
	}
	return out
}

func (cr *chatRun) view(mg *Merged) *View {
	m := mg.Msg
	v := &View{
		ID: m.GetWaId(), Ts: time.UnixMilli(m.GetTsMs()).In(cr.loc),
		Sender: cr.sender(m.GetSenderJid(), m.GetFromMe()),
		Kind:   m.GetKind(), Text: mg.Text,
		Edited: mg.Edited, EditedAt: mg.EditedAt.In(cr.loc), EditHistory: cr.editHistory(mg.EditHistory),
		Deleted: mg.Deleted, DeletedAt: mg.DeletedAt.In(cr.loc),
		FileName: mg.FileName, Location: mg.Location, Poll: mg.Poll,
	}
	if m.GetKind() == archivev1.Kind_KIND_SYSTEM && m.GetSenderJid() == "" {
		v.Sender = SenderView{} // a notice has no sender
	}
	if mg.Reply != nil {
		v.Reply = &ReplyView{
			WaID:   mg.Reply.WaID,
			Sender: cr.sender(mg.Reply.SenderJID, false),
			Kind:   mg.Reply.Kind, Text: mg.Reply.Text,
		}
	}
	for _, rc := range mg.Reactions {
		rv := ReactionView{Emoji: rc.Emoji}
		for _, s := range rc.Senders {
			rv.Senders = append(rv.Senders, cr.sender(s.JID, s.FromMe))
		}
		v.Reactions = append(v.Reactions, rv)
	}
	if sha := m.GetMediaSha256(); sha != "" {
		v.HasMedia = true
		v.Media = cr.written[sha]
	}
	return v
}

// writeMedia is the media pass: it copies the media files of the chat into the
// ZIP, once per file for the whole export.
func (cr *chatRun) writeMedia(ctx context.Context) error {
	var shas []string
	pending := map[string]bool{}
	flush := func() error {
		if len(shas) == 0 {
			return nil
		}
		rows, err := cr.b.Store.MediaFiles(ctx, cr.chat.AccountID, shas)
		if err != nil {
			return fmt.Errorf("read media rows: %w", err)
		}
		for _, sha := range shas {
			if err := cr.copyMedia(ctx, sha, rows); err != nil {
				return err
			}
		}
		shas = shas[:0]
		clear(pending)
		return cr.tick(false)
	}
	err := cr.b.Store.StreamChat(ctx, cr.chat.ID, archive.StreamRange{FromMs: cr.fromMs, ToMs: cr.toMs}, func(m *archivev1.ArchivedMessage) error {
		sha := m.GetMediaSha256()
		if sha == "" || !cr.wanted(m) || cr.written[sha] != nil || cr.skipped[sha] || pending[sha] {
			return nil
		}
		pending[sha] = true
		shas = append(shas, sha)
		if len(shas) >= cr.b.BatchSize {
			return flush()
		}
		return nil
	})
	if err != nil {
		return err
	}
	return flush()
}

func (cr *chatRun) copyMedia(ctx context.Context, sha string, rows map[string]MediaRow) error {
	row, ok := rows[sha]
	if !ok || row.State != "stored" || row.S3Key == "" {
		cr.skipped[sha] = true
		return nil
	}
	obj, err := cr.b.Objects.Open(ctx, row.S3Key, "")
	if err != nil {
		if storage.IsNotFound(err) {
			cr.b.Log.Warn("export: media object is missing", "key", row.S3Key)
			cr.skipped[sha] = true
			return nil
		}
		return err
	}
	defer func() { _ = obj.Body.Close() }()
	mf := &MediaFile{Path: MediaPath(sha, row.Mimetype), Mimetype: row.Mimetype, SHA256: sha}
	// Media files are mostly compressed already. Store keeps them as they are.
	w, err := cr.zw.CreateHeader(&zip.FileHeader{Name: mf.Path, Method: zip.Store, Modified: cr.now})
	if err != nil {
		return err
	}
	n, err := io.Copy(w, obj.Body)
	if err != nil {
		return fmt.Errorf("copy media %s: %w", sha, err)
	}
	mf.Size = n
	cr.written[sha] = mf
	cr.prog.Media++
	return nil
}

// chatSlug makes the directory name of a chat: readable name and the ID.
func chatSlug(c Chat) string {
	var sb strings.Builder
	dash := true
	n := 0
	for _, r := range strings.ToLower(c.Name) {
		if n >= 40 {
			break
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			sb.WriteRune(r)
			dash = false
			n++
		} else if !dash {
			sb.WriteByte('-')
			dash = true
			n++
		}
	}
	s := strings.Trim(sb.String(), "-")
	if s == "" {
		s = "chat"
	}
	return fmt.Sprintf("%s-%d", s, c.ID)
}
