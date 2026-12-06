// Package archivetest makes synthetic chat data for archive tests and
// benchmarks. The data imitates real chats: short texts of varied length,
// repeated JIDs, random message IDs and media keys (they do not compress), and
// real waWeb.WebMessageInfo protos in the raw field.
package archivetest

import (
	"encoding/hex"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"google.golang.org/protobuf/proto"

	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
)

// Options configure the fixture.
type Options struct {
	// Messages is the number of messages.
	Messages int
	// Seed makes the data repeatable.
	Seed uint64
	// Thumbnails adds a random inline JPEG thumbnail (3 to 12 KB) to every
	// image, video and sticker message. Real thumbnails are JPEG data and do
	// not compress, so random bytes are a fair stand-in.
	Thumbnails bool
	// Group makes a group chat with 40 senders. Otherwise it is a direct chat.
	Group bool
	// Start is the time of the first message. Default 2024-01-01 UTC.
	Start time.Time
}

var vocab = strings.Fields(`
da ne ok jeste nije sta kako kad gde ko zasto sam si je smo ste su bio bila bilo
mogu moze hocu necu treba imam nemam vidimo cujemo javi javim sutra danas juce veceras
jutros posle pre sada odmah malo mnogo super fino dobro lose haha hahaha lol nema veze
hvala molim izvini oprosti pozdrav cao zdravo vidimo se uskoro stigao stigla stizem krecem
kuci posao kafa rucak vecera pivo film utakmica ekipa grupa sastanak termin dogovor
the and you that was for are with this have from they will would there their what about
which when make like time just know take people into year your good some could them see
other than then now look only come its over think also back after use two how our work
first well way even new want because any these give day most us hello thanks please sorry
tomorrow today tonight yesterday meeting call message photo picture video link send sent
received tell told said asked wait waiting coming going home office lunch dinner coffee
weekend monday tuesday wednesday thursday friday saturday sunday morning evening night
happy birthday congratulations welcome nice great awesome perfect amazing wonderful
problem issue question answer idea plan project report document file check update
mama tata brate sestro deco telefon auto stan kuca grad put avion voz bus taksi
hocemo idemo dolazim dolazis dolazi pozovi pozovem zovi pisi pisem cekam cekaj
`)

var shortTexts = []string{"ok", "da", "ne", "haha", "lol", "aha", "super", "👍", "😂", "hvala", "cao", "ok ok", "važi", "može", "ma da", "jok"}

var emojis = []string{"😂", "😊", "👍", "🙏", "❤️", "😅", "🔥", "😉", "🤣", "😍", "🎉", "😢"}

const (
	pngPrefix = "https://mmg.whatsapp.net"
)

type gen struct {
	rng     *rand.Rand
	opts    Options
	senders []string
	chat    string
	zipf    *rand.Zipf
	now     time.Time
}

// Messages makes the fixture. The messages are in time order.
func Messages(o Options) []*archivev1.ArchivedMessage {
	if o.Messages <= 0 {
		return nil
	}
	if o.Start.IsZero() {
		o.Start = time.Date(2024, 1, 1, 8, 0, 0, 0, time.UTC)
	}
	src := rand.NewPCG(o.Seed, o.Seed^0x9e3779b97f4a7c15)
	g := &gen{rng: rand.New(src), opts: o, now: o.Start}
	g.zipf = rand.NewZipf(rand.New(rand.NewPCG(o.Seed+1, 7)), 1.15, 3, uint64(len(vocab)-1))
	nSenders := 2
	g.chat = fmt.Sprintf("3816%08d@s.whatsapp.net", g.rng.IntN(1e8))
	if o.Group {
		nSenders = 40
		g.chat = fmt.Sprintf("1203630%011d@g.us", g.rng.IntN(1e11))
	}
	for range nSenders {
		g.senders = append(g.senders, fmt.Sprintf("3816%08d@s.whatsapp.net", g.rng.IntN(1e8)))
	}
	out := make([]*archivev1.ArchivedMessage, 0, o.Messages)
	for i := 0; i < o.Messages; i++ {
		out = append(out, g.message(i))
	}
	return out
}

func (g *gen) hex(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(g.rng.Uint32())
	}
	return strings.ToUpper(hex.EncodeToString(b))
}

func (g *gen) bytes(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(g.rng.Uint32())
	}
	return b
}

// text makes a message text with a heavy-tailed length.
func (g *gen) text() string {
	r := g.rng.Float64()
	if r < 0.15 {
		return shortTexts[g.rng.IntN(len(shortTexts))]
	}
	// Word count: log-normal, mean about 9 words, tail up to 120.
	n := int(math.Exp(g.rng.NormFloat64()*0.8 + 1.8))
	n = min(max(n, 1), 120)
	words := make([]string, n)
	for i := range words {
		words[i] = vocab[g.zipf.Uint64()]
	}
	s := strings.Join(words, " ")
	if g.rng.Float64() < 0.5 {
		s = strings.ToUpper(s[:1]) + s[1:]
	}
	switch x := g.rng.Float64(); {
	case x < 0.2:
		s += "."
	case x < 0.3:
		s += "?"
	}
	if g.rng.Float64() < 0.12 {
		s += " " + emojis[g.rng.IntN(len(emojis))]
	}
	if g.rng.Float64() < 0.03 {
		s += " https://www.example.com/" + strings.ToLower(g.hex(6))
	}
	return s
}

func (g *gen) message(i int) *archivev1.ArchivedMessage {
	// Gaps: mostly seconds to minutes, sometimes hours.
	gap := time.Duration(g.rng.ExpFloat64()*300) * time.Second
	if g.rng.Float64() < 0.03 {
		gap += time.Duration(g.rng.IntN(36000)) * time.Second
	}
	g.now = g.now.Add(gap + time.Second)
	sender := g.senders[g.zipfIndex(len(g.senders))]
	fromMe := g.senders[0] == sender
	id := g.messageID(fromMe)

	m := &archivev1.ArchivedMessage{
		WaId:      id,
		TsMs:      g.now.UnixMilli() / 1000 * 1000, // WhatsApp times are in seconds
		SenderJid: sender,
		FromMe:    fromMe,
	}
	key := &waCommon.MessageKey{RemoteJID: proto.String(g.chat), FromMe: proto.Bool(fromMe), ID: proto.String(id)}
	if g.opts.Group && !fromMe {
		key.Participant = proto.String(sender)
	}
	wmi := &waWeb.WebMessageInfo{
		Key:              key,
		MessageTimestamp: proto.Uint64(uint64(g.now.Unix())),
		Status:           waWeb.WebMessageInfo_READ.Enum(),
	}
	if !fromMe {
		wmi.PushName = proto.String(g.pushName(sender))
		if g.opts.Group {
			wmi.Participant = proto.String(sender)
		}
	}

	switch x := g.rng.Float64(); {
	case x < 0.83:
		m.Kind = archivev1.Kind_KIND_TEXT
		m.Text = g.text()
		if g.rng.Float64() < 0.08 {
			wmi.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String(m.Text), ContextInfo: g.quote()}}
		} else {
			wmi.Message = &waE2E.Message{Conversation: proto.String(m.Text)}
		}
	case x < 0.89:
		m.Kind = archivev1.Kind_KIND_IMAGE
		if g.rng.Float64() < 0.3 {
			m.Text = g.text()
		}
		m.MediaSha256, wmi.Message = g.image(m.Text)
	case x < 0.905:
		m.Kind = archivev1.Kind_KIND_VIDEO
		m.MediaSha256, wmi.Message = g.video()
	case x < 0.94:
		m.Kind = archivev1.Kind_KIND_VOICE
		m.MediaSha256, wmi.Message = g.voice()
	case x < 0.955:
		m.Kind = archivev1.Kind_KIND_STICKER
		m.MediaSha256, wmi.Message = g.sticker()
	default:
		m.Kind = archivev1.Kind_KIND_REACTION
		m.TargetWaId = g.messageID(false)
		wmi.Message = &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
			Key:               &waCommon.MessageKey{RemoteJID: proto.String(g.chat), ID: proto.String(m.TargetWaId)},
			Text:              proto.String(emojis[g.rng.IntN(len(emojis))]),
			SenderTimestampMS: proto.Int64(g.now.UnixMilli()),
		}}
	}
	raw, err := proto.Marshal(wmi)
	if err != nil {
		panic(err)
	}
	// Every tenth message is "live": raw waE2E.Message instead of WebMessageInfo.
	if i%10 == 9 && wmi.Message != nil {
		raw, err = proto.Marshal(wmi.Message)
		if err != nil {
			panic(err)
		}
		m.E2EMessage = raw
	} else {
		m.WebMessageInfo = raw
	}
	return m
}

func (g *gen) zipfIndex(n int) int {
	// A few people write most messages.
	u := g.rng.Float64()
	return min(int(float64(n)*u*u), n-1)
}

func (g *gen) messageID(fromMe bool) string {
	switch {
	case fromMe && g.rng.Float64() < 0.7:
		return "3EB0" + g.hex(9)
	case g.rng.Float64() < 0.5:
		return "A" + g.hex(15)
	default:
		return "3A" + g.hex(10)
	}
}

func (g *gen) pushName(jid string) string {
	names := []string{"Marko", "Ana", "Jovana", "Nikola", "Milica", "Stefan", "Ivana", "Luka", "Teodora", "Petar"}
	h := 0
	for _, c := range jid {
		h = h*31 + int(c)
	}
	return names[(h&0x7fffffff)%len(names)] + " " + string(rune('A'+(h>>8)%26)) + "."
}

func (g *gen) quote() *waE2E.ContextInfo {
	if g.rng.Float64() < 0.5 {
		return nil
	}
	return &waE2E.ContextInfo{
		StanzaID:      proto.String(g.messageID(false)),
		Participant:   proto.String(g.senders[g.rng.IntN(len(g.senders))]),
		QuotedMessage: &waE2E.Message{Conversation: proto.String(g.text())},
	}
}

// mediaPaths returns a CDN URL and the direct path for it, as WhatsApp does.
func (g *gen) mediaPaths(typ string) (url, direct string) {
	direct = fmt.Sprintf("/v/t62.%s/%s_n.enc?ccb=11-4&oh=01_Q5Aa%s&oe=%s&_nc_sid=5e03e0",
		typ, g.hex(18), g.hex(28), g.hex(4))
	return pngPrefix + direct + "&mms3=true", direct
}

func (g *gen) thumb() []byte {
	if !g.opts.Thumbnails {
		return nil
	}
	return g.bytes(3000 + g.rng.IntN(9000))
}

func (g *gen) image(caption string) (string, *waE2E.Message) {
	sha := g.bytes(32)
	url, direct := g.mediaPaths("7118-24")
	img := &waE2E.ImageMessage{
		URL:               proto.String(url),
		Mimetype:          proto.String("image/jpeg"),
		FileSHA256:        sha,
		FileLength:        proto.Uint64(uint64(60000 + g.rng.IntN(2000000))),
		Height:            proto.Uint32(1280),
		Width:             proto.Uint32(960),
		MediaKey:          g.bytes(32),
		FileEncSHA256:     g.bytes(32),
		DirectPath:        proto.String(direct),
		MediaKeyTimestamp: proto.Int64(g.now.Unix()),
		JPEGThumbnail:     g.thumb(),
	}
	if caption != "" {
		img.Caption = proto.String(caption)
	}
	return hex.EncodeToString(sha), &waE2E.Message{ImageMessage: img}
}

func (g *gen) video() (string, *waE2E.Message) {
	sha := g.bytes(32)
	url, direct := g.mediaPaths("7161-24")
	return hex.EncodeToString(sha), &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
		URL:               proto.String(url),
		Mimetype:          proto.String("video/mp4"),
		FileSHA256:        sha,
		FileLength:        proto.Uint64(uint64(500000 + g.rng.IntN(20000000))),
		Seconds:           proto.Uint32(uint32(3 + g.rng.IntN(120))),
		MediaKey:          g.bytes(32),
		FileEncSHA256:     g.bytes(32),
		DirectPath:        proto.String(direct),
		MediaKeyTimestamp: proto.Int64(g.now.Unix()),
		JPEGThumbnail:     g.thumb(),
	}}
}

func (g *gen) voice() (string, *waE2E.Message) {
	sha := g.bytes(32)
	url, direct := g.mediaPaths("7117-24")
	return hex.EncodeToString(sha), &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
		URL:               proto.String(url),
		Mimetype:          proto.String("audio/ogg; codecs=opus"),
		FileSHA256:        sha,
		FileLength:        proto.Uint64(uint64(5000 + g.rng.IntN(300000))),
		Seconds:           proto.Uint32(uint32(1 + g.rng.IntN(90))),
		PTT:               proto.Bool(true),
		MediaKey:          g.bytes(32),
		FileEncSHA256:     g.bytes(32),
		DirectPath:        proto.String(direct),
		MediaKeyTimestamp: proto.Int64(g.now.Unix()),
		Waveform:          g.bytes(64),
	}}
}

func (g *gen) sticker() (string, *waE2E.Message) {
	sha := g.bytes(32)
	url, direct := g.mediaPaths("15575-24")
	return hex.EncodeToString(sha), &waE2E.Message{StickerMessage: &waE2E.StickerMessage{
		URL:               proto.String(url),
		Mimetype:          proto.String("image/webp"),
		FileSHA256:        sha,
		FileLength:        proto.Uint64(uint64(8000 + g.rng.IntN(60000))),
		MediaKey:          g.bytes(32),
		FileEncSHA256:     g.bytes(32),
		DirectPath:        proto.String(direct),
		MediaKeyTimestamp: proto.Int64(g.now.Unix()),
		PngThumbnail:      g.thumb(),
	}}
}

// Records serializes messages (one serialized ArchivedMessage each).
func Records(msgs []*archivev1.ArchivedMessage) [][]byte {
	out := make([][]byte, len(msgs))
	for i, m := range msgs {
		b, err := proto.Marshal(m)
		if err != nil {
			panic(err)
		}
		out[i] = b
	}
	return out
}
