//go:build e2e

package e2e

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// fixtureBase is the time of the first message. All times are fixed, so the
// fixture is the same in every run.
var fixtureBase = time.Date(2025, 3, 1, 9, 0, 0, 0, time.UTC)

// Media is a file of the fixture. The unexported fields hold the content that
// the fake serves.
type Media struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Mime       string `json:"mime"`
	FileName   string `json:"file_name,omitempty"`
	DirectPath string `json:"direct_path"`
	Size       int    `json:"size"`
	SHA256     string `json:"sha256"`

	data    []byte
	key     []byte
	sha     []byte
	encSHA  []byte
	seconds uint32
}

// Message is one message of the fixture, in the form the tests use.
type Message struct {
	ID       string `json:"id"`
	Chat     string `json:"chat"`
	FromMe   bool   `json:"from_me"`
	Sender   string `json:"sender"`
	PushName string `json:"push_name,omitempty"`
	// Kind is text, image, video, voice, document, sticker, reaction, edit or revoke.
	Kind string    `json:"kind"`
	Time time.Time `json:"time"`
	Text string    `json:"text,omitempty"`
	// Target is the message that a reaction, edit or revoke changes.
	Target string `json:"target,omitempty"`
	// ReplyTo is the message that this message quotes.
	ReplyTo string `json:"reply_to,omitempty"`
	Media   *Media `json:"media,omitempty"`

	web *waWeb.WebMessageInfo
}

// Chat is one conversation of the fixture.
type Chat struct {
	JID      string    `json:"jid"`
	Name     string    `json:"name"`
	Group    bool      `json:"group"`
	Messages []Message `json:"messages"`
	// Chunk is the history sync chunk that carries the chat (0 or 1).
	Chunk int `json:"chunk"`

	prefix string
}

// Person is a sender in the fixture.
type Person struct {
	JID  string `json:"jid"`
	Name string `json:"name"`
}

// Fixture is the data that the fake delivers as history.
type Fixture struct {
	Chats  []Chat   `json:"chats"`
	People []Person `json:"people"`

	media map[string]*Media // by direct path
}

const (
	aliceJID = "15550002222@s.whatsapp.net"
	bobJID   = "15550003333@s.whatsapp.net"
	carolJID = "15550004444@s.whatsapp.net"
	daveJID  = "15550005555@s.whatsapp.net"
	groupJID = "120363025550000001@g.us"
)

// pngFile makes a small PNG that the browser can render.
func pngFile(c color.RGBA) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 96, 64))
	for y := range 64 {
		for x := range 96 {
			img.Set(x, y, color.RGBA{R: c.R, G: c.G, B: c.B ^ uint8(x), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err) //nolint:forbidigo // cannot fail for an in-memory image
	}
	return buf.Bytes()
}

// filler makes n repeatable bytes.
func filler(seed string, n int) []byte {
	out := make([]byte, 0, n+sha256.Size)
	h := sha256.Sum256([]byte(seed))
	for len(out) < n {
		out = append(out, h[:]...)
		h = sha256.Sum256(h[:])
	}
	return out[:n]
}

// builder adds the messages of one chat.
type builder struct {
	fx   *Fixture
	chat *Chat
}

// add appends a message at the given minute and returns it. The pointer is
// valid until the next add.
func (b *builder) add(kind string, minute int, fromMe bool, sender, push string) *Message {
	m := Message{
		ID:       fmt.Sprintf("E2E-%s-%03d", b.chat.prefix, len(b.chat.Messages)+1),
		Chat:     b.chat.JID,
		FromMe:   fromMe,
		Sender:   sender,
		PushName: push,
		Kind:     kind,
		Time:     fixtureBase.Add(time.Duration(minute) * time.Minute),
	}
	b.chat.Messages = append(b.chat.Messages, m)
	return &b.chat.Messages[len(b.chat.Messages)-1]
}

// text adds a text message from a person (or from the owner if sender is empty).
func (b *builder) text(minute int, sender, push, text string) *Message {
	m := b.add("text", minute, sender == "", sender, push)
	m.Text = text
	return m
}

func (b *builder) key(m *Message) *waCommon.MessageKey {
	k := &waCommon.MessageKey{RemoteJID: proto.String(m.Chat), FromMe: proto.Bool(m.FromMe), ID: proto.String(m.ID)}
	if b.chat.Group && !m.FromMe {
		k.Participant = proto.String(m.Sender)
	}
	return k
}

func (b *builder) attach(m *Message, name, mime, fileName string, data []byte, seconds uint32) {
	sha := sha256.Sum256(data)
	enc := sha256.Sum256(append([]byte("enc:"), data...))
	key := sha256.Sum256([]byte("key:" + name))
	md := &Media{
		Name: name, Kind: m.Kind, Mime: mime, FileName: fileName,
		DirectPath: "/v/t62.e2e/" + name,
		Size:       len(data), SHA256: hex.EncodeToString(sha[:]),
		data: data, key: key[:], sha: sha[:], encSHA: enc[:], seconds: seconds,
	}
	b.fx.media[md.DirectPath] = md
	m.Media = md
}

func (b *builder) lookup(id string) *Message {
	for i := range b.chat.Messages {
		if b.chat.Messages[i].ID == id {
			return &b.chat.Messages[i]
		}
	}
	return nil
}

// finish builds the waWeb message of every fixture message of the chat.
func (b *builder) finish() {
	for i := range b.chat.Messages {
		m := &b.chat.Messages[i]
		w := &waWeb.WebMessageInfo{
			Key:              b.key(m),
			MessageTimestamp: proto.Uint64(uint64(m.Time.Unix())),
			Message:          b.content(m),
		}
		if !m.FromMe && m.PushName != "" {
			w.PushName = proto.String(m.PushName)
		}
		m.web = w
	}
}

func fileFields(md *Media) (sha, enc, key []byte, length *uint64, path *string) {
	return md.sha, md.encSHA, md.key, proto.Uint64(uint64(md.Size)), proto.String(md.DirectPath)
}

func (b *builder) content(m *Message) *waE2E.Message {
	switch m.Kind {
	case "text":
		if m.ReplyTo != "" {
			q := b.lookup(m.ReplyTo)
			ci := &waE2E.ContextInfo{
				StanzaID:      proto.String(q.ID),
				Participant:   proto.String(q.Sender),
				QuotedMessage: &waE2E.Message{Conversation: proto.String(q.Text)},
			}
			return &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String(m.Text), ContextInfo: ci}}
		}
		return &waE2E.Message{Conversation: proto.String(m.Text)}
	case "reaction":
		return &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
			Key: b.key(b.lookup(m.Target)), Text: proto.String(m.Text), SenderTimestampMS: proto.Int64(m.Time.UnixMilli()),
		}}
	case "edit":
		return &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
			Type: waE2E.ProtocolMessage_MESSAGE_EDIT.Enum(), Key: b.key(b.lookup(m.Target)),
			EditedMessage: &waE2E.Message{Conversation: proto.String(m.Text)},
			TimestampMS:   proto.Int64(m.Time.UnixMilli()),
		}}
	case "revoke":
		return &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
			Type: waE2E.ProtocolMessage_REVOKE.Enum(), Key: b.key(b.lookup(m.Target)),
		}}
	}
	return mediaContent(m)
}

// mediaContent builds the content of a message with a file.
func mediaContent(m *Message) *waE2E.Message {
	switch m.Kind {
	case "image":
		sha, enc, key, n, path := fileFields(m.Media)
		return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
			Mimetype: proto.String(m.Media.Mime), Caption: proto.String(m.Text),
			FileSHA256: sha, FileEncSHA256: enc, MediaKey: key, FileLength: n, DirectPath: path,
			Width: proto.Uint32(96), Height: proto.Uint32(64),
		}}
	case "video":
		sha, enc, key, n, path := fileFields(m.Media)
		return &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
			Mimetype: proto.String(m.Media.Mime), Caption: proto.String(m.Text),
			FileSHA256: sha, FileEncSHA256: enc, MediaKey: key, FileLength: n, DirectPath: path,
			Seconds: proto.Uint32(m.Media.seconds),
		}}
	case "voice":
		sha, enc, key, n, path := fileFields(m.Media)
		return &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
			Mimetype: proto.String(m.Media.Mime), PTT: proto.Bool(true),
			FileSHA256: sha, FileEncSHA256: enc, MediaKey: key, FileLength: n, DirectPath: path,
			Seconds: proto.Uint32(m.Media.seconds),
		}}
	case "document":
		sha, enc, key, n, path := fileFields(m.Media)
		return &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
			Mimetype: proto.String(m.Media.Mime), Caption: proto.String(m.Text), FileName: proto.String(m.Media.FileName),
			FileSHA256: sha, FileEncSHA256: enc, MediaKey: key, FileLength: n, DirectPath: path,
		}}
	case "sticker":
		sha, enc, key, n, path := fileFields(m.Media)
		return &waE2E.Message{StickerMessage: &waE2E.StickerMessage{
			Mimetype:   proto.String(m.Media.Mime),
			FileSHA256: sha, FileEncSHA256: enc, MediaKey: key, FileLength: n, DirectPath: path,
		}}
	}
	panic("e2e: unknown fixture kind " + m.Kind) //nolint:forbidigo // programming error in the fixture
}

// NewFixture builds the fixture. It is the same in every call.
//
// Chats: "Alice Example" (direct: text, reply, image, edit, delete, reaction,
// voice note, document, video, sticker), "Project Group" (group with two
// senders and one photo) and "Dave Retry" (one photo, used to test failing
// downloads).
func NewFixture() *Fixture {
	fx := &Fixture{media: make(map[string]*Media)}
	fx.People = []Person{
		{JID: aliceJID, Name: "Alice Example"},
		{JID: bobJID, Name: "Bob Builder"},
		{JID: carolJID, Name: "Carol Singer"},
		{JID: daveJID, Name: "Dave Retry"},
	}
	const alice, bob, carol, dave = "Alice Example", "Bob Builder", "Carol Singer", "Dave Retry"

	ac := Chat{JID: aliceJID, Name: alice, Chunk: 0, prefix: "ALICE"}
	b := &builder{fx: fx, chat: &ac}
	b.text(0, aliceJID, alice, "Hello from Alice")
	b.text(1, "", "", "Hi Alice, how are you?")
	b.text(2, aliceJID, alice, "Doing great, thanks!")
	b.text(3, "", "", "Glad to hear that").ReplyTo = "E2E-ALICE-003"
	m := b.add("image", 4, false, aliceJID, alice)
	m.Text = "Sunset at the lake"
	b.attach(m, "alice-sunset.png", "image/png", "", pngFile(color.RGBA{R: 230, G: 120, B: 40}), 0)
	b.text(5, aliceJID, alice, "Draft with a typo")
	m = b.add("edit", 6, false, aliceJID, alice)
	m.Text, m.Target = "Draft without a typo", "E2E-ALICE-006"
	b.text(7, aliceJID, alice, "Please delete this")
	b.add("revoke", 8, false, aliceJID, alice).Target = "E2E-ALICE-008"
	m = b.add("reaction", 9, false, aliceJID, alice)
	m.Text, m.Target = "👍", "E2E-ALICE-002"
	m = b.add("voice", 10, false, aliceJID, alice)
	b.attach(m, "alice-voice.ogg", "audio/ogg; codecs=opus", "", append([]byte("OggS"), filler("voice", 2400)...), 3)
	m = b.add("document", 11, false, aliceJID, alice)
	m.Text = "Meeting notes"
	b.attach(m, "alice-notes.pdf", "application/pdf", "notes.pdf", append([]byte("%PDF-1.4\n"), filler("pdf", 3000)...), 0)
	m = b.add("video", 12, false, aliceJID, alice)
	m.Text = "Short clip"
	b.attach(m, "alice-clip.mp4", "video/mp4", "", append([]byte("\x00\x00\x00\x18ftypmp42"), filler("video", 5000)...), 4)
	m = b.add("sticker", 13, true, "", "")
	b.attach(m, "alice-sticker.webp", "image/webp", "", append([]byte("RIFF\x10\x00\x00\x00WEBP"), filler("sticker", 800)...), 0)
	b.finish()
	fx.Chats = append(fx.Chats, ac)

	gc := Chat{JID: groupJID, Name: "Project Group", Group: true, Chunk: 1, prefix: "GROUP"}
	b = &builder{fx: fx, chat: &gc}
	b.text(60, bobJID, bob, "Welcome to the project group")
	b.text(61, carolJID, carol, "Thanks Bob!")
	m = b.add("image", 62, false, bobJID, bob)
	m.Text = "Whiteboard photo"
	b.attach(m, "group-whiteboard.png", "image/png", "", pngFile(color.RGBA{R: 40, G: 160, B: 90}), 0)
	b.text(63, "", "", "I will check it tomorrow")
	b.finish()
	fx.Chats = append(fx.Chats, gc)

	dc := Chat{JID: daveJID, Name: dave, Chunk: 1, prefix: "DAVE"}
	b = &builder{fx: fx, chat: &dc}
	b.text(120, daveJID, dave, "This photo is old")
	m = b.add("image", 121, false, daveJID, dave)
	m.Text = "Expired photo"
	b.attach(m, "dave-expired.png", "image/png", "", pngFile(color.RGBA{R: 60, G: 90, B: 220}), 0)
	b.text(122, daveJID, dave, "Can you still see it?")
	b.finish()
	fx.Chats = append(fx.Chats, dc)
	return fx
}

// chat finds a chat by JID.
func (fx *Fixture) chat(jid string) *Chat {
	for i := range fx.Chats {
		if fx.Chats[i].JID == jid {
			return &fx.Chats[i]
		}
	}
	return nil
}

// message finds a message by chat and ID.
func (fx *Fixture) message(chat, id string) *Message {
	c := fx.chat(chat)
	if c == nil {
		return nil
	}
	for i := range c.Messages {
		if c.Messages[i].ID == id {
			return &c.Messages[i]
		}
	}
	return nil
}

// mediaAt finds a file by direct path. A query string ("?retry=1") is ignored.
func (fx *Fixture) mediaAt(directPath string) *Media {
	base, _, _ := strings.Cut(directPath, "?")
	return fx.media[base]
}

// historyChunk builds one history sync chunk. Progress is the value that the
// phone reports after this chunk.
func (fx *Fixture) historyChunk(chunk int, progress uint32) *waHistorySync.HistorySync {
	h := &waHistorySync.HistorySync{
		SyncType:   waHistorySync.HistorySync_INITIAL_BOOTSTRAP.Enum(),
		ChunkOrder: proto.Uint32(uint32(chunk)),
		Progress:   proto.Uint32(progress),
	}
	for _, p := range fx.People {
		h.Pushnames = append(h.Pushnames, &waHistorySync.Pushname{ID: proto.String(p.JID), Pushname: proto.String(p.Name)})
	}
	for _, c := range fx.Chats {
		if c.Chunk != chunk {
			continue
		}
		conv := &waHistorySync.Conversation{ID: proto.String(c.JID), Name: proto.String(c.Name)}
		for _, m := range c.Messages {
			conv.Messages = append(conv.Messages, &waHistorySync.HistorySyncMsg{Message: proto.Clone(m.web).(*waWeb.WebMessageInfo)})
		}
		h.Conversations = append(h.Conversations, conv)
	}
	return h
}

// groupInfos is the answer of GetJoinedGroups.
func (fx *Fixture) groupInfos() []*types.GroupInfo {
	var out []*types.GroupInfo
	for _, c := range fx.Chats {
		if !c.Group {
			continue
		}
		jid, err := types.ParseJID(c.JID)
		if err != nil {
			continue
		}
		info := &types.GroupInfo{JID: jid, GroupName: types.GroupName{Name: c.Name}}
		for _, p := range fx.People[:3] {
			if pj, err := types.ParseJID(p.JID); err == nil {
				info.Participants = append(info.Participants, types.GroupParticipant{JID: pj})
			}
		}
		out = append(out, info)
	}
	return out
}
