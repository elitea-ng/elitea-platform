---
date: 2026-12-09
---
## Artifact toolkit: line ranges of large files, file items for created files, honest deletes

Four fixes to the Artifact toolkit as an agent uses it. **Read file** and **Read multiple files** with a line range now return those lines even when the whole file is above the 200,000-character limit. A file made with **Create file** now shows as a file item under the reply, which opens in the canvas. **Delete file** on a name that matches no file now says the file does not exist instead of reporting a deletion. **Create new bucket** now works in an agent chat. See [Artifact toolkit](/integrations/toolkits/artifact_toolkit#what-the-tools-answer).
