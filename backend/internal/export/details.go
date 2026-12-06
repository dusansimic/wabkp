package export

import (
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/reflect/protoreflect"

	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
	"github.com/dusansimic/wabkp/backend/internal/ingest"
)

// maxQuoteRunes is the length of the preview of a quoted text.
const maxQuoteRunes = 200

// readDetails fills the fields of a merged message that come from the raw
// message: reply, file name, location and poll options.
func readDetails(out *Merged) {
	c := ingest.RawContent(out.Msg)
	if c == nil {
		return
	}
	switch {
	case c.GetDocumentMessage() != nil:
		out.FileName = c.GetDocumentMessage().GetFileName()
	case c.GetLocationMessage() != nil:
		l := c.GetLocationMessage()
		out.Location = &Location{Lat: l.GetDegreesLatitude(), Lon: l.GetDegreesLongitude(), Name: l.GetName(), Address: l.GetAddress()}
	case c.GetLiveLocationMessage() != nil:
		l := c.GetLiveLocationMessage()
		out.Location = &Location{Lat: l.GetDegreesLatitude(), Lon: l.GetDegreesLongitude()}
	}
	if out.Msg.GetKind() == archivev1.Kind_KIND_POLL {
		if p := pollOptions(c); len(p) > 0 {
			out.Poll = &Poll{Options: p}
		}
	}
	if ci := contextInfo(c); ci != nil && ci.GetStanzaID() != "" {
		r := &Reply{WaID: ci.GetStanzaID(), SenderJID: ci.GetParticipant()}
		if q := ci.GetQuotedMessage(); q != nil {
			kind, text := ingest.Preview(q)
			r.Kind, r.Text = kind, shorten(text, maxQuoteRunes)
		}
		out.Reply = r
	}
}

func pollOptions(m *waE2E.Message) []string {
	for _, p := range []*waE2E.PollCreationMessage{
		m.GetPollCreationMessage(), m.GetPollCreationMessageV2(), m.GetPollCreationMessageV3(),
		m.GetPollCreationMessageV5(), m.GetPollCreationMessageV6(),
	} {
		if p == nil {
			continue
		}
		var names []string
		for _, o := range p.GetOptions() {
			names = append(names, o.GetOptionName())
		}
		return names
	}
	return nil
}

// contextInfo finds the context info of the content: every content type
// (text, image, video, ...) has its own field with that name.
func contextInfo(m *waE2E.Message) *waE2E.ContextInfo {
	var found *waE2E.ContextInfo
	m.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if fd.Kind() != protoreflect.MessageKind || fd.IsList() || fd.IsMap() {
			return true
		}
		sub := v.Message()
		cfd := sub.Descriptor().Fields().ByName("contextInfo")
		if cfd == nil || !sub.Has(cfd) {
			return true
		}
		if ci, ok := sub.Get(cfd).Message().Interface().(*waE2E.ContextInfo); ok {
			found = ci
			return false
		}
		return true
	})
	return found
}

func shorten(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit]) + "…"
}
