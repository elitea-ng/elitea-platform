---
date: 2026-12-27
---

## Back up and restore a project

A project administrator can now back up a project from **Settings**, **Backup and restore**: its agents, pipelines, toolkits, skills with their files, and what the agents remember. The backup never holds a password, a key or a token. You can keep it on the server for 7 days, download it, or set a passphrase to encrypt it. A restore reads the file into a new project or into the same one. It never replaces anything: a taken name gets " (restored)". The restore tells you what to connect again. The page lists the backups with their state, size and expiry, and lets you download, restore or delete each one. A restore first shows a preview that writes nothing, lets you clear categories, and ends with a list of what to connect again, with a link to each page.

Chats can be part of a backup: your own chats and the shared chats you can read, with their attachments and your personal memory. A restored chat is closed history and carries a small mark, and a writer without an account shows as a name with "(restored)". The preview and the details also list what is in the file with a caveat, such as images that no check for passwords and keys can read.

A restore that wrote its objects but failed in a later part now ends as "Done, with failures" and names the parts. A wrong passphrase for an uploaded file no longer needs a new upload, and a busy server asks you to try again.

A backup now holds every toolkit of the project, also those that no agent uses. The details of a backup and the preview of a restore list what is left out, with the count and the reason, and the list of what to connect again names the allowed hosts of secrets to set again. The column "Made by" shows the name of the person.

The how-to page now has a section, "What a backup leaves out, and why", in groups with what to do after a restore. The Back up dialog and the restore preview link to it with "What is left out?". With "Passwords and keys" a backup also carries the saved credentials and AI providers of the project, and the result says what the file holds but you did not choose.
