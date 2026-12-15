---
date: 2026-12-14
---
## Export a chat with its attachments

**Export with attachments (.zip).** A conversation's **Export** menu now has **Export with attachments (.zip)**. The archive holds the transcript as `transcript.json` and every file the conversation carries, with each message pointing at its file's path in the archive. It is greyed out for a chat with no attachments. Very large exports (more than 200 files or 256 MiB) are refused with a message instead of a partial file. See [Export a conversation](/menus/chat#export-a-conversation).
