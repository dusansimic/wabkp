package export

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"

	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
	"github.com/dusansimic/wabkp/backend/internal/archive"
	"github.com/dusansimic/wabkp/backend/internal/storage"
)

// memStore is an in-memory Store and Objects for tests.
type memStore struct {
	chats    map[int64][]*archivev1.ArchivedMessage
	media    map[string]MediaRow // by hex hash
	objects  map[string][]byte
	people   []sqlcgen.ListParticipantNamesRow
	streamed int // number of StreamChat calls
}

func (s *memStore) StreamChat(ctx context.Context, chatID int64, r archive.StreamRange, fn func(*archivev1.ArchivedMessage) error) error {
	s.streamed++
	if err := ctx.Err(); err != nil {
		return err
	}
	msgs := slices.Clone(s.chats[chatID])
	slices.SortStableFunc(msgs, func(a, b *archivev1.ArchivedMessage) int {
		if a.GetTsMs() != b.GetTsMs() {
			if a.GetTsMs() < b.GetTsMs() {
				return -1
			}
			return 1
		}
		return strings.Compare(a.GetWaId(), b.GetWaId())
	})
	for _, m := range msgs {
		if r.FromMs > 0 && m.GetTsMs() < r.FromMs {
			continue
		}
		if r.ToMs > 0 && m.GetTsMs() > r.ToMs {
			break
		}
		if err := fn(m); err != nil {
			return err
		}
	}
	return nil
}

func (s *memStore) MediaFiles(_ context.Context, _ int64, shas []string) (map[string]MediaRow, error) {
	out := map[string]MediaRow{}
	for _, h := range shas {
		if r, ok := s.media[h]; ok {
			out[h] = r
		}
	}
	return out, nil
}

func (s *memStore) ListParticipantNames(_ context.Context, arg sqlcgen.ListParticipantNamesParams) ([]sqlcgen.ListParticipantNamesRow, error) {
	var out []sqlcgen.ListParticipantNamesRow
	for _, p := range s.people {
		if slices.Contains(arg.Jids, p.Jid) || (p.AltJid != "" && slices.Contains(arg.Jids, p.AltJid)) {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *memStore) Open(_ context.Context, key, _ string) (*storage.ObjectBody, error) {
	b, ok := s.objects[key]
	if !ok {
		return nil, &types.NoSuchKey{}
	}
	return &storage.ObjectBody{Body: io.NopCloser(bytes.NewReader(b)), Size: int64(len(b)), ContentLength: int64(len(b))}, nil
}

const (
	carol = "381603333333@s.whatsapp.net"
	me    = "381609999999@s.whatsapp.net"

	shaPhoto = "aa11111111111111111111111111111111111111111111111111111111111111"
	shaVoice = "bb22222222222222222222222222222222222222222222222222222222222222"
	shaVideo = "cc33333333333333333333333333333333333333333333333333333333333333"
	shaDoc   = "dd44444444444444444444444444444444444444444444444444444444444444"
	shaStick = "ee55555555555555555555555555555555555555555555555555555555555555"
	shaGone  = "ff66666666666666666666666666666666666666666666666666666666666666" // row exists, object does not
	shaFail  = "1177777777777777777777777777777777777777777777777777777777777777" // download failed
	shaNone  = "2288888888888888888888888888888888888888888888888888888888888888" // no row
)

func at(month time.Month, day, h, m, s int) int64 {
	return time.Date(2026, month, day, h, m, s, 0, time.UTC).UnixMilli()
}

func e2e(m *waE2E.Message) []byte {
	b, err := proto.Marshal(m)
	if err != nil {
		panic(err)
	}
	return b
}

func msg(id string, ts int64, sender string, kind archivev1.Kind, text string) *archivev1.ArchivedMessage {
	return &archivev1.ArchivedMessage{WaId: id, TsMs: ts, SenderJid: sender, Kind: kind, Text: text}
}

func withMedia(m *archivev1.ArchivedMessage, sha string) *archivev1.ArchivedMessage {
	m.MediaSha256 = sha
	return m
}

// fixtureChat is the chat of the golden tests. It has every message kind and
// every kind of change, in two months.
func fixtureStore() *memStore {
	text, image := archivev1.Kind_KIND_TEXT, archivev1.Kind_KIND_IMAGE
	var msgs []*archivev1.ArchivedMessage
	add := func(m ...*archivev1.ArchivedMessage) { msgs = append(msgs, m...) }

	add(msg("S1", at(11, 28, 9, 0, 0), "", archivev1.Kind_KIND_SYSTEM, "GROUP_CREATE: Weekend Trip"))
	add(msg("M01", at(11, 28, 9, 1, 5), alice, text, "Hi all! Who is in for the weekend?"))
	m2 := msg("M02", at(11, 28, 9, 2, 0), me, text, "I am in.\nLet's meet at 8.")
	m2.FromMe, m2.SenderJid = true, me
	add(m2)
	add(withMedia(msg("M03", at(11, 28, 9, 5, 30), bob, image, "The cabin"), shaPhoto))
	add(withMedia(msg("M04", at(11, 28, 9, 6, 0), carol, image, ""), shaNone))
	add(withMedia(msg("M05", at(11, 28, 9, 7, 0), alice, archivev1.Kind_KIND_VOICE, ""), shaVoice))
	// Reply to M03.
	r := msg("M06", at(11, 29, 10, 0, 0), carol, text, "Looks great!")
	r.E2EMessage = e2e(&waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String("Looks great!"),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID: proto.String("M03"), Participant: proto.String(bob),
			QuotedMessage: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("The cabin")}},
		},
	}})
	add(r)
	// Edit chain on M01 (edits come as own rows).
	add(&archivev1.ArchivedMessage{WaId: "E1", TsMs: at(11, 29, 10, 5, 0), SenderJid: alice, Kind: archivev1.Kind_KIND_EDIT, TargetWaId: "M01", Text: "Hi all! Who is in for this weekend?"})
	add(&archivev1.ArchivedMessage{WaId: "E2", TsMs: at(11, 29, 10, 6, 0), SenderJid: alice, Kind: archivev1.Kind_KIND_EDIT, TargetWaId: "M01", Text: "Hi all! Who is in for this weekend? Reply by Friday."})
	// Reactions on M03: bob changes, carol adds, me removes.
	add(&archivev1.ArchivedMessage{WaId: "R1", TsMs: at(11, 29, 11, 0, 0), SenderJid: carol, Kind: archivev1.Kind_KIND_REACTION, TargetWaId: "M03", Text: "😍"})
	add(&archivev1.ArchivedMessage{WaId: "R2", TsMs: at(11, 29, 11, 1, 0), SenderJid: alice, Kind: archivev1.Kind_KIND_REACTION, TargetWaId: "M03", Text: "👍"})
	add(&archivev1.ArchivedMessage{WaId: "R3", TsMs: at(11, 29, 11, 2, 0), SenderJid: alice, Kind: archivev1.Kind_KIND_REACTION, TargetWaId: "M03", Text: "😍"})
	add(&archivev1.ArchivedMessage{WaId: "R4", TsMs: at(11, 29, 11, 3, 0), SenderJid: me, FromMe: true, Kind: archivev1.Kind_KIND_REACTION, TargetWaId: "M03", Text: "👍"})
	add(&archivev1.ArchivedMessage{WaId: "R5", TsMs: at(11, 29, 11, 4, 0), SenderJid: me, FromMe: true, Kind: archivev1.Kind_KIND_REACTION, TargetWaId: "M03", Text: ""})

	// Second month.
	d := withMedia(msg("M07", at(12, 1, 8, 0, 0), bob, archivev1.Kind_KIND_DOCUMENT, "Packing list"), shaDoc)
	d.E2EMessage = e2e(&waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{FileName: proto.String("packing list.pdf")}})
	add(d)
	add(withMedia(msg("M08", at(12, 1, 8, 1, 0), bob, archivev1.Kind_KIND_VIDEO, "Drive there"), shaVideo))
	add(withMedia(msg("M09", at(12, 1, 8, 2, 0), carol, archivev1.Kind_KIND_STICKER, ""), shaStick))
	add(withMedia(msg("M10", at(12, 1, 8, 3, 0), carol, image, "lost one"), shaGone))
	add(withMedia(msg("M11", at(12, 1, 8, 4, 0), carol, image, "failed one"), shaFail))
	loc := msg("M12", at(12, 6, 14, 3, 22), alice, archivev1.Kind_KIND_LOCATION, "Mountain Cabin")
	loc.E2EMessage = e2e(&waE2E.Message{LocationMessage: &waE2E.LocationMessage{
		DegreesLatitude: proto.Float64(43.4125), DegreesLongitude: proto.Float64(20.8997), Name: proto.String("Mountain Cabin"),
	}})
	add(loc)
	add(msg("M13", at(12, 6, 14, 5, 0), bob, archivev1.Kind_KIND_CONTACT, "Ranger Joe"))
	poll := msg("M14", at(12, 6, 15, 0, 0), alice, archivev1.Kind_KIND_POLL, "Dinner?")
	poll.E2EMessage = e2e(&waE2E.Message{PollCreationMessage: &waE2E.PollCreationMessage{
		Name:    proto.String("Dinner?"),
		Options: []*waE2E.PollCreationMessage_Option{{OptionName: proto.String("Pizza")}, {OptionName: proto.String("Grill")}},
	}})
	add(poll)
	add(&archivev1.ArchivedMessage{WaId: "P1", TsMs: at(12, 6, 15, 1, 0), SenderJid: bob, Kind: archivev1.Kind_KIND_POLL, TargetWaId: "M14"})
	add(&archivev1.ArchivedMessage{WaId: "P2", TsMs: at(12, 6, 15, 2, 0), SenderJid: carol, Kind: archivev1.Kind_KIND_POLL, TargetWaId: "M14"})
	add(msg("M15", at(12, 6, 15, 30, 0), carol, text, "<script>alert('x')</script> & \"quotes\" <b>bold</b>"))
	add(msg("M16", at(12, 6, 16, 0, 0), bob, text, "Delete me"))
	add(&archivev1.ArchivedMessage{WaId: "D1", TsMs: at(12, 6, 16, 1, 0), SenderJid: bob, Kind: archivev1.Kind_KIND_REVOKE, TargetWaId: "M16"})
	add(msg("M17", at(12, 6, 16, 30, 0), alice, archivev1.Kind_KIND_UNAVAILABLE, ""))
	stub := msg("M18", at(12, 6, 16, 40, 0), carol, archivev1.Kind_KIND_REVOKE, "")
	stub.TargetWaId = "M18"
	add(stub)
	add(msg("S2", at(12, 7, 7, 0, 0), "", archivev1.Kind_KIND_SYSTEM, ""))
	add(msg("M19", at(12, 7, 7, 5, 0), alice, text, "Good morning ☀️"))

	return &memStore{
		chats: map[int64][]*archivev1.ArchivedMessage{1: msgs, 2: nil},
		media: map[string]MediaRow{
			shaPhoto: {Mimetype: "image/jpeg", FileLength: 11, S3Key: "media/aa/photo", State: "stored"},
			shaVoice: {Mimetype: "audio/ogg; codecs=opus", FileLength: 9, S3Key: "media/bb/voice", State: "stored"},
			shaVideo: {Mimetype: "video/mp4", FileLength: 9, S3Key: "media/cc/video", State: "stored"},
			shaDoc:   {Mimetype: "application/pdf", FileLength: 8, S3Key: "media/dd/doc", State: "stored"},
			shaStick: {Mimetype: "image/webp", FileLength: 8, S3Key: "media/ee/sticker", State: "stored"},
			shaGone:  {Mimetype: "image/jpeg", FileLength: 8, S3Key: "media/ff/gone", State: "stored"},
			shaFail:  {Mimetype: "image/jpeg", FileLength: 0, State: "failed"},
		},
		objects: map[string][]byte{
			"media/aa/photo":   []byte("PHOTO-BYTES"),
			"media/bb/voice":   []byte("VOICE-OGG"),
			"media/cc/video":   []byte("VIDEO-MP4"),
			"media/dd/doc":     []byte("PDF-BYTE"),
			"media/ee/sticker": []byte("STICKER!"),
		},
		people: []sqlcgen.ListParticipantNamesRow{
			{Jid: alice, DisplayName: "Alice Smith", PushName: "ally"},
			{Jid: bob, PushName: "Bobby"},
		},
	}
}

func fixtureChats() []Chat {
	return []Chat{
		{ID: 1, AccountID: 1, JID: "120363000000000001@g.us", Name: "Weekend Trip", Kind: "group"},
		{ID: 2, AccountID: 1, JID: carol, Name: "", Kind: "dm"},
	}
}
