package archive

import (
	"fmt"
	"strings"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
)

// thumbMessages are the message types that carry an inline thumbnail of
// their own file. The thumbnail fields have names that end with "Thumbnail"
// (JPEGThumbnail, pngThumbnail).
var thumbMessages = map[protoreflect.Name]bool{
	"ImageMessage":    true,
	"VideoMessage":    true,
	"DocumentMessage": true,
	"StickerMessage":  true,
}

// stripThumbs clears the inline thumbnails in a protobuf message, deeply. It
// does not enter contextInfo (quoted messages): those thumbnails belong to
// other messages. It returns true if it removed something.
func stripThumbs(m protoreflect.Message) bool {
	changed := false
	var clear []protoreflect.FieldDescriptor
	isThumbMsg := thumbMessages[m.Descriptor().Name()]
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.Kind() == protoreflect.BytesKind && !fd.IsList() && !fd.IsMap():
			if isThumbMsg && strings.HasSuffix(string(fd.Name()), "Thumbnail") && len(v.Bytes()) > 0 {
				clear = append(clear, fd) // do not change the message inside Range
			}
		case fd.Kind() == protoreflect.MessageKind && fd.Name() != "contextInfo":
			switch {
			case fd.IsMap():
				// No thumbnails in maps of these protos.
			case fd.IsList():
				l := v.List()
				for i := range l.Len() {
					if stripThumbs(l.Get(i).Message()) {
						changed = true
					}
				}
			default:
				if stripThumbs(v.Message()) {
					changed = true
				}
			}
		}
		return true
	})
	for _, fd := range clear {
		m.Clear(fd)
		changed = true
	}
	return changed
}

// StripThumbnails removes the inline JPEG/PNG thumbnails of image, video,
// document and sticker messages from the raw protos in a serialized
// ArchivedMessage. It returns the new record. If there is nothing to remove it
// returns the input slice itself.
func StripThumbnails(record []byte) ([]byte, error) {
	var msg archivev1.ArchivedMessage
	if err := proto.Unmarshal(record, &msg); err != nil {
		return nil, fmt.Errorf("unmarshal record: %w", err)
	}
	changed := false
	if len(msg.WebMessageInfo) > 0 {
		var wmi waWeb.WebMessageInfo
		if err := proto.Unmarshal(msg.WebMessageInfo, &wmi); err != nil {
			return nil, fmt.Errorf("unmarshal web_message_info: %w", err)
		}
		if stripThumbs(wmi.ProtoReflect()) {
			b, err := proto.MarshalOptions{Deterministic: true}.Marshal(&wmi)
			if err != nil {
				return nil, err
			}
			msg.WebMessageInfo = b
			changed = true
		}
	}
	if len(msg.E2EMessage) > 0 {
		var e2e waE2E.Message
		if err := proto.Unmarshal(msg.E2EMessage, &e2e); err != nil {
			return nil, fmt.Errorf("unmarshal e2e_message: %w", err)
		}
		if stripThumbs(e2e.ProtoReflect()) {
			b, err := proto.MarshalOptions{Deterministic: true}.Marshal(&e2e)
			if err != nil {
				return nil, err
			}
			msg.E2EMessage = b
			changed = true
		}
	}
	if !changed {
		return record, nil
	}
	return proto.MarshalOptions{Deterministic: true}.Marshal(&msg)
}
