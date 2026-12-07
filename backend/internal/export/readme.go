package export

import (
	"slices"
	"strings"
)

// readme makes README.txt of the ZIP. It documents the layout and the JSON schema.
func readme(formats []Format, zone string) string {
	jsonZone := "UTC"
	if zone != "UTC" {
		jsonZone = "with the UTC offset of " + zone
	}
	var sb strings.Builder
	sb.WriteString(`WhatsApp export made by wabkp
=============================

Contents
--------
  README.txt                      this file
`)
	if slices.Contains(formats, FormatHTML) {
		sb.WriteString("  index.html                      list of the chats. Open it in a browser.\n")
		sb.WriteString("  chats/{chat}/{yyyy-mm}.html     one page per month (no JavaScript, works offline)\n")
	}
	if slices.Contains(formats, FormatJSON) {
		sb.WriteString("  chats/{chat}/messages.json      messages as a JSON array\n")
		sb.WriteString("  chats/{chat}/chat.json          data about the chat\n")
	}
	if slices.Contains(formats, FormatTXT) {
		sb.WriteString("  chats/{chat}/chat.txt           messages as text, like the WhatsApp export\n")
	}
	sb.WriteString(`  media/{xx}/{sha256}.{ext}       media files. All formats use the same files.
                                  {xx} is the first 2 characters of the SHA-256 of the file.

{chat} is the name of the chat and its ID in wabkp, for example "family-12".
All times are in the time zone ` + zone + `. A message whose media file was not downloaded has no file
in the ZIP. It is marked "<media not available>".

Changes of messages are merged
------------------------------
  - Edited messages show the last text. The JSON file keeps the earlier versions.
  - Deleted messages (deleted for everyone) keep their original content and are
    marked as deleted. wabkp keeps what it received before the deletion.
  - Reactions are grouped by emoji. Only the last reaction of a person counts.
  - Poll votes are encrypted. Only the number of voters is exported.
`)
	if slices.Contains(formats, FormatTXT) {
		sb.WriteString(`
Text format
-----------
  [06/12/2026, 14:03:22] Name: text           DD/MM/YYYY, 24-hour time, ` + zone + `
  [06/12/2026, 14:03:22] Name: <attached: media/ab/abcd….jpg>
                                              the media file (path in this ZIP)
  [06/12/2026, 14:03:22] Name: <media not available>
  [06/12/2026, 14:03:22] notice               notices of the chat have no name
  Lines that start with 4 spaces belong to the message above: replies,
  edit and delete markers, reactions.
`)
	}
	if slices.Contains(formats, FormatJSON) {
		sb.WriteString(`
JSON schema (format_version 1)
------------------------------
chats/{chat}/messages.json is an array. One message per line. Each message:

  id            string   WhatsApp message ID
  ts            string   time, ISO 8601 / RFC 3339, ` + jsonZone + `
  sender        object   { jid, name, from_me }. name is the address book name,
                         else the push name, else the phone number. "You" if from_me.
  kind          string   text, image, video, video_note, voice, audio, document,
                         sticker, location, contact, poll, system, unavailable,
                         revoke (a deleted message whose content is gone)
  text          string   text, or the caption of a media message
  media         object   only if the message has a file:
                           file       path in the ZIP ("" if not available)
                           available  true if the file is in the ZIP
                           mimetype, size, sha256
                           filename   name of a document
  reply_to      object   only for replies: { id, sender, kind, text }.
                         text is a short preview of the quoted message.
  reactions     array    [ { emoji, senders: [ { jid, name, from_me } ] } ]
  edited        bool     true if the message was edited. text is the last version.
  edited_at     string   time of the last edit
  edit_history  array    earlier versions, oldest first: [ { ts, text } ]
  deleted       bool     true if the message was deleted for everyone
  deleted_at    string   time of the deletion
  location      object   { latitude, longitude, name, address }
  poll          object   { options: [string], voters: number }

chats/{chat}/chat.json:

  format_version, id, jid, name, kind (dm, group, community, broadcast,
  newsletter), message_count, first_message_at, last_message_at, exported_at,
  from, to (the date range of the export, if one was set),
  participants: [ { jid, name, from_me } ]
`)
	}
	return sb.String()
}
