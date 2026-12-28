# Project backup and restore (#3920)

**What changed.** A project administrator can back up and restore a project. The work runs in the platform and keeps its archives in the object store.

**Permissions.** Three new project permissions: `project.backup.create`, `project.backup.download` and `project.restore.apply`. A migration (shared 0452) gives them to the project role `admin` in every project, including a project role that was saved with its own permission list. No other role holds them.

**Storage.** Each backup file is kept for 7 days, at most 10 for each project, in a hidden system bucket named `project-backups` of the project. Plan for the size of your projects. A deleted project removes its archives with its other buckets. The object store must be configured: without it the routes are not mounted.

**Database.** Two new tables, `centry.project_backup_archives` and `centry.project_backup_jobs`. They hold counts and names only. No column holds a passphrase or a secret value.

**Encryption.** A backup with a passphrase is encrypted with a key that the platform seals with its vault key ring. Without a vault key ring, a backup with a passphrase is refused.

**What to do.** Nothing is needed. If you use custom project roles that must make backups, add the three permissions to the role.

**Members and run history.** Two more categories can be backed up. *Members* needs the user rights of the project. A restore only adds people who already have an account here, and it never gives a role above the rights of the person who restores. *Run history* is restored as history only. A tenant migration (0284) adds the table `restored_run_history`; nothing runs, resumes, retries, bills or counts from it. A new route `GET /projects/{project_id}/restored_runs` lists it.

**Erasure of a person.** Deleting an account now also removes the person's passphrase attempts from the project backup tables, and the backup jobs and archives that the person made then read as made by nobody. A backup file that is already stored is not rewritten: it expires after 7 days, and an administrator can delete it at once.
