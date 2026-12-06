package ingest

import (
	"fmt"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
)

// MediaRef describes a media file of a message. It has all fields that the
// media worker needs to download the file later.
type MediaRef struct {
	// Kind is the kind of the message that carries the file.
	Kind          archivev1.Kind
	Mimetype      string
	FileLength    int64
	FileSHA256    []byte
	FileEncSHA256 []byte
	MediaKey      []byte
	DirectPath    string
	// FileName is set for documents.
	FileName string
}

// NormalizedMessage is a message in the form that wabkp stores.
type NormalizedMessage struct {
	// WAID is the WhatsApp message ID. For history it is the ID in the key.
	WAID      string
	Timestamp time.Time
	// SenderJID is the sender without the device part. The phone JID is
	// preferred if the event has both forms. SenderAltJID is the other form, or empty.
	SenderJID    string
	SenderAltJID string
	// PushName is the display name that the sender set.
	PushName string
	FromMe   bool
	Kind     archivev1.Kind
	// TargetWAID is the changed message for REACTION, EDIT and REVOKE. For a
	// poll vote (kind POLL) it is the poll. For a revoke stub of history it is
	// the message itself.
	TargetWAID string
	// Text is the body or the caption.
	Text string
	// Media has at most one file.
	Media []MediaRef
	// WebMessageInfo is the raw waWeb.WebMessageInfo of a history message.
	WebMessageInfo []byte
	// E2EMessage is the raw waE2E.Message of a live message.
	E2EMessage []byte
	// Silent is true for protocol messages that are not shown to a user, for
	// example history sync notices. They are not stored.
	Silent bool
}

// Archived converts the message to the proto record of the archive.
func (m NormalizedMessage) Archived() *archivev1.ArchivedMessage {
	out := &archivev1.ArchivedMessage{
		WaId:           m.WAID,
		TsMs:           m.Timestamp.UnixMilli(),
		SenderJid:      m.SenderJID,
		FromMe:         m.FromMe,
		Kind:           m.Kind,
		TargetWaId:     m.TargetWAID,
		Text:           m.Text,
		WebMessageInfo: m.WebMessageInfo,
		E2EMessage:     m.E2EMessage,
	}
	if len(m.Media) > 0 {
		out.MediaSha256 = fmt.Sprintf("%x", m.Media[0].FileSHA256)
	}
	return out
}

// Normalize converts a whatsmeow message event to the stored form. It works
// for live events and for history messages parsed with ParseWebMessage. It
// does not change anything in evt.
//
// It reads evt.RawMessage (the message as it was sent) and unwraps it
// itself, so the result is the same for live and history events. For a
// history message that is an edit, ParseWebMessage replaces the ID and the
// content. Normalize ignores that and reports the edit as it was sent.
func Normalize(evt *events.Message) (NormalizedMessage, []MediaRef) {
	nm := NormalizedMessage{
		WAID:      evt.Info.ID,
		Timestamp: evt.Info.Timestamp,
		FromMe:    evt.Info.IsFromMe,
		PushName:  evt.Info.PushName,
	}
	nm.SenderJID, nm.SenderAltJID = senderForms(evt.Info.Sender, evt.Info.SenderAlt)

	root := evt.RawMessage
	if root == nil {
		root = evt.Message
	}
	web := evt.SourceWebMsg
	if web != nil {
		if id := web.GetKey().GetID(); id != "" {
			nm.WAID = id
		}
		nm.WebMessageInfo = marshal(web)
	} else if root != nil {
		nm.E2EMessage = marshal(root)
	}

	inner, wrap := unwrap(root)
	classify(&nm, inner, wrap, web)
	if nm.Kind != archivev1.Kind_KIND_UNAVAILABLE {
		for i := range nm.Media {
			nm.Media[i].Kind = nm.Kind
		}
	}
	return nm, nm.Media
}

// NormalizeUndecryptable makes a message of kind UNAVAILABLE from an event
// for a message that could not be decrypted (for example view-once media on a
// companion device).
func NormalizeUndecryptable(evt *events.UndecryptableMessage) NormalizedMessage {
	nm := NormalizedMessage{
		WAID:      evt.Info.ID,
		Timestamp: evt.Info.Timestamp,
		FromMe:    evt.Info.IsFromMe,
		PushName:  evt.Info.PushName,
		Kind:      archivev1.Kind_KIND_UNAVAILABLE,
		Text:      string(evt.UnavailableType),
	}
	nm.SenderJID, nm.SenderAltJID = senderForms(evt.Info.Sender, evt.Info.SenderAlt)
	return nm
}

func marshal(m proto.Message) []byte {
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(m)
	if err != nil {
		return nil
	}
	return b
}

// senderForms picks the preferred sender (phone JID) and the alternative.
func senderForms(sender, alt types.JID) (primary, other string) {
	sender, alt = sender.ToNonAD(), alt.ToNonAD()
	if sender.IsEmpty() {
		return "", ""
	}
	if sender.Server == types.HiddenUserServer && alt.Server == types.DefaultUserServer {
		return alt.String(), sender.String()
	}
	if alt.IsEmpty() || alt.Server == sender.Server {
		return sender.String(), ""
	}
	return sender.String(), alt.String()
}

// wrapFlags tell which wrappers were around the message.
type wrapFlags struct {
	viewOnce bool
	edited   bool
}

// unwrap removes the wrapper messages (device sent, ephemeral, view once,
// document with caption and others) and returns the content.
func unwrap(m *waE2E.Message) (*waE2E.Message, wrapFlags) {
	var f wrapFlags
	for range 10 { // wrappers are nested only a few levels
		var next *waE2E.Message
		switch {
		case m.GetDeviceSentMessage().GetMessage() != nil:
			next = m.GetDeviceSentMessage().GetMessage()
		case m.GetBotInvokeMessage().GetMessage() != nil:
			next = m.GetBotInvokeMessage().GetMessage()
		case m.GetEphemeralMessage().GetMessage() != nil:
			next = m.GetEphemeralMessage().GetMessage()
		case m.GetViewOnceMessage().GetMessage() != nil:
			next, f.viewOnce = m.GetViewOnceMessage().GetMessage(), true
		case m.GetViewOnceMessageV2().GetMessage() != nil:
			next, f.viewOnce = m.GetViewOnceMessageV2().GetMessage(), true
		case m.GetViewOnceMessageV2Extension().GetMessage() != nil:
			next, f.viewOnce = m.GetViewOnceMessageV2Extension().GetMessage(), true
		case m.GetSpoilerMessage().GetMessage() != nil:
			next = m.GetSpoilerMessage().GetMessage()
		case m.GetGroupMentionedMessage().GetMessage() != nil:
			next = m.GetGroupMentionedMessage().GetMessage()
		case m.GetAudioStickerMessage().GetMessage() != nil:
			next = m.GetAudioStickerMessage().GetMessage()
		case m.GetLottieStickerMessage().GetMessage() != nil:
			next = m.GetLottieStickerMessage().GetMessage()
		case m.GetDocumentWithCaptionMessage().GetMessage() != nil:
			next = m.GetDocumentWithCaptionMessage().GetMessage()
		case m.GetEditedMessage().GetMessage() != nil:
			next, f.edited = m.GetEditedMessage().GetMessage(), true
		}
		if next == nil {
			return m, f
		}
		m = next
	}
	return m, f
}

// hasContent tells if the message has any field besides the context info and
// the sender key.
func hasContent(m *waE2E.Message) bool {
	if m == nil {
		return false
	}
	found := false
	m.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		switch fd.Name() {
		case "messageContextInfo", "senderKeyDistributionMessage":
			return true
		}
		found = true
		return false
	})
	return found
}

func classify(nm *NormalizedMessage, m *waE2E.Message, wrap wrapFlags, web *waWeb.WebMessageInfo) {
	if !hasContent(m) {
		classifyEmpty(nm, web)
		return
	}

	switch {
	case m.GetProtocolMessage() != nil:
		classifyProtocol(nm, m.GetProtocolMessage())
		return
	case m.GetReactionMessage() != nil:
		nm.Kind = archivev1.Kind_KIND_REACTION
		nm.TargetWAID = m.GetReactionMessage().GetKey().GetID()
		nm.Text = m.GetReactionMessage().GetText()
		return
	case m.GetEncReactionMessage() != nil:
		nm.Kind = archivev1.Kind_KIND_REACTION
		nm.TargetWAID = m.GetEncReactionMessage().GetTargetMessageKey().GetID()
		return
	case m.GetPollUpdateMessage() != nil:
		nm.Kind = archivev1.Kind_KIND_POLL
		nm.TargetWAID = m.GetPollUpdateMessage().GetPollCreationMessageKey().GetID()
		return
	}

	switch {
	case m.GetImageMessage() != nil || m.GetInstantImageMessage() != nil:
		img := m.GetImageMessage()
		if img == nil {
			img = m.GetInstantImageMessage()
		}
		nm.Kind = archivev1.Kind_KIND_IMAGE
		nm.Text = img.GetCaption()
		nm.addMedia(img.GetMimetype(), img.GetFileLength(), img.GetFileSHA256(), img.GetFileEncSHA256(), img.GetMediaKey(), img.GetDirectPath(), "")
	case m.GetPtvMessage() != nil || m.GetInstantVideoMessage() != nil:
		v := m.GetPtvMessage()
		if v == nil {
			v = m.GetInstantVideoMessage()
		}
		nm.Kind = archivev1.Kind_KIND_PTV
		nm.Text = v.GetCaption()
		nm.addMedia(v.GetMimetype(), v.GetFileLength(), v.GetFileSHA256(), v.GetFileEncSHA256(), v.GetMediaKey(), v.GetDirectPath(), "")
	case m.GetVideoMessage() != nil:
		v := m.GetVideoMessage()
		nm.Kind = archivev1.Kind_KIND_VIDEO // GIFs are videos with GifPlayback
		nm.Text = v.GetCaption()
		nm.addMedia(v.GetMimetype(), v.GetFileLength(), v.GetFileSHA256(), v.GetFileEncSHA256(), v.GetMediaKey(), v.GetDirectPath(), "")
	case m.GetAudioMessage() != nil:
		a := m.GetAudioMessage()
		nm.Kind = archivev1.Kind_KIND_AUDIO
		if a.GetPTT() {
			nm.Kind = archivev1.Kind_KIND_VOICE
		}
		nm.addMedia(a.GetMimetype(), a.GetFileLength(), a.GetFileSHA256(), a.GetFileEncSHA256(), a.GetMediaKey(), a.GetDirectPath(), "")
	case m.GetDocumentMessage() != nil:
		d := m.GetDocumentMessage()
		nm.Kind = archivev1.Kind_KIND_DOCUMENT
		nm.Text = d.GetCaption()
		nm.addMedia(d.GetMimetype(), d.GetFileLength(), d.GetFileSHA256(), d.GetFileEncSHA256(), d.GetMediaKey(), d.GetDirectPath(), d.GetFileName())
	case m.GetStickerMessage() != nil:
		s := m.GetStickerMessage()
		nm.Kind = archivev1.Kind_KIND_STICKER
		nm.addMedia(s.GetMimetype(), s.GetFileLength(), s.GetFileSHA256(), s.GetFileEncSHA256(), s.GetMediaKey(), s.GetDirectPath(), "")
	case m.GetLocationMessage() != nil:
		l := m.GetLocationMessage()
		nm.Kind = archivev1.Kind_KIND_LOCATION
		nm.Text = firstNonEmpty(l.GetName(), l.GetAddress())
	case m.GetLiveLocationMessage() != nil:
		nm.Kind = archivev1.Kind_KIND_LOCATION
		nm.Text = m.GetLiveLocationMessage().GetCaption()
	case m.GetContactMessage() != nil:
		nm.Kind = archivev1.Kind_KIND_CONTACT
		nm.Text = m.GetContactMessage().GetDisplayName()
	case m.GetContactsArrayMessage() != nil:
		nm.Kind = archivev1.Kind_KIND_CONTACT
		nm.Text = m.GetContactsArrayMessage().GetDisplayName()
	case pollCreation(m) != nil:
		nm.Kind = archivev1.Kind_KIND_POLL
		nm.Text = pollCreation(m).GetName()
	case m.Conversation != nil || m.GetExtendedTextMessage() != nil:
		nm.Kind = archivev1.Kind_KIND_TEXT
		nm.Text = m.GetConversation()
		if t := m.GetExtendedTextMessage().GetText(); t != "" {
			nm.Text = t
		}
	default:
		// Buttons, lists, invites, calls and other content without own kind.
		// The raw message keeps everything.
		nm.Kind = archivev1.Kind_KIND_SYSTEM
	}

	if wrap.viewOnce {
		// A companion device must not keep view-once media. The row says that
		// there was a message, and the caption stays.
		nm.Kind = archivev1.Kind_KIND_UNAVAILABLE
		nm.Media = nil
	}
}

func pollCreation(m *waE2E.Message) *waE2E.PollCreationMessage {
	for _, p := range []*waE2E.PollCreationMessage{
		m.GetPollCreationMessage(), m.GetPollCreationMessageV2(), m.GetPollCreationMessageV3(),
		m.GetPollCreationMessageV5(), m.GetPollCreationMessageV6(),
	} {
		if p != nil {
			return p
		}
	}
	return nil
}

func classifyProtocol(nm *NormalizedMessage, p *waE2E.ProtocolMessage) {
	switch p.GetType() {
	case waE2E.ProtocolMessage_REVOKE:
		nm.Kind = archivev1.Kind_KIND_REVOKE
		nm.TargetWAID = p.GetKey().GetID()
	case waE2E.ProtocolMessage_MESSAGE_EDIT:
		nm.Kind = archivev1.Kind_KIND_EDIT
		nm.TargetWAID = p.GetKey().GetID()
		nm.Text = editedText(p.GetEditedMessage())
	case waE2E.ProtocolMessage_EPHEMERAL_SETTING:
		// "Disappearing messages were turned on" is shown in the chat.
		nm.Kind = archivev1.Kind_KIND_SYSTEM
	default:
		nm.Kind = archivev1.Kind_KIND_SYSTEM
		nm.Silent = true
	}
}

// editedText reads the new text of an edit. The edited content can be a
// caption of a media message too.
func editedText(m *waE2E.Message) string {
	inner, _ := unwrap(m)
	var tmp NormalizedMessage
	classify(&tmp, inner, wrapFlags{}, nil)
	return tmp.Text
}

// classifyEmpty handles a message without content. In history these are
// placeholders made from the stub type of the web message.
func classifyEmpty(nm *NormalizedMessage, web *waWeb.WebMessageInfo) {
	stub := web.GetMessageStubType()
	switch stub {
	case waWeb.WebMessageInfo_UNKNOWN:
		nm.Kind = archivev1.Kind_KIND_UNAVAILABLE
	case waWeb.WebMessageInfo_REVOKE:
		// The message was deleted for everyone. The content is gone on the phone.
		nm.Kind = archivev1.Kind_KIND_REVOKE
		nm.TargetWAID = nm.WAID
	case waWeb.WebMessageInfo_CIPHERTEXT, waWeb.WebMessageInfo_FUTUREPROOF:
		nm.Kind = archivev1.Kind_KIND_UNAVAILABLE
		nm.Text = stub.String()
	default:
		nm.Kind = archivev1.Kind_KIND_SYSTEM
		nm.Text = stub.String()
		if params := web.GetMessageStubParameters(); len(params) > 0 {
			nm.Text += ": " + strings.Join(params, ", ")
		}
	}
}

func (nm *NormalizedMessage) addMedia(mimetype string, length uint64, sha, encSHA, key []byte, directPath, fileName string) {
	if len(sha) == 0 {
		return // not a downloadable file
	}
	nm.Media = append(nm.Media, MediaRef{
		Mimetype:      mimetype,
		FileLength:    int64(length),
		FileSHA256:    sha,
		FileEncSHA256: encSHA,
		MediaKey:      key,
		DirectPath:    directPath,
		FileName:      fileName,
	})
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
