WhatsApp export made by wabkp
=============================

Contents
--------
  README.txt                      this file
  chats/{chat}/chat.txt           messages as text, like the WhatsApp export
  media/{xx}/{sha256}.{ext}       media files. All formats use the same files.
                                  {xx} is the first 2 characters of the SHA-256 of the file.

{chat} is the name of the chat and its ID in wabkp, for example "family-12".
All times are in the time zone UTC. A message whose media file was not downloaded has no file
in the ZIP. It is marked "<media not available>".

Changes of messages are merged
------------------------------
  - Edited messages show the last text. The JSON file keeps the earlier versions.
  - Deleted messages (deleted for everyone) keep their original content and are
    marked as deleted. wabkp keeps what it received before the deletion.
  - Reactions are grouped by emoji. Only the last reaction of a person counts.
  - Poll votes are encrypted. Only the number of voters is exported.

Text format
-----------
  [06/12/2026, 14:03:22] Name: text           DD/MM/YYYY, 24-hour time, UTC
  [06/12/2026, 14:03:22] Name: <attached: media/ab/abcd….jpg>
                                              the media file (path in this ZIP)
  [06/12/2026, 14:03:22] Name: <media not available>
  [06/12/2026, 14:03:22] notice               notices of the chat have no name
  Lines that start with 4 spaces belong to the message above: replies,
  edit and delete markers, reactions.
