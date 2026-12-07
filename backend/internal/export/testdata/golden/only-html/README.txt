WhatsApp export made by wabkp
=============================

Contents
--------
  README.txt                      this file
  index.html                      list of the chats. Open it in a browser.
  chats/{chat}/{yyyy-mm}.html     one page per month (no JavaScript, works offline)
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
