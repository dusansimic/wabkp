package export

import (
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"

	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
)

const (
	alice = "381601111111@s.whatsapp.net"
	bob   = "381602222222@s.whatsapp.net"
)

func ms(sec int) int64 { return time.Date(2026, 12, 6, 14, 0, sec, 0, time.UTC).UnixMilli() }

func base(id string, sec int, text string) *archivev1.ArchivedMessage {
	return &archivev1.ArchivedMessage{WaId: id, TsMs: ms(sec), SenderJid: alice, Kind: archivev1.Kind_KIND_TEXT, Text: text}
}

func mod(id string, sec int, kind archivev1.Kind, target, sender, text string) *archivev1.ArchivedMessage {
	return &archivev1.ArchivedMessage{
		WaId: id, TsMs: ms(sec), SenderJid: sender, FromMe: sender == "me",
		Kind: kind, TargetWaId: target, Text: text,
	}
}

func reaction(id string, sec int, target, sender, emoji string) *archivev1.ArchivedMessage {
	return mod(id, sec, archivev1.Kind_KIND_REACTION, target, sender, emoji)
}

func index(mods ...*archivev1.ArchivedMessage) *Index {
	ix := NewIndex()
	for _, m := range mods {
		ix.Add(m)
	}
	return ix
}

func TestIsModifier(t *testing.T) {
	tests := []struct {
		name string
		m    *archivev1.ArchivedMessage
		want bool
	}{
		{"text", base("1", 1, "x"), false},
		{"edit", mod("2", 2, archivev1.Kind_KIND_EDIT, "1", alice, "y"), true},
		{"reaction", reaction("2", 2, "1", bob, "👍"), true},
		{"revoke", mod("2", 2, archivev1.Kind_KIND_REVOKE, "1", alice, ""), true},
		{"history stub revoke targets itself", mod("1", 2, archivev1.Kind_KIND_REVOKE, "1", alice, ""), false},
		{"poll vote", mod("2", 2, archivev1.Kind_KIND_POLL, "1", bob, ""), true},
		{"poll", &archivev1.ArchivedMessage{WaId: "1", Kind: archivev1.Kind_KIND_POLL, Text: "q"}, false},
		{"edit without target", mod("2", 2, archivev1.Kind_KIND_EDIT, "", alice, "y"), false},
	}
	for _, tt := range tests {
		if got := IsModifier(tt.m); got != tt.want {
			t.Errorf("%s: IsModifier = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestApplyEdits(t *testing.T) {
	m := base("1", 1, "first")
	tests := []struct {
		name        string
		mods        []*archivev1.ArchivedMessage
		text        string
		edited      bool
		history     []string
		editedAtSec int
	}{
		{name: "no edit", text: "first"},
		{
			name: "one edit",
			mods: []*archivev1.ArchivedMessage{mod("2", 5, archivev1.Kind_KIND_EDIT, "1", alice, "second")},
			text: "second", edited: true, history: []string{"first"}, editedAtSec: 5,
		},
		{
			name: "edit chain",
			mods: []*archivev1.ArchivedMessage{
				mod("2", 5, archivev1.Kind_KIND_EDIT, "1", alice, "second"),
				mod("3", 9, archivev1.Kind_KIND_EDIT, "1", alice, "third"),
			},
			text: "third", edited: true, history: []string{"first", "second"}, editedAtSec: 9,
		},
		{
			name: "edit of another author is ignored",
			mods: []*archivev1.ArchivedMessage{mod("2", 5, archivev1.Kind_KIND_EDIT, "1", "me", "hacked")},
			text: "first",
		},
		{
			name: "edit of another message is ignored",
			mods: []*archivev1.ArchivedMessage{mod("2", 5, archivev1.Kind_KIND_EDIT, "other", alice, "x")},
			text: "first",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := index(tt.mods...).Apply(m)
			if got.Text != tt.text || got.Edited != tt.edited {
				t.Fatalf("text=%q edited=%v, want %q %v", got.Text, got.Edited, tt.text, tt.edited)
			}
			if len(got.EditHistory) != len(tt.history) {
				t.Fatalf("history = %v, want %v", got.EditHistory, tt.history)
			}
			for i, h := range tt.history {
				if got.EditHistory[i].Text != h {
					t.Errorf("history[%d] = %q, want %q", i, got.EditHistory[i].Text, h)
				}
			}
			if tt.edited && !got.EditedAt.Equal(time.UnixMilli(ms(tt.editedAtSec))) {
				t.Errorf("edited at %v", got.EditedAt)
			}
			if tt.edited && !got.EditHistory[0].Ts.Equal(time.UnixMilli(m.GetTsMs())) {
				t.Errorf("the original version has the time of the message, got %v", got.EditHistory[0].Ts)
			}
		})
	}
}

func TestApplyRevoke(t *testing.T) {
	m := base("1", 1, "secret")
	// Revoke of an edited message: the last text stays, the message is deleted.
	got := index(
		mod("2", 3, archivev1.Kind_KIND_EDIT, "1", alice, "secret v2"),
		mod("3", 6, archivev1.Kind_KIND_REVOKE, "1", alice, ""),
		mod("4", 8, archivev1.Kind_KIND_REVOKE, "1", bob, ""),
	).Apply(m)
	if !got.Deleted || !got.Edited || got.Text != "secret v2" {
		t.Fatalf("got %+v", got)
	}
	if !got.DeletedAt.Equal(time.UnixMilli(ms(6))) {
		t.Errorf("deleted at %v, want the first revoke", got.DeletedAt)
	}

	// A stub from history has no content but is shown as deleted.
	stub := &archivev1.ArchivedMessage{WaId: "9", TsMs: ms(1), Kind: archivev1.Kind_KIND_REVOKE, TargetWaId: "9"}
	if got := NewIndex().Apply(stub); !got.Deleted {
		t.Error("stub is not deleted")
	}
}

func reactionMap(mg *Merged) map[string][]string {
	out := map[string][]string{}
	for _, r := range mg.Reactions {
		for _, s := range r.Senders {
			j := s.JID
			if s.FromMe {
				j = "me"
			}
			out[r.Emoji] = append(out[r.Emoji], j)
		}
	}
	return out
}

func TestApplyReactions(t *testing.T) {
	m := base("1", 1, "x")
	tests := []struct {
		name string
		mods []*archivev1.ArchivedMessage
		want map[string][]string
	}{
		{"none", nil, map[string][]string{}},
		{"add", []*archivev1.ArchivedMessage{reaction("2", 2, "1", bob, "👍")}, map[string][]string{"👍": {bob}}},
		{
			"two people one emoji",
			[]*archivev1.ArchivedMessage{reaction("2", 2, "1", bob, "👍"), reaction("3", 3, "1", "me", "👍")},
			map[string][]string{"👍": {bob, "me"}},
		},
		{
			"change keeps only the latest",
			[]*archivev1.ArchivedMessage{reaction("2", 2, "1", bob, "👍"), reaction("3", 3, "1", bob, "❤️")},
			map[string][]string{"❤️": {bob}},
		},
		{
			"empty text removes",
			[]*archivev1.ArchivedMessage{reaction("2", 2, "1", bob, "👍"), reaction("3", 3, "1", bob, "")},
			map[string][]string{},
		},
		{
			"remove then add again",
			[]*archivev1.ArchivedMessage{reaction("2", 2, "1", bob, "👍"), reaction("3", 3, "1", bob, ""), reaction("4", 4, "1", bob, "😂")},
			map[string][]string{"😂": {bob}},
		},
		{
			"removal of one person does not touch the other",
			[]*archivev1.ArchivedMessage{reaction("2", 2, "1", bob, "👍"), reaction("3", 3, "1", "me", "👍"), reaction("4", 4, "1", bob, "")},
			map[string][]string{"👍": {"me"}},
		},
		{
			"reaction to another message",
			[]*archivev1.ArchivedMessage{reaction("2", 2, "other", bob, "👍")},
			map[string][]string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := reactionMap(index(tt.mods...).Apply(m))
			if len(got) != len(tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
			for e, senders := range tt.want {
				if len(got[e]) != len(senders) {
					t.Fatalf("got %v, want %v", got, tt.want)
				}
				for i := range senders {
					if got[e][i] != senders[i] {
						t.Fatalf("got %v, want %v", got, tt.want)
					}
				}
			}
		})
	}
}

func TestReactionOrder(t *testing.T) {
	got := index(
		reaction("2", 2, "1", bob, "😂"),
		reaction("3", 3, "1", alice, "👍"),
		reaction("4", 4, "1", "me", "👍"),
	).Apply(base("1", 1, "x"))
	if len(got.Reactions) != 2 || got.Reactions[0].Emoji != "👍" {
		t.Errorf("the most used emoji must be first: %+v", got.Reactions)
	}
}

func TestEncryptedReactionIsIgnored(t *testing.T) {
	enc, err := proto.Marshal(&waE2E.Message{EncReactionMessage: &waE2E.EncReactionMessage{}})
	if err != nil {
		t.Fatal(err)
	}
	r := reaction("2", 2, "1", bob, "")
	r.E2EMessage = enc
	ix := index(reaction("3", 1, "1", bob, "👍"), r)
	if got := ix.Apply(base("1", 1, "x")); len(got.Reactions) != 1 {
		t.Errorf("an encrypted reaction must not remove the reaction: %+v", got.Reactions)
	}
}

func TestApplyReply(t *testing.T) {
	e2e, err := proto.Marshal(&waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String("yes"),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID:      proto.String("QUOTED1"),
			Participant:   proto.String(bob),
			QuotedMessage: &waE2E.Message{Conversation: proto.String("are you coming?")},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	m := base("1", 1, "yes")
	m.E2EMessage = e2e
	got := NewIndex().Apply(m)
	if got.Reply == nil || got.Reply.WaID != "QUOTED1" || got.Reply.SenderJID != bob ||
		got.Reply.Text != "are you coming?" || got.Reply.Kind != archivev1.Kind_KIND_TEXT {
		t.Fatalf("reply = %+v", got.Reply)
	}

	// An image that replies has its context info in the image message.
	e2e, _ = proto.Marshal(&waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		ContextInfo: &waE2E.ContextInfo{StanzaID: proto.String("Q2")},
	}})
	m2 := base("2", 2, "")
	m2.E2EMessage = e2e
	if got := NewIndex().Apply(m2); got.Reply == nil || got.Reply.WaID != "Q2" {
		t.Errorf("image reply = %+v", got.Reply)
	}

	// A forwarded message has a context info without a quoted ID.
	e2e, _ = proto.Marshal(&waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String("fwd"), ContextInfo: &waE2E.ContextInfo{IsForwarded: proto.Bool(true)},
	}})
	m3 := base("3", 3, "fwd")
	m3.E2EMessage = e2e
	if got := NewIndex().Apply(m3); got.Reply != nil {
		t.Errorf("forwarded message is not a reply: %+v", got.Reply)
	}
}

func TestApplyPoll(t *testing.T) {
	e2e, err := proto.Marshal(&waE2E.Message{PollCreationMessage: &waE2E.PollCreationMessage{
		Name:    proto.String("Lunch?"),
		Options: []*waE2E.PollCreationMessage_Option{{OptionName: proto.String("Pizza")}, {OptionName: proto.String("Sushi")}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	m := base("1", 1, "Lunch?")
	m.Kind = archivev1.Kind_KIND_POLL
	m.E2EMessage = e2e
	got := index(
		mod("2", 2, archivev1.Kind_KIND_POLL, "1", bob, ""),
		mod("3", 3, archivev1.Kind_KIND_POLL, "1", bob, ""), // the same voter again
		mod("4", 4, archivev1.Kind_KIND_POLL, "1", "me", ""),
	).Apply(m)
	if got.Poll == nil || got.Poll.Voters != 2 || len(got.Poll.Options) != 2 || got.Poll.Options[1] != "Sushi" {
		t.Fatalf("poll = %+v", got.Poll)
	}
}

func TestApplyDocumentAndLocation(t *testing.T) {
	e2e, _ := proto.Marshal(&waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{FileName: proto.String("report.pdf")}})
	m := base("1", 1, "")
	m.Kind = archivev1.Kind_KIND_DOCUMENT
	m.E2EMessage = e2e
	if got := NewIndex().Apply(m); got.FileName != "report.pdf" {
		t.Errorf("file name = %q", got.FileName)
	}
	e2e, _ = proto.Marshal(&waE2E.Message{LocationMessage: &waE2E.LocationMessage{
		DegreesLatitude: proto.Float64(44.8), DegreesLongitude: proto.Float64(20.4), Name: proto.String("Cafe"),
	}})
	m2 := base("2", 2, "Cafe")
	m2.Kind = archivev1.Kind_KIND_LOCATION
	m2.E2EMessage = e2e
	got := NewIndex().Apply(m2)
	if got.Location == nil || got.Location.Lat != 44.8 || got.Location.Name != "Cafe" {
		t.Errorf("location = %+v", got.Location)
	}
}

func TestMediaPath(t *testing.T) {
	sha := "ab" + "cdef0123456789"
	tests := map[string]string{
		"image/jpeg":                  "media/ab/" + sha + ".jpg",
		"audio/ogg; codecs=opus":      "media/ab/" + sha + ".ogg",
		"application/octet-stream":    "media/ab/" + sha + ".bin",
		"":                            "media/ab/" + sha + ".bin",
		"application/pdf":             "media/ab/" + sha + ".pdf",
		"video/mp4":                   "media/ab/" + sha + ".mp4",
		"application/x-unknown-thing": "media/ab/" + sha + ".bin",
	}
	for mt, want := range tests {
		if got := MediaPath(sha, mt); got != want {
			t.Errorf("MediaPath(%q) = %q, want %q", mt, got, want)
		}
	}
}

func TestChatSlug(t *testing.T) {
	tests := []struct {
		c    Chat
		want string
	}{
		{Chat{ID: 12, Name: "Family Group!"}, "family-group-12"},
		{Chat{ID: 3, Name: ""}, "chat-3"},
		{Chat{ID: 4, Name: "../../etc/passwd"}, "etc-passwd-4"},
		{Chat{ID: 5, Name: "Дружина 🎉"}, "дружина-5"},
	}
	for _, tt := range tests {
		if got := chatSlug(tt.c); got != tt.want {
			t.Errorf("chatSlug(%q) = %q, want %q", tt.c.Name, got, tt.want)
		}
	}
}

func TestPhoneOf(t *testing.T) {
	tests := map[string]string{
		"381601111111@s.whatsapp.net":    "+381601111111",
		"381601111111:12@s.whatsapp.net": "+381601111111",
		"1234@lid":                       "Unknown (1234)",
		"":                               "Unknown",
	}
	for in, want := range tests {
		if got := PhoneOf(in); got != want {
			t.Errorf("PhoneOf(%q) = %q, want %q", in, got, want)
		}
	}
}
