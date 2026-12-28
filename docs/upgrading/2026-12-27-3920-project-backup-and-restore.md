# Project backup and restore (#3920)

**What changed.** A project administrator can back up and restore a project. The work runs in the platform and keeps its archives in the object store.

**Permissions.** Three new project permissions: `project.backup.create`, `project.backup.download` and `project.restore.apply`. A migration (shared 0451) gives them to the project role `admin` in every project, including a project role that was saved with its own permission list. No other role holds them.

**Storage.** Each backup file is kept for 7 days, at most 10 for each project, in a hidden system bucket named `project-backups` of the project. Plan for the size of your projects. A deleted project removes its archives with its other buckets. The object store must be configured: without it the routes are not mounted.

**Database.** Three new tables, `centry.project_backup_archives`, `centry.project_backup_jobs` and `centry.project_backup_attempts` (the count of passphrase attempts). They hold counts and names only. No column holds a passphrase or a secret value.

**Encryption.** A backup with a passphrase is encrypted with a key that the platform seals with its vault key ring. Without a vault key ring, a backup with a passphrase is refused.

**What to do.** Nothing is needed. If you use custom project roles that must make backups, add the three permissions to the role.

**Members and run history.** Two more categories can be backed up. *Members* needs the user rights of the project. A restore only adds people who already have an account here, and it never gives a role above the rights of the person who restores. *Run history* is restored as history only. A tenant migration (0284) adds the table `restored_run_history`; nothing runs, resumes, retries, bills or counts from it. A new route `GET /projects/{project_id}/restored_runs` lists it.

**Restore states and retention.** A restore has a new end state `partial`: the objects were written and a later part (secrets, members) failed. The finished rows of jobs and the rows of deleted archives are removed after 90 days. A new route `POST /projects/{project_id}/restore_previews/{preview_id}:preview` previews an uploaded file again, for example with a new passphrase. A preview answers 503 `backup.busy` when the replica is reading other files.

**Erasure of a person.** Deleting an account now also removes the person's passphrase attempts from the project backup tables, and the backup jobs and archives that the person made then read as made by nobody. A backup file that is already stored is not rewritten: it expires after 7 days, and an administrator can delete it at once.

**Nothing is left out in silence.** A backup holds every toolkit and every skill of the project, also those that no agent uses. The manifest, the details of a backup and the preview of a restore list each type that is left out, with the count in the project and the reason (`excluded` of a backup and `left_out` of a preview; both carry `reason`). A new field `created_by_name` on backups and restores gives the name of the person. A test over the catalogue fails when a new table of a project is not decided: backed up, left out with a reason, or technical.

**Allowed hosts of secrets.** A secret that is carried comes back with its list of allowed hosts. A secret that is only named for reconnecting (hidden from people, or named by a toolkit) shows its list in the reconnect list (`secret_hosts`), because its value is not in the file. A list is not a value.

**Saved credentials travel with Passwords and keys.** With the category chosen (platform setting on, archive encrypted), the credentials of the project itself are carried with their values, in the sealed part of the archive only. A restore needs the rights to read and to create credentials, in addition to the rights of the secrets. It writes new rows, gives the values new names, binds the toolkits to the new rows (a taken title gets " (restored)"), and starts nothing: no check of the connection, no index run. Each line of what is left out has a stable `code` next to its English `reason`. A backup now also holds the evaluation dimensions (tier project) and suites, with the changes of a suite bound to the restored dimensions; the cases that a suite excludes are not carried. The proactivity setting comes back only into a project that the restore made. The webhook switch for "run without asking" is read and stays off.

**What a backup leaves out.** The details of a backup and the preview of a restore list every type a backup leaves out, with the count and the reason. Administrators find the groups, and what to do after a restore for each, in the how-to page "Back up and restore a project", section "What a backup leaves out, and why". With "Passwords and keys" a backup also carries saved credentials: the person who makes it needs the rights to read and create saved credentials.
