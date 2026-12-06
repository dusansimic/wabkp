package export

import (
	"time"

	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
)

// MediaFile is a media file in the ZIP.
type MediaFile struct {
	// Path inside the ZIP, for example media/ab/abcd….jpg.
	Path     string
	Mimetype string
	Size     int64
	SHA256   string
}

// SenderView is a person with a resolved name.
type SenderView struct {
	JID    string
	Name   string
	FromMe bool
}

// ReactionView is a reaction with resolved names.
type ReactionView struct {
	Emoji   string
	Senders []SenderView
}

// ReplyView is the quote of a reply with a resolved name.
type ReplyView struct {
	WaID   string
	Sender SenderView
	Kind   archivev1.Kind
	Text   string
}

// View is a message ready to be written: modifiers merged, names and media
// resolved. All writers use it.
type View struct {
	ID     string
	Ts     time.Time
	Sender SenderView
	Kind   archivev1.Kind
	// Text is the final text (caption for media messages).
	Text        string
	Edited      bool
	EditedAt    time.Time
	EditHistory []Edit
	Deleted     bool
	DeletedAt   time.Time
	Reactions   []ReactionView
	Reply       *ReplyView
	FileName    string
	Location    *Location
	Poll        *Poll
	// HasMedia is true if the message has a media file. Media is set if the
	// file is in the ZIP. HasMedia without Media means "not available".
	HasMedia bool
	Media    *MediaFile
}

// IsSystem tells if the message is a notice of the chat (no sender is shown).
func (v *View) IsSystem() bool { return v.Kind == archivev1.Kind_KIND_SYSTEM }

// KindName is the name of the kind in the JSON export and in CSS classes.
func KindName(k archivev1.Kind) string {
	switch k {
	case archivev1.Kind_KIND_TEXT:
		return "text"
	case archivev1.Kind_KIND_IMAGE:
		return "image"
	case archivev1.Kind_KIND_VIDEO:
		return "video"
	case archivev1.Kind_KIND_PTV:
		return "video_note"
	case archivev1.Kind_KIND_VOICE:
		return "voice"
	case archivev1.Kind_KIND_AUDIO:
		return "audio"
	case archivev1.Kind_KIND_DOCUMENT:
		return "document"
	case archivev1.Kind_KIND_STICKER:
		return "sticker"
	case archivev1.Kind_KIND_LOCATION:
		return "location"
	case archivev1.Kind_KIND_CONTACT:
		return "contact"
	case archivev1.Kind_KIND_POLL:
		return "poll"
	case archivev1.Kind_KIND_REACTION:
		return "reaction"
	case archivev1.Kind_KIND_EDIT:
		return "edit"
	case archivev1.Kind_KIND_REVOKE:
		return "revoke"
	case archivev1.Kind_KIND_SYSTEM:
		return "system"
	}
	return "unavailable"
}

// KindBit gives the bit of a message kind in the content kinds mask (the same
// bits as in backup jobs), or -1 for kinds that are not in the mask. Those
// kinds (location, contact, poll, system, ...) are always exported.
func KindBit(k archivev1.Kind) int {
	if k >= archivev1.Kind_KIND_TEXT && k <= archivev1.Kind_KIND_STICKER {
		return int(k) - 1
	}
	return -1
}

// KindWanted tells if a message kind is in the mask.
func KindWanted(mask int, k archivev1.Kind) bool {
	bit := KindBit(k)
	return bit < 0 || mask&(1<<bit) != 0
}
