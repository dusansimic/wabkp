// Package export builds exports (ZIP files with HTML, JSON and TXT) and merges
// the edits, revokes and reactions into the messages they change.
//
// The merge is used by the exports and by the chat viewer, so both show the
// final state of a message.
package export

import (
	"cmp"
	"slices"
	"time"

	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
	"github.com/dusansimic/wabkp/backend/internal/ingest"
)

// IsModifier tells if the record changes another message (edit, revoke,
// reaction, poll vote). Such records are not shown on their own.
//
// A revoke that targets itself is a different case. History gives it for a
// message that was deleted before the sync (the content is gone). It is shown
// as a deleted message.
func IsModifier(m *archivev1.ArchivedMessage) bool {
	switch m.GetKind() {
	case archivev1.Kind_KIND_EDIT, archivev1.Kind_KIND_REACTION:
		return m.GetTargetWaId() != ""
	case archivev1.Kind_KIND_REVOKE:
		return m.GetTargetWaId() != "" && m.GetTargetWaId() != m.GetWaId()
	case archivev1.Kind_KIND_POLL:
		return m.GetTargetWaId() != "" // a vote. The poll itself has no target.
	}
	return false
}

// Edit is one version of the text of an edited message.
type Edit struct {
	Ts   time.Time
	Text string
}

// ReactionSender is a person who reacted.
type ReactionSender struct {
	JID    string
	FromMe bool
	Ts     time.Time
}

// Reaction is one emoji with the people who used it.
type Reaction struct {
	Emoji   string
	Senders []ReactionSender
}

// Reply is the quoted message of a reply.
type Reply struct {
	// WaID is the ID of the quoted message.
	WaID      string
	SenderJID string
	Kind      archivev1.Kind
	// Text is the quoted text (or caption).
	Text string
}

// Location is a shared place.
type Location struct {
	Lat, Lon float64
	Name     string
	Address  string
}

// Poll is a poll with its votes. Votes are encrypted and wabkp does not
// decrypt them, so only the number of voters is known.
type Poll struct {
	Options []string
	Voters  int
}

// Merged is a message with its modifiers applied.
type Merged struct {
	Msg *archivev1.ArchivedMessage
	// Text is the final text (the last edit, if there is one).
	Text string
	// Edited is true if an edit was applied. EditedAt is the time of the last
	// edit. EditHistory has the earlier versions, oldest first, starting with
	// the original text.
	Edited      bool
	EditedAt    time.Time
	EditHistory []Edit
	// Deleted is true if the message was revoked. The content stays.
	Deleted   bool
	DeletedAt time.Time
	Reactions []Reaction
	Reply     *Reply
	FileName  string
	Location  *Location
	Poll      *Poll
}

// modifier is the small part of a modifier record that the merge needs. The
// index keeps these instead of the whole records.
type modifier struct {
	kind   archivev1.Kind
	ts     time.Time
	fromMe bool
	sender string
	text   string
}

// Index holds the modifiers of a chat, by the ID of the changed message. It
// needs memory for the modifiers only, not for the messages.
type Index struct {
	mods map[string][]modifier
	n    int
}

// NewIndex returns an empty index.
func NewIndex() *Index { return &Index{mods: map[string][]modifier{}} }

// Len is the number of modifiers in the index.
func (ix *Index) Len() int { return ix.n }

// Add puts a record in the index. Records that are not modifiers, and
// encrypted reactions (the emoji is unknown), are ignored. Records must be
// added in (ts, wa_id) order.
func (ix *Index) Add(m *archivev1.ArchivedMessage) {
	if !IsModifier(m) {
		return
	}
	if m.GetKind() == archivev1.Kind_KIND_REACTION && m.GetText() == "" && ingest.IsEncryptedReaction(m) {
		return
	}
	ix.mods[m.GetTargetWaId()] = append(ix.mods[m.GetTargetWaId()], modifier{
		kind:   m.GetKind(),
		ts:     time.UnixMilli(m.GetTsMs()),
		fromMe: m.GetFromMe(),
		sender: m.GetSenderJid(),
		text:   m.GetText(),
	})
	ix.n++
}

// Apply merges the modifiers into a message. m must not be a modifier.
func (ix *Index) Apply(m *archivev1.ArchivedMessage) *Merged {
	out := &Merged{Msg: m, Text: m.GetText()}
	readDetails(out)
	if m.GetKind() == archivev1.Kind_KIND_REVOKE {
		// A stub of the history: the message was deleted, its content is gone.
		out.Deleted = true
		out.DeletedAt = time.UnixMilli(m.GetTsMs())
	}
	mods := ix.mods[m.GetWaId()]
	if len(mods) == 0 {
		return out
	}

	type latest struct {
		emoji string
		ts    time.Time
		order int
	}
	votes := map[string]bool{}
	reacted := map[string]latest{}
	for i, mod := range mods {
		switch mod.kind {
		case archivev1.Kind_KIND_EDIT:
			// Only the author edits a message. This also rejects an edit of
			// a message of another person that has the same ID.
			if mod.fromMe != m.GetFromMe() {
				continue
			}
			out.EditHistory = append(out.EditHistory, Edit{Ts: editTime(out, m), Text: out.Text})
			out.Text = mod.text
			out.Edited = true
			out.EditedAt = mod.ts
		case archivev1.Kind_KIND_REVOKE:
			if !out.Deleted {
				out.Deleted = true
				out.DeletedAt = mod.ts
			}
		case archivev1.Kind_KIND_REACTION:
			key := mod.sender
			if mod.fromMe {
				key = "\x00me"
			}
			if mod.text == "" {
				delete(reacted, key) // an empty reaction removes the old one
				continue
			}
			reacted[key] = latest{emoji: mod.text, ts: mod.ts, order: i}
		case archivev1.Kind_KIND_POLL:
			key := mod.sender
			if mod.fromMe {
				key = "\x00me"
			}
			votes[key] = true
		}
	}
	if len(votes) > 0 {
		if out.Poll == nil {
			out.Poll = &Poll{}
		}
		out.Poll.Voters = len(votes)
	}
	if len(reacted) > 0 {
		groups := map[string]*Reaction{}
		keys := make([]string, 0, len(reacted))
		for k := range reacted {
			keys = append(keys, k)
		}
		slices.SortFunc(keys, func(a, b string) int { return cmp.Compare(reacted[a].order, reacted[b].order) })
		for _, k := range keys {
			l := reacted[k]
			g := groups[l.emoji]
			if g == nil {
				g = &Reaction{Emoji: l.emoji}
				groups[l.emoji] = g
			}
			s := ReactionSender{JID: k, Ts: l.ts}
			if k == "\x00me" {
				s.JID, s.FromMe = "", true
			}
			g.Senders = append(g.Senders, s)
		}
		for _, g := range groups {
			out.Reactions = append(out.Reactions, *g)
		}
		// Most used first. Ties: the emoji that was used first.
		slices.SortFunc(out.Reactions, func(a, b Reaction) int {
			if c := cmp.Compare(len(b.Senders), len(a.Senders)); c != 0 {
				return c
			}
			if c := a.Senders[0].Ts.Compare(b.Senders[0].Ts); c != 0 {
				return c
			}
			return cmp.Compare(a.Emoji, b.Emoji)
		})
	}
	return out
}

// editTime is the time of the version that an edit replaces: the time of the
// message for the original, else the time of the last edit.
func editTime(out *Merged, m *archivev1.ArchivedMessage) time.Time {
	if out.Edited {
		return out.EditedAt
	}
	return time.UnixMilli(m.GetTsMs())
}
