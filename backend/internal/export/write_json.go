package export

import (
	"context"
	"encoding/json"
	"io"
	"sort"
	"time"
)

// The types below are the JSON schema of the export. README.txt documents it.

type jsonSender struct {
	JID    string `json:"jid"`
	Name   string `json:"name"`
	FromMe bool   `json:"from_me"`
}

type jsonMedia struct {
	// File is the path in the ZIP. Empty if the file is not available.
	File      string `json:"file"`
	Available bool   `json:"available"`
	Mimetype  string `json:"mimetype,omitempty"`
	Size      int64  `json:"size,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
	// FileName is the name of a document as the sender had it.
	FileName string `json:"filename,omitempty"`
}

type jsonReply struct {
	ID     string     `json:"id"`
	Sender jsonSender `json:"sender"`
	Kind   string     `json:"kind"`
	Text   string     `json:"text"`
}

type jsonReaction struct {
	Emoji   string       `json:"emoji"`
	Senders []jsonSender `json:"senders"`
}

type jsonEdit struct {
	Ts   string `json:"ts"`
	Text string `json:"text"`
}

type jsonLocation struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	Name      string  `json:"name,omitempty"`
	Address   string  `json:"address,omitempty"`
}

type jsonPoll struct {
	Options []string `json:"options"`
	Voters  int      `json:"voters"`
}

type jsonMessage struct {
	ID          string         `json:"id"`
	Ts          string         `json:"ts"`
	Sender      jsonSender     `json:"sender"`
	Kind        string         `json:"kind"`
	Text        string         `json:"text"`
	Media       *jsonMedia     `json:"media,omitempty"`
	ReplyTo     *jsonReply     `json:"reply_to,omitempty"`
	Reactions   []jsonReaction `json:"reactions"`
	Edited      bool           `json:"edited"`
	EditedAt    string         `json:"edited_at,omitempty"`
	EditHistory []jsonEdit     `json:"edit_history,omitempty"`
	Deleted     bool           `json:"deleted"`
	DeletedAt   string         `json:"deleted_at,omitempty"`
	Location    *jsonLocation  `json:"location,omitempty"`
	Poll        *jsonPoll      `json:"poll,omitempty"`
}

type jsonChat struct {
	FormatVersion int          `json:"format_version"`
	ID            int64        `json:"id"`
	JID           string       `json:"jid"`
	Name          string       `json:"name"`
	Kind          string       `json:"kind"`
	MessageCount  int64        `json:"message_count"`
	FirstMessage  string       `json:"first_message_at,omitempty"`
	LastMessage   string       `json:"last_message_at,omitempty"`
	ExportedAt    string       `json:"exported_at"`
	From          string       `json:"from,omitempty"`
	To            string       `json:"to,omitempty"`
	Participants  []jsonSender `json:"participants"`
}

func rfc3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func jsonSenderOf(s SenderView) jsonSender {
	return jsonSender(s)
}

func toJSON(v *View) jsonMessage {
	m := jsonMessage{
		ID: v.ID, Ts: rfc3339(v.Ts), Sender: jsonSenderOf(v.Sender), Kind: KindName(v.Kind), Text: v.Text,
		Reactions: []jsonReaction{}, Edited: v.Edited, EditedAt: rfc3339(v.EditedAt),
		Deleted: v.Deleted, DeletedAt: rfc3339(v.DeletedAt),
	}
	if v.HasMedia {
		jm := &jsonMedia{FileName: v.FileName}
		if v.Media != nil {
			jm.File, jm.Available = v.Media.Path, true
			jm.Mimetype, jm.Size, jm.SHA256 = v.Media.Mimetype, v.Media.Size, v.Media.SHA256
		}
		m.Media = jm
	}
	if v.Reply != nil {
		m.ReplyTo = &jsonReply{ID: v.Reply.WaID, Sender: jsonSenderOf(v.Reply.Sender), Kind: KindName(v.Reply.Kind), Text: v.Reply.Text}
	}
	for _, rc := range v.Reactions {
		jr := jsonReaction{Emoji: rc.Emoji, Senders: []jsonSender{}}
		for _, s := range rc.Senders {
			jr.Senders = append(jr.Senders, jsonSenderOf(s))
		}
		m.Reactions = append(m.Reactions, jr)
	}
	for _, e := range v.EditHistory {
		m.EditHistory = append(m.EditHistory, jsonEdit{Ts: rfc3339(e.Ts), Text: e.Text})
	}
	if v.Location != nil {
		m.Location = &jsonLocation{Latitude: v.Location.Lat, Longitude: v.Location.Lon, Name: v.Location.Name, Address: v.Location.Address}
	}
	if v.Poll != nil {
		opts := v.Poll.Options
		if opts == nil {
			opts = []string{}
		}
		m.Poll = &jsonPoll{Options: opts, Voters: v.Poll.Voters}
	}
	return m
}

// writeJSON writes chats/{slug}/messages.json (a streamed array, one message
// per line) and chats/{slug}/chat.json.
func (cr *chatRun) writeJSON(ctx context.Context, countMessages bool) error {
	dir := "chats/" + cr.slug + "/"
	err := cr.textFile(dir+"messages.json", func(w io.Writer) error {
		if _, err := io.WriteString(w, "["); err != nil {
			return err
		}
		n := 0
		err := cr.views(ctx, countMessages, func(v *View) error {
			b, err := json.Marshal(toJSON(v))
			if err != nil {
				return err
			}
			sep := ",\n"
			if n == 0 {
				sep = "\n"
			}
			n++
			if _, err := io.WriteString(w, sep); err != nil {
				return err
			}
			_, err = w.Write(b)
			return err
		})
		if err != nil {
			return err
		}
		end := "\n]\n"
		if n == 0 {
			end = "]\n"
		}
		_, err = io.WriteString(w, end)
		return err
	})
	if err != nil {
		return err
	}
	return cr.textFile(dir+"chat.json", func(w io.Writer) error {
		if err := cr.names.Load(ctx, cr.senderList()); err != nil {
			return err
		}
		c := jsonChat{
			FormatVersion: 1, ID: cr.chat.ID, JID: cr.chat.JID, Name: cr.chat.Name, Kind: cr.chat.Kind,
			MessageCount: cr.count, FirstMessage: rfc3339(cr.first), LastMessage: rfc3339(cr.last),
			ExportedAt: rfc3339(cr.now), From: rfc3339(cr.p.From), To: rfc3339(cr.p.To),
			Participants: []jsonSender{},
		}
		for _, j := range cr.senderList() {
			c.Participants = append(c.Participants, jsonSender{JID: j, Name: cr.names.Name(j, false)})
		}
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(c)
	})
}

// senderList returns the JIDs of the senders of the chat, sorted.
func (cr *chatRun) senderList() []string {
	out := make([]string, 0, len(cr.senders))
	for j := range cr.senders {
		out = append(out, j)
	}
	sort.Strings(out)
	return out
}
