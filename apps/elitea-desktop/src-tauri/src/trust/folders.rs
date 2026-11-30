//! Additional folders: directories outside a folder that the person let the
//! agent read, never write (`elitea_local_tools::read_roots`).
//!
//! | File | Holds |
//! |---|---|
//! | `<data>/workspaces/<id>/additional-folders.json` (0600) | the folder's list: the SHA-256 of the folder's canonical path, and for each added folder its canonical path, that path's SHA-256, when and under which confirmation it was added; `cleared` when tampering emptied it |
//! | `<data>/workspaces/trust-ledger.jsonl` | the trust ledger: each change of a list appends a `folders` line naming the SHA-256 of the file it wrote |
//!
//! **Consent.** Only the person adds a folder, in two steps that the model
//! cannot reach (no tool calls them) and the webview cannot shortcut:
//! [`TrustStore::folder_picked`] takes the folder the host's native folder
//! picker returned (the webview never names a path) and keeps it under a
//! one-time token for [`PICK_TTL`]; [`TrustStore::folder_add`] adds it only
//! with that token, for the same folder, after the confirmation dialog
//! ([`FOLDERS_CONFIRMATION_VERSION`]).
//!
//! **Integrity.** The list is read through the ledger, like `trust.json`:
//! a file the ledger does not name suspends every trusted folder and
//! clears every list (`cleared: tamper`); the person adds the folders
//! again. A folder moved or replaced (its canonical path's digest differs)
//! is inactive, as is every list while the policy turns local work off.
//! A task worktree has its folder's list and cannot change it.

use std::collections::HashMap;
use std::path::{Path, PathBuf};
use std::time::{Duration, Instant};

use elitea_local_tools::policy::LocalWorkPolicy;
use elitea_local_tools::read_roots::{MAX_READ_ROOTS, without_data_volume};
use serde::{Deserialize, Serialize};

use super::{
    Entry, Refusal, SuspendedBy, Suspension, TrustChange, TrustStore, finish, now, path_digest,
    poisoned, sha256_hex,
};
use crate::workspaces::Workspace;

/// The file of a folder's list.
pub const FOLDERS_RECORD: &str = "additional-folders.json";
/// The ledger lines of a list.
pub(super) const FOLDERS_EVENT: &str = "folders";
/// The confirmation text's version the dialog shows; an add made under
/// another is refused (`confirmation_outdated`).
pub const FOLDERS_CONFIRMATION_VERSION: u32 = 1;
/// How long a pick waits for the person's confirmation.
pub const PICK_TTL: Duration = Duration::from_mins(10);

/// One added folder, as stored.
#[derive(Clone, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
struct Grant {
    path: String,
    path_sha256: String,
    added_at: String,
    confirmation_version: u32,
}

/// `additional-folders.json`.
#[derive(Clone, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub(super) struct FoldersRecord {
    version: u32,
    workspace_id: String,
    path_sha256: String,
    folders: Vec<Grant>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    cleared: Option<Suspension>,
}

/// A folder the picker returned, waiting for the confirmation.
pub(super) struct Pick {
    workspace_id: String,
    path: PathBuf,
    at: Instant,
}

/// Why an added folder is not in use.
#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum Inactive {
    /// It is gone.
    Missing,
    /// Another folder is at its path now (moved, replaced, a link swapped).
    Moved,
    /// It became a folder no grant may name (see [`TrustStore::folder_refusal`]).
    Refused,
}

/// One added folder (IPC `additional_folders_status`).
#[derive(Clone, Debug, Serialize)]
pub struct FolderEntry {
    pub path: String,
    pub added_at: String,
    pub active: bool,
    pub inactive_reason: Option<Inactive>,
}

/// IPC `additional_folders_status`.
#[derive(Clone, Debug, Serialize)]
pub struct AdditionalFolders {
    pub workspace_id: String,
    pub folders: Vec<FolderEntry>,
    /// A task worktree: the folder whose list it has.
    pub inherited_from: Option<String>,
    /// Whether the person can change the list here.
    pub editable: bool,
    pub allowed_by_policy: bool,
    pub cleared_by: Option<SuspendedBy>,
    pub confirmation_version: u32,
    pub max_folders: usize,
}

/// IPC `additional_folders_list`'s rows.
#[derive(Clone, Debug, Serialize)]
pub struct FoldersEntry {
    pub workspace_id: String,
    pub name: String,
    pub path: String,
    pub folders: Vec<FolderEntry>,
    pub allowed_by_policy: bool,
}

/// IPC `additional_folder_pick`.
#[derive(Clone, Debug, Serialize)]
pub struct FolderPick {
    pub token: String,
    pub path: String,
    pub confirmation_version: u32,
}

fn refused(message: &str) -> Refusal {
    Refusal::new("folder_refused", message)
}

fn not_allowed() -> Refusal {
    Refusal::new(
        "folders_not_allowed",
        "Your organisation's policy does not allow local work, so folders cannot be added.",
    )
}

impl TrustStore {
    fn folders_path(&self, workspace_id: &str) -> PathBuf {
        self.workspaces.data_dir(workspace_id).join(FOLDERS_RECORD)
    }

    /// `owner`'s list as the ledger vouches for it (`None`: no list, or
    /// one for a folder that moved).
    fn checked_folders(&self, owner: &Workspace) -> Option<FoldersRecord> {
        let mut changes = Vec::new();
        let record = 'checked: {
            let Ok(_guard) = self.lock.lock() else {
                break 'checked None;
            };
            if let Err(file) = self.verify() {
                self.suspend_all(&file);
                changes.push(TrustChange::Tamper(file));
                changes.push(TrustChange::Changed(None));
            }
            self.folders_record(owner)
        };
        for change in &changes {
            self.notify(change);
        }
        record
    }

    /// The list on disk (the caller holds the lock and verified).
    fn folders_record(&self, owner: &Workspace) -> Option<FoldersRecord> {
        let bytes = crate::rules::read_private(&self.folders_path(&owner.id))
            .ok()
            .flatten()?;
        let record = serde_json::from_slice::<FoldersRecord>(&bytes).ok()?;
        (record.workspace_id == owner.id
            && path_digest(Path::new(&owner.path)).as_deref() == Some(&record.path_sha256))
        .then_some(record)
    }

    /// Why `canonical` can never be an additional folder of `owner`, or
    /// `None`: the filesystem root, the home folder itself, the app's own
    /// directories (or a folder holding one), the folder itself, a folder
    /// inside it or one that holds it, a credential directory, or what is
    /// not a directory. Paths compare by one spelling
    /// ([`without_data_volume`]).
    fn folder_refusal(&self, owner: &Workspace, canonical: &Path) -> Option<Refusal> {
        if !canonical.is_dir() {
            return Some(refused("That is not a folder."));
        }
        let canonical = &without_data_volume(canonical);
        let real = |path: &Path| {
            elitea_local_tools::sys::canonicalize(path)
                .ok()
                .map(|path| without_data_volume(&path))
        };
        let home = std::env::home_dir().and_then(|home| real(&home));
        if canonical.parent().is_none() || home.as_deref() == Some(canonical) {
            return Some(refused(
                "The filesystem root and your home folder cannot be added; choose a project folder.",
            ));
        }
        if self.refused.iter().any(|dir| {
            let dir = real(dir).unwrap_or_else(|| dir.clone());
            canonical.starts_with(&dir) || dir.starts_with(canonical)
        }) {
            return Some(refused(
                "A folder holding the app's own data cannot be added.",
            ));
        }
        let root = real(Path::new(&owner.path));
        if root
            .as_ref()
            .is_some_and(|root| canonical.starts_with(root))
        {
            return Some(refused(
                "That folder is already part of this folder: the agent can read it.",
            ));
        }
        // The files of this folder would have that folder's rules.
        if root.is_some_and(|root| root.starts_with(canonical)) {
            return Some(refused(
                "That folder holds this folder; choose a folder beside it instead.",
            ));
        }
        if let Some(home) = &home
            && elitea_local_tools::sandbox::credential_paths(home)
                .iter()
                .filter_map(|path| real(path))
                .any(|path| canonical.starts_with(path))
        {
            return Some(refused("A folder that holds credentials cannot be added."));
        }
        None
    }

    /// Why `canonical` cannot join `record`'s list beside its folders: it is
    /// inside or around one (each path has one folder's rules).
    fn folder_conflict(record: Option<&FoldersRecord>, canonical: &Path) -> Option<Refusal> {
        if let Some(record) = record
            && record.folders.iter().any(|grant| {
                let other = Path::new(&grant.path);
                grant.path != canonical.as_os_str().to_string_lossy()
                    && (canonical.starts_with(other) || other.starts_with(canonical))
            })
        {
            return Some(refused(
                "That folder is inside or around a folder already added; remove that one first.",
            ));
        }
        None
    }

    /// Why `canonical` is too large to add: on Linux, the sandbox walks each
    /// folder for its `path_deny` files and hides one past its cap.
    #[allow(clippy::missing_const_for_fn, clippy::unnecessary_wraps)] // not Linux
    fn folder_too_large(canonical: &Path) -> Option<Refusal> {
        #[cfg(target_os = "linux")]
        if !elitea_local_tools::sandbox::bubblewrap::folder_fits(canonical) {
            return Some(refused(&format!(
                "That folder holds more than {} folders, too many for the sandbox to check \
                 for path_deny files; choose a smaller folder.",
                elitea_local_tools::sandbox::bubblewrap::MAX_WALK_DIRS
            )));
        }
        let _ = canonical;
        None
    }

    fn folder_entry(&self, owner: &Workspace, grant: &Grant, allowed: bool) -> FolderEntry {
        let canonical = elitea_local_tools::sys::canonicalize(&grant.path).ok();
        let inactive = match &canonical {
            None => Some(Inactive::Missing),
            Some(path)
                if path.as_os_str() != grant.path.as_str()
                    || path_digest(path).as_deref() != Some(&grant.path_sha256) =>
            {
                Some(Inactive::Moved)
            }
            Some(path) if self.folder_refusal(owner, path).is_some() => Some(Inactive::Refused),
            Some(_) => None,
        };
        FolderEntry {
            path: grant.path.clone(),
            added_at: grant.added_at.clone(),
            active: allowed && inactive.is_none(),
            inactive_reason: inactive,
        }
    }

    /// `workspace_id`'s additional folders (a task worktree: its folder's).
    ///
    /// # Errors
    ///
    /// `workspace_unknown`, `storage`.
    pub fn folders(
        &self,
        workspace_id: &str,
        policy: &LocalWorkPolicy,
    ) -> Result<AdditionalFolders, Refusal> {
        let workspace = self.workspace(workspace_id)?;
        let owner = self.owner(&workspace);
        let record = owner.as_ref().and_then(|owner| self.checked_folders(owner));
        let allowed = policy.allowed;
        let folders = match (&owner, &record) {
            (Some(owner), Some(record)) => {
                let mut entries: Vec<FolderEntry> = Vec::new();
                for grant in &record.folders {
                    let mut entry = self.folder_entry(owner, grant, allowed);
                    // One inside or around an earlier folder is not used
                    // (`ReadRoots::open` leaves it out).
                    let path = Path::new(&grant.path);
                    if entry.inactive_reason.is_none()
                        && entries.iter().any(|earlier| {
                            if earlier.inactive_reason.is_some() {
                                return false;
                            }
                            let earlier = Path::new(&earlier.path);
                            path.starts_with(earlier) || earlier.starts_with(path)
                        })
                    {
                        entry.active = false;
                        entry.inactive_reason = Some(Inactive::Refused);
                    }
                    entries.push(entry);
                }
                entries
            }
            _ => Vec::new(),
        };
        let inherited_from = owner
            .as_ref()
            .filter(|owner| owner.id != workspace.id)
            .map(|owner| owner.id.clone());
        Ok(AdditionalFolders {
            workspace_id: workspace_id.to_owned(),
            folders,
            editable: allowed && inherited_from.is_none() && owner.is_some(),
            inherited_from,
            allowed_by_policy: allowed,
            cleared_by: record.and_then(|r| r.cleared).map(|c| c.by),
            confirmation_version: FOLDERS_CONFIRMATION_VERSION,
            max_folders: MAX_READ_ROOTS,
        })
    }

    /// The canonical folders a session of `workspace_id` reads: the active
    /// ones (none while the policy turns local work off).
    #[must_use]
    pub fn read_roots(&self, workspace_id: &str, policy: &LocalWorkPolicy) -> Vec<PathBuf> {
        self.folders(workspace_id, policy)
            .map(|status| {
                status
                    .folders
                    .into_iter()
                    .filter(|folder| folder.active)
                    .map(|folder| PathBuf::from(folder.path))
                    .collect()
            })
            .unwrap_or_default()
    }

    /// Every folder's list that holds a folder (IPC
    /// `additional_folders_list`).
    ///
    /// # Errors
    ///
    /// `storage`.
    pub fn folders_list(&self, policy: &LocalWorkPolicy) -> Result<Vec<FoldersEntry>, Refusal> {
        let all = self
            .workspaces
            .list()
            .map_err(|e| Refusal::new("storage", e.to_string()))?;
        Ok(all
            .into_iter()
            .filter(|workspace| workspace.parent_id.is_none())
            .filter_map(|workspace| {
                let status = self.folders(&workspace.id, policy).ok()?;
                (!status.folders.is_empty()).then(|| FoldersEntry {
                    workspace_id: workspace.id.clone(),
                    name: workspace.name.clone(),
                    path: workspace.path.clone(),
                    folders: status.folders,
                    allowed_by_policy: status.allowed_by_policy,
                })
            })
            .collect())
    }

    /// The root folder whose list `workspace_id` may change, under `policy`.
    fn editable_owner(
        &self,
        workspace_id: &str,
        policy: &LocalWorkPolicy,
    ) -> Result<Workspace, Refusal> {
        if !policy.allowed {
            return Err(not_allowed());
        }
        let workspace = self.workspace(workspace_id)?;
        if workspace.parent_id.is_some() {
            return Err(refused(
                "A task worktree uses its folder's additional folders; add them to that folder.",
            ));
        }
        Ok(workspace)
    }

    /// Whether the person may add a folder to `workspace_id` now (before
    /// the host opens the picker).
    ///
    /// # Errors
    ///
    /// `folders_not_allowed`, `folder_refused` (a task worktree),
    /// `too_many_folders`, `workspace_unknown`.
    pub fn can_add_folder(
        &self,
        workspace_id: &str,
        policy: &LocalWorkPolicy,
    ) -> Result<(), Refusal> {
        let owner = self.editable_owner(workspace_id, policy)?;
        if self
            .checked_folders(&owner)
            .is_some_and(|record| record.folders.len() >= MAX_READ_ROOTS)
        {
            return Err(too_many());
        }
        Ok(())
    }

    /// The native picker returned `picked` for `workspace_id`: check it and
    /// keep it for [`Self::folder_add`] (IPC `additional_folder_pick`).
    ///
    /// # Errors
    ///
    /// `folders_not_allowed`, `folder_refused`, `too_many_folders`,
    /// `workspace_unknown`.
    pub fn folder_picked(
        &self,
        workspace_id: &str,
        policy: &LocalWorkPolicy,
        picked: &Path,
    ) -> Result<FolderPick, Refusal> {
        let owner = self.editable_owner(workspace_id, policy)?;
        let canonical = elitea_local_tools::sys::canonicalize(picked)
            .map(|path| without_data_volume(&path))
            .map_err(|_| refused("The folder cannot be found."))?;
        if let Some(refusal) = self.folder_refusal(&owner, &canonical) {
            return Err(refusal);
        }
        let record = self.checked_folders(&owner);
        if record.as_ref().map_or(0, |record| record.folders.len()) >= MAX_READ_ROOTS {
            return Err(too_many());
        }
        if let Some(refusal) = Self::folder_conflict(record.as_ref(), &canonical)
            .or_else(|| Self::folder_too_large(&canonical))
        {
            return Err(refusal);
        }
        let token = uuid::Uuid::new_v4().to_string();
        let mut pending = self.picks.lock().map_err(|_| poisoned())?;
        pending.retain(|_, pick| pick.at.elapsed() < PICK_TTL);
        pending.insert(
            token.clone(),
            Pick {
                workspace_id: workspace_id.to_owned(),
                path: canonical.clone(),
                at: Instant::now(),
            },
        );
        Ok(FolderPick {
            token,
            path: canonical.display().to_string(),
            confirmation_version: FOLDERS_CONFIRMATION_VERSION,
        })
    }

    /// Add the folder `token` holds, after the person confirmed the text of
    /// `confirmation_version` (IPC `additional_folder_add`). The token is
    /// used up, whatever the answer.
    ///
    /// # Errors
    ///
    /// `pick_expired` (no such pick, another folder's, or older than
    /// [`PICK_TTL`]), `confirmation_outdated`, `folders_not_allowed`,
    /// `folder_refused`, `too_many_folders`, `storage`.
    pub fn folder_add(
        &self,
        workspace_id: &str,
        policy: &LocalWorkPolicy,
        token: &str,
        confirmation_version: u32,
    ) -> Result<AdditionalFolders, Refusal> {
        let pick = self
            .picks
            .lock()
            .map_err(|_| poisoned())?
            .remove(token)
            .filter(|pick| pick.workspace_id == workspace_id && pick.at.elapsed() < PICK_TTL)
            .ok_or_else(|| {
                Refusal::new(
                    "pick_expired",
                    "Choose the folder again: that choice is no longer valid.",
                )
            })?;
        if confirmation_version != FOLDERS_CONFIRMATION_VERSION {
            return Err(Refusal::new(
                "confirmation_outdated",
                "The confirmation you saw is out of date; read it again.",
            ));
        }
        let owner = self.editable_owner(workspace_id, policy)?;
        // Checked again: the folder may have changed since it was picked.
        let canonical = elitea_local_tools::sys::canonicalize(&pick.path)
            .ok()
            .map(|path| without_data_volume(&path))
            .filter(|canonical| *canonical == pick.path)
            .ok_or_else(|| refused("The folder moved since you chose it; choose it again."))?;
        if let Some(refusal) = self
            .folder_refusal(&owner, &canonical)
            .or_else(|| Self::folder_too_large(&canonical))
        {
            return Err(refusal);
        }
        let digest =
            path_digest(&canonical).ok_or_else(|| refused("The folder cannot be found."))?;
        let owner_digest = path_digest(Path::new(&owner.path))
            .ok_or_else(|| Refusal::new("workspace_unknown", "That workspace is not open."))?;
        let path = canonical.display().to_string();
        self.change_folders(&owner, |record| {
            if record.workspace_id != owner.id || record.path_sha256 != owner_digest {
                *record = FoldersRecord::empty(&owner.id, &owner_digest);
            }
            record.cleared = None;
            if record.folders.iter().any(|grant| grant.path == path) {
                return Ok(());
            }
            if record.folders.len() >= MAX_READ_ROOTS {
                return Err(too_many());
            }
            if let Some(refusal) = Self::folder_conflict(Some(record), &canonical) {
                return Err(refusal);
            }
            record.folders.push(Grant {
                path: path.clone(),
                path_sha256: digest.clone(),
                added_at: now(),
                confirmation_version,
            });
            Ok(())
        })?;
        self.folders(workspace_id, policy)
    }

    /// Remove `path` from `workspace_id`'s list (IPC
    /// `additional_folder_remove`); removing what is not there changes
    /// nothing. Allowed under every policy: it only takes access away.
    ///
    /// # Errors
    ///
    /// `folder_refused` (a task worktree), `workspace_unknown`, `storage`.
    pub fn folder_remove(
        &self,
        workspace_id: &str,
        policy: &LocalWorkPolicy,
        path: &str,
    ) -> Result<AdditionalFolders, Refusal> {
        let workspace = self.workspace(workspace_id)?;
        if workspace.parent_id.is_some() {
            return Err(refused(
                "A task worktree uses its folder's additional folders; change them in that folder.",
            ));
        }
        if self
            .checked_folders(&workspace)
            .is_some_and(|record| record.folders.iter().any(|grant| grant.path == path))
        {
            self.change_folders(&workspace, |record| {
                record.folders.retain(|grant| grant.path != path);
                Ok(())
            })?;
        }
        self.folders(workspace_id, policy)
    }

    /// Change `owner`'s list under the lock, write it and its ledger line,
    /// and tell the listeners.
    fn change_folders(
        &self,
        owner: &Workspace,
        change: impl FnOnce(&mut FoldersRecord) -> Result<(), Refusal>,
    ) -> Result<(), Refusal> {
        let mut changes = Vec::new();
        {
            let _guard = self.lock.lock().map_err(|_| poisoned())?;
            if let Err(file) = self.verify() {
                self.suspend_all(&file);
                changes.push(TrustChange::Tamper(file));
                changes.push(TrustChange::Changed(None));
            }
            let digest = path_digest(Path::new(&owner.path)).unwrap_or_default();
            let mut record = self
                .folders_record(owner)
                .unwrap_or_else(|| FoldersRecord::empty(&owner.id, &digest));
            change(&mut record)?;
            self.write_folders(&record)?;
        }
        changes.push(TrustChange::Changed(Some(owner.id.clone())));
        finish(self, changes, None);
        Ok(())
    }

    /// Write `record` and its ledger line (the caller holds the lock).
    pub(super) fn write_folders(&self, record: &FoldersRecord) -> Result<(), Refusal> {
        let bytes = serde_json::to_vec_pretty(record)
            .map_err(|e| Refusal::new("storage", e.to_string()))?;
        crate::rules::write_private(&self.folders_path(&record.workspace_id), &bytes)
            .map_err(|e| Refusal::new("storage", e.to_string()))?;
        self.append(&Entry {
            at: now(),
            event: FOLDERS_EVENT.to_owned(),
            workspace_id: record.workspace_id.clone(),
            path_sha256: record.path_sha256.clone(),
            by: None,
            record_sha256: Some(sha256_hex(&bytes)),
            prev: String::new(),
        })
    }

    /// Check every list against the ledger's last `folders` line for its
    /// folder (`named`). `Err`: the file found tampered with.
    pub(super) fn verify_folders(
        &self,
        all: &[Workspace],
        named: &HashMap<String, Option<String>>,
    ) -> Result<(), String> {
        for workspace in all {
            let path = self.folders_path(&workspace.id);
            let expected = named.get(&workspace.id).cloned().flatten();
            match crate::rules::read_private(&path) {
                Ok(None) => {}
                Ok(Some(bytes)) if expected.as_deref() == Some(&sha256_hex(&bytes)) => {}
                _ => return Err(format!("workspaces/{}/{FOLDERS_RECORD}", workspace.id)),
            }
        }
        Ok(())
    }

    /// Tampering found in `file`: every list still there is written again,
    /// empty and cleared, under the new ledger (the caller holds the lock).
    pub(super) fn clear_all_folders(&self, all: &[Workspace], file: &str) {
        for workspace in all {
            let path = self.folders_path(&workspace.id);
            if !matches!(std::fs::symlink_metadata(&path), Ok(meta) if !meta.file_type().is_symlink())
            {
                let _ = std::fs::remove_file(&path);
                continue;
            }
            let digest = path_digest(Path::new(&workspace.path)).unwrap_or_default();
            let mut record = FoldersRecord::empty(&workspace.id, &digest);
            record.cleared = Some(Suspension {
                by: SuspendedBy::Tamper,
                at: now(),
                file: Some(file.to_owned()),
            });
            if self.write_folders(&record).is_err() {
                let _ = std::fs::remove_file(&path);
            }
        }
    }
}

impl FoldersRecord {
    fn empty(workspace_id: &str, path_sha256: &str) -> Self {
        Self {
            version: 1,
            workspace_id: workspace_id.to_owned(),
            path_sha256: path_sha256.to_owned(),
            folders: Vec::new(),
            cleared: None,
        }
    }
}

fn too_many() -> Refusal {
    Refusal::new(
        "too_many_folders",
        format!("A folder can have at most {MAX_READ_ROOTS} additional folders; remove one first."),
    )
}

#[cfg(test)]
mod tests;
