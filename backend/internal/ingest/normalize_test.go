package ingest

import (
	"bytes"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
	"github.com/dusansimic/wabkp/backend/internal/wa"
)

var (
	ownPN   = types.NewJID("111", types.DefaultUserServer)
	peerPN  = types.NewJID("222", types.DefaultUserServer)
	peerLID = types.NewJID("9999", types.HiddenUserServer)
	groupID = types.NewJID("12345-678", types.GroupServer)
	baseTS  = time.Unix(1_700_000_000, 0)
)

func liveMsg(m *waE2E.Message) *events.Message {
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: peerPN, Sender: peerPN},
			ID:            "LIVE1",
			Timestamp:     baseTS,
			PushName:      "Peer",
		},
		RawMessage: m,
		Message:    m,
	}
}

func mediaImage() *waE2E.ImageMessage {
	return &waE2E.ImageMessage{
		Mimetype:      proto.String("image/jpeg"),
		Caption:       proto.String("a photo"),
		FileSHA256:    []byte{1, 2, 3},
		FileEncSHA256: []byte{4, 5, 6},
		MediaKey:      []byte{7, 8, 9},
		FileLength:    proto.Uint64(2048),
		DirectPath:    proto.String("/v/t62/image"),
		JPEGThumbnail: []byte{0xff, 0xd8},
	}
}

func TestNormalizeKinds(t *testing.T) {
	key := &waCommon.MessageKey{ID: proto.String("TARGET1"), RemoteJID: proto.String(peerPN.String())}
	tests := []struct {
		name      string
		msg       *waE2E.Message
		kind      archivev1.Kind
		text      string
		target    string
		mediaMime string // empty: no media
		silent    bool
	}{
		{
			name: "plain conversation",
			msg:  &waE2E.Message{Conversation: proto.String("hello")},
			kind: archivev1.Kind_KIND_TEXT, text: "hello",
		},
		{
			name: "extended text with link preview",
			msg: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
				Text: proto.String("see https://example.com"), Title: proto.String("Example"),
			}},
			kind: archivev1.Kind_KIND_TEXT, text: "see https://example.com",
		},
		{
			name: "image with caption",
			msg:  &waE2E.Message{ImageMessage: mediaImage()},
			kind: archivev1.Kind_KIND_IMAGE, text: "a photo", mediaMime: "image/jpeg",
		},
		{
			name: "instant image",
			msg:  &waE2E.Message{InstantImageMessage: mediaImage()},
			kind: archivev1.Kind_KIND_IMAGE, text: "a photo", mediaMime: "image/jpeg",
		},
		{
			name: "video",
			msg: &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
				Mimetype: proto.String("video/mp4"), Caption: proto.String("clip"), FileSHA256: []byte{9}, MediaKey: []byte{1},
			}},
			kind: archivev1.Kind_KIND_VIDEO, text: "clip", mediaMime: "video/mp4",
		},
		{
			name: "gif is a video",
			msg: &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
				Mimetype: proto.String("video/mp4"), GifPlayback: proto.Bool(true), FileSHA256: []byte{9}, MediaKey: []byte{1},
			}},
			kind: archivev1.Kind_KIND_VIDEO, mediaMime: "video/mp4",
		},
		{
			name: "video note",
			msg: &waE2E.Message{PtvMessage: &waE2E.VideoMessage{
				Mimetype: proto.String("video/mp4"), FileSHA256: []byte{9}, MediaKey: []byte{1},
			}},
			kind: archivev1.Kind_KIND_PTV, mediaMime: "video/mp4",
		},
		{
			name: "instant video is a video note",
			msg: &waE2E.Message{InstantVideoMessage: &waE2E.VideoMessage{
				Mimetype: proto.String("video/mp4"), FileSHA256: []byte{9}, MediaKey: []byte{1},
			}},
			kind: archivev1.Kind_KIND_PTV, mediaMime: "video/mp4",
		},
		{
			name: "voice note (PTT)",
			msg: &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
				Mimetype: proto.String("audio/ogg; codecs=opus"), PTT: proto.Bool(true), FileSHA256: []byte{3}, MediaKey: []byte{1},
			}},
			kind: archivev1.Kind_KIND_VOICE, mediaMime: "audio/ogg; codecs=opus",
		},
		{
			name: "audio file",
			msg: &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
				Mimetype: proto.String("audio/mpeg"), PTT: proto.Bool(false), FileSHA256: []byte{3}, MediaKey: []byte{1},
			}},
			kind: archivev1.Kind_KIND_AUDIO, mediaMime: "audio/mpeg",
		},
		{
			name: "document",
			msg: &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
				Mimetype: proto.String("application/pdf"), FileName: proto.String("a.pdf"), FileSHA256: []byte{5}, MediaKey: []byte{1},
			}},
			kind: archivev1.Kind_KIND_DOCUMENT, mediaMime: "application/pdf",
		},
		{
			name: "document with caption wrapper",
			msg: &waE2E.Message{DocumentWithCaptionMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{
				DocumentMessage: &waE2E.DocumentMessage{
					Mimetype: proto.String("application/pdf"), Caption: proto.String("the report"), FileSHA256: []byte{5}, MediaKey: []byte{1},
				},
			}}},
			kind: archivev1.Kind_KIND_DOCUMENT, text: "the report", mediaMime: "application/pdf",
		},
		{
			name: "sticker",
			msg: &waE2E.Message{StickerMessage: &waE2E.StickerMessage{
				Mimetype: proto.String("image/webp"), FileSHA256: []byte{6}, MediaKey: []byte{1},
			}},
			kind: archivev1.Kind_KIND_STICKER, mediaMime: "image/webp",
		},
		{
			name: "location",
			msg: &waE2E.Message{LocationMessage: &waE2E.LocationMessage{
				DegreesLatitude: proto.Float64(44.8), DegreesLongitude: proto.Float64(20.4), Name: proto.String("Kalemegdan"),
			}},
			kind: archivev1.Kind_KIND_LOCATION, text: "Kalemegdan",
		},
		{
			name: "live location",
			msg: &waE2E.Message{LiveLocationMessage: &waE2E.LiveLocationMessage{
				DegreesLatitude: proto.Float64(1), DegreesLongitude: proto.Float64(2), Caption: proto.String("on my way"),
			}},
			kind: archivev1.Kind_KIND_LOCATION, text: "on my way",
		},
		{
			name: "contact",
			msg: &waE2E.Message{ContactMessage: &waE2E.ContactMessage{
				DisplayName: proto.String("Mira"), Vcard: proto.String("BEGIN:VCARD\nEND:VCARD"),
			}},
			kind: archivev1.Kind_KIND_CONTACT, text: "Mira",
		},
		{
			name: "contacts array",
			msg: &waE2E.Message{ContactsArrayMessage: &waE2E.ContactsArrayMessage{
				DisplayName: proto.String("2 contacts"), Contacts: []*waE2E.ContactMessage{{DisplayName: proto.String("A")}, {DisplayName: proto.String("B")}},
			}},
			kind: archivev1.Kind_KIND_CONTACT, text: "2 contacts",
		},
		{
			name: "poll creation v3",
			msg: &waE2E.Message{PollCreationMessageV3: &waE2E.PollCreationMessage{
				Name: proto.String("Lunch?"), Options: []*waE2E.PollCreationMessage_Option{{OptionName: proto.String("Pizza")}},
			}},
			kind: archivev1.Kind_KIND_POLL, text: "Lunch?",
		},
		{
			name: "poll vote",
			msg: &waE2E.Message{PollUpdateMessage: &waE2E.PollUpdateMessage{
				PollCreationMessageKey: key,
			}},
			kind: archivev1.Kind_KIND_POLL, target: "TARGET1",
		},
		{
			name: "reaction",
			msg:  &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Key: key, Text: proto.String("👍")}},
			kind: archivev1.Kind_KIND_REACTION, text: "👍", target: "TARGET1",
		},
		{
			name: "encrypted reaction",
			msg:  &waE2E.Message{EncReactionMessage: &waE2E.EncReactionMessage{TargetMessageKey: key}},
			kind: archivev1.Kind_KIND_REACTION, target: "TARGET1",
		},
		{
			name: "edit (protocol message)",
			msg: &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
				Type: waE2E.ProtocolMessage_MESSAGE_EDIT.Enum(), Key: key,
				EditedMessage: &waE2E.Message{Conversation: proto.String("fixed text")},
			}},
			kind: archivev1.Kind_KIND_EDIT, text: "fixed text", target: "TARGET1",
		},
		{
			name: "edit with future proof wrapper and caption",
			msg: &waE2E.Message{EditedMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{
				ProtocolMessage: &waE2E.ProtocolMessage{
					Type: waE2E.ProtocolMessage_MESSAGE_EDIT.Enum(), Key: key,
					EditedMessage: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("new caption")}},
				},
			}}},
			kind: archivev1.Kind_KIND_EDIT, text: "new caption", target: "TARGET1",
		},
		{
			name: "revoke",
			msg: &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
				Type: waE2E.ProtocolMessage_REVOKE.Enum(), Key: key,
			}},
			kind: archivev1.Kind_KIND_REVOKE, target: "TARGET1",
		},
		{
			name: "disappearing messages setting is a system message",
			msg: &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
				Type: waE2E.ProtocolMessage_EPHEMERAL_SETTING.Enum(), EphemeralExpiration: proto.Uint32(86400),
			}},
			kind: archivev1.Kind_KIND_SYSTEM,
		},
		{
			name: "history sync notice is silent",
			msg: &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
				Type: waE2E.ProtocolMessage_HISTORY_SYNC_NOTIFICATION.Enum(),
			}},
			kind: archivev1.Kind_KIND_SYSTEM, silent: true,
		},
		{
			name: "ephemeral wrapper around an image",
			msg:  &waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{ImageMessage: mediaImage()}}},
			kind: archivev1.Kind_KIND_IMAGE, text: "a photo", mediaMime: "image/jpeg",
		},
		{
			name: "device sent wrapper around text",
			msg: &waE2E.Message{DeviceSentMessage: &waE2E.DeviceSentMessage{
				DestinationJID: proto.String(peerPN.String()),
				Message:        &waE2E.Message{Conversation: proto.String("from my other phone")},
			}},
			kind: archivev1.Kind_KIND_TEXT, text: "from my other phone",
		},
		{
			name: "view once image is unavailable and has no media",
			msg:  &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: &waE2E.Message{ImageMessage: mediaImage()}}},
			kind: archivev1.Kind_KIND_UNAVAILABLE, text: "a photo",
		},
		{
			name: "view once v1 video is unavailable",
			msg: &waE2E.Message{ViewOnceMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{
				VideoMessage: &waE2E.VideoMessage{FileSHA256: []byte{1}, MediaKey: []byte{1}},
			}}},
			kind: archivev1.Kind_KIND_UNAVAILABLE,
		},
		{
			name: "unknown content is a system message",
			msg:  &waE2E.Message{ButtonsMessage: &waE2E.ButtonsMessage{}},
			kind: archivev1.Kind_KIND_SYSTEM,
		},
		{
			name: "only context info is unavailable",
			msg:  &waE2E.Message{MessageContextInfo: &waE2E.MessageContextInfo{}},
			kind: archivev1.Kind_KIND_UNAVAILABLE,
		},
		{
			name: "no message at all is unavailable",
			msg:  nil,
			kind: archivev1.Kind_KIND_UNAVAILABLE,
		},
		{
			name: "media without file hash has no media ref",
			msg:  &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("x")}},
			kind: archivev1.Kind_KIND_IMAGE, text: "x",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			nm, refs := Normalize(liveMsg(tt.msg))
			if nm.Kind != tt.kind {
				t.Errorf("kind = %v, want %v", nm.Kind, tt.kind)
			}
			if nm.Text != tt.text {
				t.Errorf("text = %q, want %q", nm.Text, tt.text)
			}
			if nm.TargetWAID != tt.target {
				t.Errorf("target = %q, want %q", nm.TargetWAID, tt.target)
			}
			if nm.Silent != tt.silent {
				t.Errorf("silent = %v, want %v", nm.Silent, tt.silent)
			}
			if tt.mediaMime == "" {
				if len(refs) != 0 || len(nm.Media) != 0 {
					t.Errorf("unexpected media: %+v", refs)
				}
			} else {
				if len(refs) != 1 {
					t.Fatalf("media refs = %d, want 1", len(refs))
				}
				if refs[0].Mimetype != tt.mediaMime || refs[0].Kind != tt.kind {
					t.Errorf("media ref = %+v", refs[0])
				}
			}
			if nm.WAID != "LIVE1" || !nm.Timestamp.Equal(baseTS) || nm.PushName != "Peer" || nm.SenderJID != peerPN.String() {
				t.Errorf("envelope: %+v", nm)
			}
		})
	}
}

func TestNormalizeMediaFields(t *testing.T) {
	nm, refs := Normalize(liveMsg(&waE2E.Message{ImageMessage: mediaImage()}))
	r := refs[0]
	if !bytes.Equal(r.FileSHA256, []byte{1, 2, 3}) || !bytes.Equal(r.FileEncSHA256, []byte{4, 5, 6}) ||
		!bytes.Equal(r.MediaKey, []byte{7, 8, 9}) || r.FileLength != 2048 || r.DirectPath != "/v/t62/image" {
		t.Errorf("media ref: %+v", r)
	}
	if got := nm.Archived().GetMediaSha256(); got != "010203" {
		t.Errorf("media_sha256 = %q", got)
	}

	doc, _ := Normalize(liveMsg(&waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
		FileName: proto.String("report.pdf"), FileSHA256: []byte{1},
	}}))
	if doc.Media[0].FileName != "report.pdf" {
		t.Errorf("file name = %q", doc.Media[0].FileName)
	}
}

func TestNormalizeKeepsRawProto(t *testing.T) {
	msg := &waE2E.Message{ImageMessage: mediaImage()}
	live, _ := Normalize(liveMsg(msg))
	if len(live.WebMessageInfo) != 0 || len(live.E2EMessage) == 0 {
		t.Fatalf("live raw: web=%d e2e=%d", len(live.WebMessageInfo), len(live.E2EMessage))
	}
	var back waE2E.Message
	if err := proto.Unmarshal(live.E2EMessage, &back); err != nil || !proto.Equal(&back, msg) {
		t.Errorf("raw e2e does not round-trip: %v", err)
	}

	web := &waWeb.WebMessageInfo{
		Key:              &waCommon.MessageKey{RemoteJID: proto.String(peerPN.String()), FromMe: proto.Bool(false), ID: proto.String("HIST1")},
		Message:          msg,
		MessageTimestamp: proto.Uint64(uint64(baseTS.Unix())),
		PushName:         proto.String("Peer"),
	}
	evt, err := wa.NewOfflineParser(ownPN, types.EmptyJID).ParseWebMessage(peerPN, web)
	if err != nil {
		t.Fatal(err)
	}
	hist, _ := Normalize(evt)
	if len(hist.E2EMessage) != 0 || len(hist.WebMessageInfo) == 0 {
		t.Fatalf("history raw: web=%d e2e=%d", len(hist.WebMessageInfo), len(hist.E2EMessage))
	}
	var backWeb waWeb.WebMessageInfo
	if err := proto.Unmarshal(hist.WebMessageInfo, &backWeb); err != nil || !proto.Equal(&backWeb, web) {
		t.Errorf("raw web message does not round-trip: %v", err)
	}
	if hist.WAID != "HIST1" || hist.Kind != archivev1.Kind_KIND_IMAGE || hist.Text != "a photo" {
		t.Errorf("history message: %+v", hist)
	}
}

// historyMsg parses a web message like the history import does.
func historyMsg(t *testing.T, chat types.JID, web *waWeb.WebMessageInfo) *events.Message {
	t.Helper()
	evt, err := wa.NewOfflineParser(ownPN, types.EmptyJID).ParseWebMessage(chat, web)
	if err != nil {
		t.Fatal(err)
	}
	return evt
}

func TestNormalizeHistoryEditIsNotRewritten(t *testing.T) {
	// ParseWebMessage replaces the ID and the content of an edit with those of
	// the edited message. Normalize reports the edit itself.
	web := &waWeb.WebMessageInfo{
		Key:              &waCommon.MessageKey{RemoteJID: proto.String(peerPN.String()), ID: proto.String("EDITMSG")},
		MessageTimestamp: proto.Uint64(uint64(baseTS.Unix())),
		Message: &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
			Type:          waE2E.ProtocolMessage_MESSAGE_EDIT.Enum(),
			Key:           &waCommon.MessageKey{ID: proto.String("ORIGINAL")},
			EditedMessage: &waE2E.Message{Conversation: proto.String("v2")},
		}},
	}
	evt := historyMsg(t, peerPN, web)
	if evt.Info.ID != "ORIGINAL" {
		t.Fatalf("test setup: whatsmeow did not rewrite the ID (%s)", evt.Info.ID)
	}
	nm, _ := Normalize(evt)
	if nm.Kind != archivev1.Kind_KIND_EDIT || nm.WAID != "EDITMSG" || nm.TargetWAID != "ORIGINAL" || nm.Text != "v2" {
		t.Errorf("edit: %+v", nm)
	}
}

func TestNormalizeHistoryStubs(t *testing.T) {
	stub := func(typ waWeb.WebMessageInfo_StubType, params ...string) *waWeb.WebMessageInfo {
		return &waWeb.WebMessageInfo{
			Key:                   &waCommon.MessageKey{RemoteJID: proto.String(groupID.String()), ID: proto.String("STUB1"), Participant: proto.String(peerPN.String())},
			MessageTimestamp:      proto.Uint64(uint64(baseTS.Unix())),
			MessageStubType:       typ.Enum(),
			MessageStubParameters: params,
		}
	}
	tests := []struct {
		name   string
		web    *waWeb.WebMessageInfo
		kind   archivev1.Kind
		text   string
		target string
	}{
		{"group event is system", stub(waWeb.WebMessageInfo_GROUP_PARTICIPANT_ADD, "333@s.whatsapp.net"), archivev1.Kind_KIND_SYSTEM, "GROUP_PARTICIPANT_ADD: 333@s.whatsapp.net", ""},
		{"ciphertext stub is unavailable", stub(waWeb.WebMessageInfo_CIPHERTEXT), archivev1.Kind_KIND_UNAVAILABLE, "CIPHERTEXT", ""},
		{"revoke stub keeps the id", stub(waWeb.WebMessageInfo_REVOKE), archivev1.Kind_KIND_REVOKE, "", "STUB1"},
		{"no content and no stub is unavailable", &waWeb.WebMessageInfo{
			Key:              &waCommon.MessageKey{RemoteJID: proto.String(groupID.String()), ID: proto.String("STUB1"), Participant: proto.String(peerPN.String())},
			MessageTimestamp: proto.Uint64(uint64(baseTS.Unix())),
		}, archivev1.Kind_KIND_UNAVAILABLE, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			nm, _ := Normalize(historyMsg(t, groupID, tt.web))
			if nm.Kind != tt.kind || nm.Text != tt.text || nm.TargetWAID != tt.target || nm.WAID != "STUB1" {
				t.Errorf("got %+v", nm)
			}
			if nm.SenderJID != peerPN.String() {
				t.Errorf("sender = %q", nm.SenderJID)
			}
		})
	}
}

func TestNormalizeSender(t *testing.T) {
	evt := liveMsg(&waE2E.Message{Conversation: proto.String("x")})
	evt.Info.Sender = peerLID
	evt.Info.SenderAlt = types.NewADJID("222", 0, 3) // phone JID with device part

	nm, _ := Normalize(evt)
	if nm.SenderJID != peerPN.String() || nm.SenderAltJID != peerLID.String() {
		t.Errorf("LID sender with phone alt: %q / %q", nm.SenderJID, nm.SenderAltJID)
	}

	evt.Info.Sender, evt.Info.SenderAlt = peerPN, peerLID
	nm, _ = Normalize(evt)
	if nm.SenderJID != peerPN.String() || nm.SenderAltJID != peerLID.String() {
		t.Errorf("phone sender with LID alt: %q / %q", nm.SenderJID, nm.SenderAltJID)
	}

	evt.Info.Sender, evt.Info.SenderAlt = types.NewADJID("222", 0, 5), types.EmptyJID
	nm, _ = Normalize(evt)
	if nm.SenderJID != peerPN.String() || nm.SenderAltJID != "" {
		t.Errorf("device part must be removed: %q / %q", nm.SenderJID, nm.SenderAltJID)
	}
}

func TestNormalizeUndecryptable(t *testing.T) {
	nm := NormalizeUndecryptable(&events.UndecryptableMessage{
		Info:            types.MessageInfo{MessageSource: types.MessageSource{Chat: peerPN, Sender: peerPN}, ID: "U1", Timestamp: baseTS},
		IsUnavailable:   true,
		UnavailableType: events.UnavailableTypeViewOnce,
	})
	if nm.Kind != archivev1.Kind_KIND_UNAVAILABLE || nm.Text != "view_once" || nm.WAID != "U1" {
		t.Errorf("got %+v", nm)
	}
}

func TestEveryKindIsCovered(t *testing.T) {
	// The table test must hit all 16 kinds of the plan.
	seen := map[archivev1.Kind]bool{}
	for _, m := range []*waE2E.Message{
		{Conversation: proto.String("x")}, {ImageMessage: mediaImage()},
		{VideoMessage: &waE2E.VideoMessage{}}, {PtvMessage: &waE2E.VideoMessage{}},
		{AudioMessage: &waE2E.AudioMessage{PTT: proto.Bool(true)}}, {AudioMessage: &waE2E.AudioMessage{}},
		{DocumentMessage: &waE2E.DocumentMessage{}}, {StickerMessage: &waE2E.StickerMessage{}},
		{LocationMessage: &waE2E.LocationMessage{}}, {ContactMessage: &waE2E.ContactMessage{}},
		{PollCreationMessage: &waE2E.PollCreationMessage{}},
		{ReactionMessage: &waE2E.ReactionMessage{}},
		{ProtocolMessage: &waE2E.ProtocolMessage{Type: waE2E.ProtocolMessage_MESSAGE_EDIT.Enum()}},
		{ProtocolMessage: &waE2E.ProtocolMessage{Type: waE2E.ProtocolMessage_REVOKE.Enum()}},
		{ButtonsMessage: &waE2E.ButtonsMessage{}}, nil,
	} {
		nm, _ := Normalize(liveMsg(m))
		seen[nm.Kind] = true
	}
	for k := archivev1.Kind_KIND_TEXT; k <= archivev1.Kind_KIND_UNAVAILABLE; k++ {
		if !seen[k] {
			t.Errorf("kind %v is never produced", k)
		}
	}
}
