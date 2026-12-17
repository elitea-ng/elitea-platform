# Attached document text is kept for follow-up questions (#3933)

**What changed.** When the agent worker reads an attached document in full, it
now returns the text in `AgentExecutionResultV1.attachment_contents`, and
elitea-main stores it on the attachment's `chat_messages_attachment` row (the
#607 write-back, which was wired on Main but never filled). Later turns in the
conversation get the text through the chat history, inside the same untrusted
attachment block the first turn used. Before, a later turn saw only the file
name, so a follow-up question about the document could not be answered.

Limits: an entry holds at most 32 KiB, and one turn writes back at most 32 KiB
in total, less any space its output attachments use. A document the platform
could only partly extract, or a larger one, is not stored. History carries the
text of the four most recent attachments only (unchanged).

**Who is affected.** Chat users in the web, desktop and mobile apps; no client
change. Stored attachment rows of new turns now hold a second text chunk.

**What to do.** Nothing. No contract, configuration or migration change. Files
attached before this release keep only their name; attach them again to ask
about them.
