package export

import (
	"context"
	"fmt"
	"io"
	"strings"

	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
)

// MediaMissingText is written where a media file is not in the export.
const MediaMissingText = "<media not available>"

// txtStamp is the time format of the TXT export: [06/12/2026, 14:03:22].
const txtStamp = "02/01/2006, 15:04:05"

// BodyText gives the text of a message for plain text output: the text, a
// marker for content without text, and the attachment. Lines are joined with
// a newline. mediaRef renders the attachment (for TXT: <attached: path>).
func BodyText(v *View) string {
	var lines []string
	if v.HasMedia {
		if v.Media != nil {
			lines = append(lines, "<attached: "+v.Media.Path+">")
		} else {
			lines = append(lines, MediaMissingText)
		}
	}
	switch v.Kind {
	case archivev1.Kind_KIND_LOCATION:
		if v.Location != nil {
			lines = append(lines, fmt.Sprintf("<location: %.6f, %.6f>", v.Location.Lat, v.Location.Lon))
			if v.Location.Name != "" {
				lines = append(lines, v.Location.Name)
			}
			if v.Location.Address != "" && v.Location.Address != v.Location.Name {
				lines = append(lines, v.Location.Address)
			}
		} else {
			lines = append(lines, "<location>")
		}
		if v.Text != "" && (v.Location == nil || (v.Text != v.Location.Name && v.Text != v.Location.Address)) {
			lines = append(lines, v.Text)
		}
	case archivev1.Kind_KIND_CONTACT:
		lines = append(lines, "<contact: "+v.Text+">")
	case archivev1.Kind_KIND_POLL:
		lines = append(lines, "POLL: "+v.Text)
		if v.Poll != nil {
			for _, o := range v.Poll.Options {
				lines = append(lines, "OPTION: "+o)
			}
			if v.Poll.Voters > 0 {
				lines = append(lines, fmt.Sprintf("(%d voted)", v.Poll.Voters))
			}
		}
	case archivev1.Kind_KIND_UNAVAILABLE:
		lines = append(lines, "<message not available>")
		if v.Text != "" {
			lines = append(lines, v.Text)
		}
	case archivev1.Kind_KIND_REVOKE:
		if v.Text != "" {
			lines = append(lines, v.Text)
		}
	case archivev1.Kind_KIND_SYSTEM:
		if v.Text == "" {
			lines = append(lines, "<system message>")
		} else {
			lines = append(lines, v.Text)
		}
	default:
		if v.Text != "" {
			lines = append(lines, v.Text)
		}
	}
	if len(lines) == 0 {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}

// Notes gives the lines after a message: edit, delete, reply and reactions.
func Notes(v *View) []string {
	var notes []string
	if v.Reply != nil {
		q := v.Reply.Text
		if q == "" {
			q = "<" + KindName(v.Reply.Kind) + ">"
		}
		notes = append(notes, fmt.Sprintf("in reply to %s: %q", v.Reply.Sender.Name, oneLine(q)))
	}
	if v.Edited {
		notes = append(notes, "<This message was edited>")
	}
	if v.Deleted {
		notes = append(notes, "<This message was deleted>")
	}
	if len(v.Reactions) > 0 {
		parts := make([]string, 0, len(v.Reactions))
		for _, rc := range v.Reactions {
			names := make([]string, len(rc.Senders))
			for i, s := range rc.Senders {
				names[i] = s.Name
			}
			parts = append(parts, rc.Emoji+" "+strings.Join(names, ", "))
		}
		notes = append(notes, "reactions: "+strings.Join(parts, "; "))
	}
	return notes
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// writeTXT writes chats/{slug}/chat.txt in the style of the WhatsApp export.
// Media files are referenced with their path in the ZIP (media/ab/….jpg),
// the same file that HTML and JSON use.
func (cr *chatRun) writeTXT(ctx context.Context, countMessages bool) error {
	return cr.textFile("chats/"+cr.slug+"/chat.txt", func(w io.Writer) error {
		return cr.views(ctx, countMessages, func(v *View) error {
			stamp := "[" + v.Ts.Format(txtStamp) + "] "
			var sb strings.Builder
			sb.WriteString(stamp)
			if !v.IsSystem() {
				sb.WriteString(v.Sender.Name)
				sb.WriteString(": ")
			}
			sb.WriteString(BodyText(v))
			sb.WriteByte('\n')
			for _, n := range Notes(v) {
				// Indented, so a note does not look like the start of a message.
				sb.WriteString("    " + n + "\n")
			}
			_, err := io.WriteString(w, sb.String())
			return err
		})
	})
}
