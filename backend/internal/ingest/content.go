package ingest

import (
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"google.golang.org/protobuf/proto"

	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
)

// RawContent decodes the raw message of an archived message and removes the
// wrapper messages. It returns nil if the record has no raw message or if the
// raw message cannot be read.
func RawContent(m *archivev1.ArchivedMessage) *waE2E.Message {
	var root *waE2E.Message
	switch {
	case len(m.GetWebMessageInfo()) > 0:
		web := &waWeb.WebMessageInfo{}
		if err := proto.Unmarshal(m.GetWebMessageInfo(), web); err != nil {
			return nil
		}
		root = web.GetMessage()
	case len(m.GetE2EMessage()) > 0:
		root = &waE2E.Message{}
		if err := proto.Unmarshal(m.GetE2EMessage(), root); err != nil {
			return nil
		}
	}
	if root == nil {
		return nil
	}
	inner, _ := unwrap(root)
	return inner
}

// Preview gives the kind and the text of a message, for example of a quoted
// message in a reply. The text is the body or the caption.
func Preview(m *waE2E.Message) (archivev1.Kind, string) {
	inner, _ := unwrap(m)
	var tmp NormalizedMessage
	classify(&tmp, inner, wrapFlags{}, nil)
	return tmp.Kind, tmp.Text
}

// IsEncryptedReaction tells if a REACTION record comes from an encrypted
// reaction. Its text is empty because the emoji was not decrypted. It is not a
// removed reaction.
func IsEncryptedReaction(m *archivev1.ArchivedMessage) bool {
	c := RawContent(m)
	return c != nil && c.GetEncReactionMessage() != nil
}
