package archive_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
	"github.com/dusansimic/wabkp/backend/internal/archive"
)

func streamAll(t *testing.T, svc *archive.Service, chat int64, r archive.StreamRange) []*archivev1.ArchivedMessage {
	t.Helper()
	var out []*archivev1.ArchivedMessage
	err := svc.StreamChat(context.Background(), chat, r, func(m *archivev1.ArchivedMessage) error {
		out = append(out, m)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestStreamChatMergesSegmentsAndStaging(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	chat := e.newChat(t, 1, "1@g.us")
	old := time.Now().Add(-10 * 24 * time.Hour)

	// Two segments that overlap in time (late history), then staged rows.
	e.stage(t, chat, fixture(300, 1, old, false), nil)
	if _, err := e.svc.SealChatNow(ctx, chat); err != nil {
		t.Fatal(err)
	}
	e.stage(t, chat, fixture(120, 3, old.Add(time.Hour), false), nil)
	if _, err := e.svc.SealChatNow(ctx, chat); err != nil {
		t.Fatal(err)
	}
	if n := len(e.segments(t, chat)); n != 2 {
		t.Fatalf("%d segments, want 2 overlapping ones", n)
	}
	e.stage(t, chat, fixture(2500, 2, time.Now().Add(-6*time.Hour), false), nil) // more than one staged page

	all := readAll(t, e.svc, chat, 1000) // newest first
	slices.Reverse(all)
	got := streamAll(t, e.svc, chat, archive.StreamRange{})
	if len(got) != 300+120+2500 {
		t.Fatalf("streamed %d messages, want %d", len(got), 2920)
	}
	if !slices.Equal(ids(got), ids(all)) {
		t.Fatal("the stream is not in the order of ReadChat")
	}
	for i := 1; i < len(got); i++ {
		if got[i-1].TsMs > got[i].TsMs {
			t.Fatalf("not sorted at %d", i)
		}
	}

	// A range keeps both ends.
	from, to := got[100].TsMs, got[400].TsMs
	part := streamAll(t, e.svc, chat, archive.StreamRange{FromMs: from, ToMs: to})
	var want []*archivev1.ArchivedMessage
	for _, m := range got {
		if m.TsMs >= from && m.TsMs <= to {
			want = append(want, m)
		}
	}
	if !slices.Equal(ids(part), ids(want)) {
		t.Errorf("range: %d messages, want %d", len(part), len(want))
	}
	// A range only in the staged rows.
	staged := streamAll(t, e.svc, chat, archive.StreamRange{FromMs: got[len(got)-50].TsMs})
	if len(staged) != 50 {
		t.Errorf("tail: %d messages, want 50", len(staged))
	}

	// fn errors stop the stream.
	stop := fmt.Errorf("stop")
	n := 0
	err := e.svc.StreamChat(ctx, chat, archive.StreamRange{}, func(*archivev1.ArchivedMessage) error {
		n++
		if n == 10 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) || n != 10 {
		t.Errorf("err = %v after %d messages", err, n)
	}
	if got := streamAll(t, e.svc, e.newChat(t, 1, "empty@g.us"), archive.StreamRange{}); len(got) != 0 {
		t.Errorf("empty chat gave %d messages", len(got))
	}
}

func TestReadModifiers(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	chat := e.newChat(t, 1, "1@g.us")
	base := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	at := func(i int) int64 { return base.Add(time.Duration(i) * time.Minute).UnixMilli() }
	text := func(id string, i int) *archivev1.ArchivedMessage {
		return &archivev1.ArchivedMessage{WaId: id, TsMs: at(i), SenderJid: "a@s.whatsapp.net", Kind: archivev1.Kind_KIND_TEXT, Text: id}
	}
	mod := func(id string, i int, kind archivev1.Kind, target, txt string) *archivev1.ArchivedMessage {
		return &archivev1.ArchivedMessage{WaId: id, TsMs: at(i), SenderJid: "a@s.whatsapp.net", Kind: kind, TargetWaId: target, Text: txt}
	}
	// Sealed: the messages and the first reaction and edit.
	e.stage(t, chat, []*archivev1.ArchivedMessage{
		text("T1", 1), text("T2", 2),
		mod("R1", 3, archivev1.Kind_KIND_REACTION, "T1", "👍"),
		mod("E1", 4, archivev1.Kind_KIND_EDIT, "T2", "T2 edited"),
	}, nil)
	if _, err := e.svc.SealChatNow(ctx, chat); err != nil {
		t.Fatal(err)
	}
	// Staged: later changes.
	e.stage(t, chat, []*archivev1.ArchivedMessage{
		mod("R2", 5, archivev1.Kind_KIND_REACTION, "T1", "❤️"),
		mod("D1", 6, archivev1.Kind_KIND_REVOKE, "T2", ""),
		text("T3", 7),
		// A history stub that targets itself is not a modifier of another message.
		mod("T4", 8, archivev1.Kind_KIND_REVOKE, "T4", ""),
	}, nil)

	got, err := e.svc.ReadModifiers(ctx, chat, []string{"T1", "T2", "T3"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"R1", "E1", "R2", "D1"}; !slices.Equal(ids(got), want) {
		t.Fatalf("modifiers = %v, want %v", ids(got), want)
	}
	if got[1].GetText() != "T2 edited" {
		t.Errorf("sealed modifier content is wrong: %+v", got[1])
	}
	got, err = e.svc.ReadModifiers(ctx, chat, []string{"T1"})
	if err != nil || !slices.Equal(ids(got), []string{"R1", "R2"}) {
		t.Errorf("only T1: %v %v", ids(got), err)
	}
	if got, err := e.svc.ReadModifiers(ctx, chat, nil); err != nil || len(got) != 0 {
		t.Errorf("no targets: %v %v", got, err)
	}
}

// A compaction that replaces the segments while an export streams the chat
// must not fail the stream: it continues after the last message, once each.
func TestStreamChatContinuesAfterCompaction(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	chat := e.newChat(t, 1, "c@g.us")
	jan := time.Date(2025, 1, 3, 10, 0, 0, 0, time.UTC)
	for i := range 3 {
		e.stage(t, chat, fixture(30, uint64(i+1), jan.Add(time.Duration(i)*24*time.Hour), false), nil)
		if _, err := e.svc.SealChatNow(ctx, chat); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(e.segments(t, chat)); n != 3 {
		t.Fatalf("%d segments, want 3", n)
	}
	want := streamAll(t, e.svc, chat, archive.StreamRange{})
	if len(want) != 90 {
		t.Fatalf("%d messages, want 90", len(want))
	}

	var got []*archivev1.ArchivedMessage
	compacted := false
	err := e.svc.StreamChat(ctx, chat, archive.StreamRange{}, func(m *archivev1.ArchivedMessage) error {
		got = append(got, m)
		if len(got) == 10 && !compacted {
			compacted = true
			res, err := e.svc.Compact(ctx)
			if err != nil || res.Created != 1 {
				t.Errorf("compaction = %+v, %v", res, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("stream failed after the compaction: %v", err)
	}
	if !slices.Equal(ids(got), ids(want)) {
		t.Errorf("streamed %d messages, want the same %d in the same order", len(got), len(want))
	}
	if n := len(e.segments(t, chat)); n != 1 {
		t.Errorf("%d segments after compaction, want 1", n)
	}
}
