//! Additional folders: the two-step consent, the refusals, the private file
//! and its ledger, tampering, the policy, worktrees inheriting their
//! folder's list.

use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex};

use elitea_local_tools::policy::{LocalWorkPolicy, SandboxMode};

#[cfg(unix)]
use super::Inactive;
use super::{FOLDERS_CONFIRMATION_VERSION, FOLDERS_RECORD};
use crate::trust::{CONFIRMATION_VERSION, SuspendedBy, TrustChange, TrustState, TrustStore};
use crate::workspaces::WorkspaceStore;

fn local_work() -> LocalWorkPolicy {
    LocalWorkPolicy {
        allowed: true,
        shell: true,
        network: true,
        max_sandbox_mode: SandboxMode::FullAccess,
        folder_trust: true,
        ..LocalWorkPolicy::default()
    }
}

struct Fixture {
    dir: tempfile::TempDir,
    workspaces: Arc<WorkspaceStore>,
    store: Arc<TrustStore>,
    changes: Arc<Mutex<Vec<TrustChange>>>,
}

fn fixture() -> Fixture {
    let dir = tempfile::tempdir().expect("dir");
    let workspaces = Arc::new(WorkspaceStore::new(dir.path().join("data")));
    let store = TrustStore::new(
        workspaces.clone(),
        Some(dir.path().join("config").join("rules.json")),
        vec![dir.path().join("data")],
    );
    store.set_policy_known(true);
    let changes = Arc::new(Mutex::new(Vec::new()));
    let seen = changes.clone();
    store.on_change(move |change| seen.lock().expect("lock").push(change));
    Fixture {
        dir,
        workspaces,
        store,
        changes,
    }
}

impl Fixture {
    fn folder(&self, name: &str) -> String {
        let path = self.dir.path().join(name);
        std::fs::create_dir_all(&path).expect("folder");
        self.workspaces.add(&path).expect("add").id
    }

    fn outside(&self, name: &str) -> PathBuf {
        let path = self.dir.path().join(name);
        std::fs::create_dir_all(&path).expect("outside");
        elitea_local_tools::sys::canonicalize(path).expect("canonical")
    }

    /// Pick `path` and confirm it.
    fn add(&self, id: &str, path: &Path) -> super::AdditionalFolders {
        let policy = local_work();
        let pick = self.store.folder_picked(id, &policy, path).expect("picked");
        self.store
            .folder_add(id, &policy, &pick.token, pick.confirmation_version)
            .expect("added")
    }

    fn record(&self, id: &str) -> PathBuf {
        self.workspaces.data_dir(id).join(FOLDERS_RECORD)
    }
}

#[test]
fn a_folder_is_added_only_with_its_pick_and_persists() {
    let f = fixture();
    let id = f.folder("repo");
    let specs = f.outside("specs");
    let policy = local_work();
    assert!(
        f.store
            .folders(&id, &policy)
            .expect("status")
            .folders
            .is_empty()
    );

    let pick = f.store.folder_picked(&id, &policy, &specs).expect("picked");
    assert_eq!(pick.path, specs.display().to_string());
    // Nothing is added before the confirmation.
    assert!(f.store.read_roots(&id, &policy).is_empty());
    let status = f
        .store
        .folder_add(&id, &policy, &pick.token, FOLDERS_CONFIRMATION_VERSION)
        .expect("added");
    assert_eq!(status.folders.len(), 1);
    assert!(status.folders[0].active);
    assert!(status.editable);
    assert_eq!(f.store.read_roots(&id, &policy), vec![specs.clone()]);
    assert!(
        f.changes
            .lock()
            .expect("lock")
            .contains(&TrustChange::Changed(Some(id.clone())))
    );

    // The token is used up.
    let again = f
        .store
        .folder_add(&id, &policy, &pick.token, FOLDERS_CONFIRMATION_VERSION)
        .expect_err("used");
    assert_eq!(again.code, "pick_expired");

    // A new store over the same files (an app restart) reads it back.
    let reopened = TrustStore::new(f.workspaces.clone(), None, vec![f.dir.path().join("data")]);
    assert_eq!(reopened.read_roots(&id, &policy), vec![specs]);
}

#[test]
fn a_pick_is_bound_to_its_folder_and_its_confirmation() {
    let f = fixture();
    let one = f.folder("one");
    let two = f.folder("two");
    let specs = f.outside("specs");
    let policy = local_work();
    let pick = f
        .store
        .folder_picked(&one, &policy, &specs)
        .expect("picked");
    let other = f
        .store
        .folder_add(&two, &policy, &pick.token, FOLDERS_CONFIRMATION_VERSION)
        .expect_err("another folder's pick");
    assert_eq!(other.code, "pick_expired");
    // A token the webview made up adds nothing.
    let forged = f
        .store
        .folder_add(&one, &policy, "not-a-token", FOLDERS_CONFIRMATION_VERSION)
        .expect_err("forged");
    assert_eq!(forged.code, "pick_expired");

    let pick = f
        .store
        .folder_picked(&one, &policy, &specs)
        .expect("picked");
    let outdated = f
        .store
        .folder_add(&one, &policy, &pick.token, FOLDERS_CONFIRMATION_VERSION + 1)
        .expect_err("outdated");
    assert_eq!(outdated.code, "confirmation_outdated");
    assert!(f.store.read_roots(&one, &policy).is_empty());
}

#[test]
fn refused_folders() {
    let f = fixture();
    let id = f.folder("repo");
    let policy = local_work();
    let repo = elitea_local_tools::sys::canonicalize(f.dir.path().join("repo")).expect("repo");
    std::fs::create_dir_all(repo.join("sub")).expect("sub");
    std::fs::write(f.dir.path().join("file.txt"), "x").expect("file");
    let refused = |path: &Path| {
        f.store
            .folder_picked(&id, &policy, path)
            .expect_err("refused")
            .code
    };
    assert_eq!(refused(Path::new("/")), "folder_refused");
    if let Some(home) = std::env::home_dir() {
        assert_eq!(refused(&home), "folder_refused");
    }
    // The app's own data, a folder holding it, the folder itself and a
    // folder inside it, a file, a path that does not exist.
    assert_eq!(refused(&f.dir.path().join("data")), "folder_refused");
    assert_eq!(refused(f.dir.path()), "folder_refused");
    assert_eq!(refused(&repo), "folder_refused");
    assert_eq!(refused(&repo.join("sub")), "folder_refused");
    assert_eq!(refused(&repo.join("sub/../sub")), "folder_refused");
    assert_eq!(refused(&f.dir.path().join("file.txt")), "folder_refused");
    assert_eq!(refused(&f.dir.path().join("missing")), "folder_refused");
}

#[test]
fn a_folder_around_this_folder_or_another_added_folder_is_refused() {
    let f = fixture();
    std::fs::create_dir_all(f.dir.path().join("projects")).expect("projects");
    let id = f.folder("projects/repo");
    let policy = local_work();
    let refused = |path: &Path| {
        f.store
            .folder_picked(&id, &policy, path)
            .expect_err("refused")
            .message
    };
    // Its files would have that folder's rules, not this folder's.
    let projects = f.outside("projects");
    assert!(refused(&projects).contains("holds this folder"));

    let outer = f.outside("outer");
    let specs = f.outside("outer/specs");
    std::fs::create_dir_all(specs.join("sub")).expect("sub");
    f.add(&id, &specs);
    assert!(refused(&outer).contains("already added"));
    assert!(refused(&specs.join("sub")).contains("already added"));
    // The same folder again changes nothing.
    assert_eq!(f.add(&id, &specs).folders.len(), 1);
}

#[cfg(target_os = "macos")]
#[test]
fn the_data_volume_spelling_is_refused_and_stored_as_the_same_path() {
    let f = fixture();
    let id = f.folder("repo");
    let policy = local_work();
    let data = |path: &Path| PathBuf::from(format!("/System/Volumes/Data{}", path.display()));
    let repo = elitea_local_tools::sys::canonicalize(f.dir.path().join("repo")).expect("repo");
    let inside = f
        .store
        .folder_picked(&id, &policy, &data(&repo))
        .expect_err("the folder itself");
    assert_eq!(inside.code, "folder_refused");
    let specs = f.outside("specs");
    let status = f.add(&id, &data(&specs));
    assert_eq!(status.folders[0].path, specs.display().to_string());
    assert!(status.folders[0].active);
}

#[cfg(unix)]
#[test]
fn a_link_is_resolved_and_the_folder_moving_makes_it_inactive() {
    let f = fixture();
    let id = f.folder("repo");
    let specs = f.outside("specs");
    let link = f.dir.path().join("specs-link");
    std::os::unix::fs::symlink(&specs, &link).expect("link");
    let status = f.add(&id, &link);
    assert_eq!(status.folders[0].path, specs.display().to_string());

    // The folder replaced by another at the same path.
    std::fs::rename(&specs, f.dir.path().join("specs-old")).expect("moved");
    let policy = local_work();
    let status = f.store.folders(&id, &policy).expect("status");
    assert_eq!(status.folders[0].inactive_reason, Some(Inactive::Missing));
    std::fs::create_dir(&specs).expect("replaced");
    let status = f.store.folders(&id, &policy).expect("status");
    // A new directory at the same path has the same canonical path: it is
    // the folder the person chose by name.
    assert!(status.folders[0].active);
    // A link swapped in at the path points elsewhere.
    std::fs::remove_dir(&specs).expect("removed");
    std::os::unix::fs::symlink(f.outside("elsewhere"), &specs).expect("swap");
    let status = f.store.folders(&id, &policy).expect("status");
    assert_eq!(status.folders[0].inactive_reason, Some(Inactive::Moved));
    assert!(f.store.read_roots(&id, &policy).is_empty());
}

#[cfg(unix)]
#[test]
fn the_list_is_private_and_the_ledger_holds_digests_only() {
    use std::os::unix::fs::PermissionsExt as _;
    let f = fixture();
    let id = f.folder("repo");
    let specs = f.outside("specs");
    f.add(&id, &specs);
    let mode = std::fs::metadata(f.record(&id))
        .expect("record")
        .permissions()
        .mode();
    assert_eq!(mode & 0o777, 0o600);
    let ledger = std::fs::read_to_string(f.store.ledger_path()).expect("ledger");
    assert!(ledger.contains("\"event\":\"folders\""), "{ledger}");
    assert!(!ledger.contains("specs"), "{ledger}");
}

#[test]
fn tampering_clears_every_list_and_suspends_trust() {
    let f = fixture();
    let one = f.folder("one");
    let two = f.folder("two");
    let policy = local_work();
    f.store
        .grant(&one, &policy, CONFIRMATION_VERSION, false)
        .expect("trusted");
    f.add(&one, &f.outside("a"));
    f.add(&two, &f.outside("b"));

    // Someone adds a folder by hand.
    let path = f.record(&two);
    let text = std::fs::read_to_string(&path).expect("record");
    let edited = text.replace("\"folders\": [", "\"folders\": [{\"path\": \"/\", \"path_sha256\": \"x\", \"added_at\": \"now\", \"confirmation_version\": 1},");
    assert_ne!(edited, text);
    crate::rules::write_private(&path, edited.as_bytes()).expect("write");

    for id in [&one, &two] {
        let status = f.store.folders(id, &policy).expect("status");
        assert!(status.folders.is_empty(), "{id}");
        assert_eq!(status.cleared_by, Some(SuspendedBy::Tamper), "{id}");
        assert!(f.store.read_roots(id, &policy).is_empty());
    }
    let trust = f.store.status(&one, &policy).expect("trust");
    assert_eq!(trust.state, TrustState::Suspended);
    assert_eq!(trust.suspended_by, Some(SuspendedBy::Tamper));

    // The person adds a folder again: the list is in use and clean.
    let status = f.add(&two, &f.outside("b"));
    assert_eq!(status.cleared_by, None);
    assert_eq!(status.folders.len(), 1);

    // A list with no ledger line is tampering too.
    std::fs::remove_file(f.store.ledger_path()).expect("ledger removed");
    assert!(f.store.read_roots(&two, &policy).is_empty());
}

#[test]
fn the_policy_turns_lists_off_and_only_removing_is_allowed() {
    let f = fixture();
    let id = f.folder("repo");
    let specs = f.outside("specs");
    f.add(&id, &specs);
    let off = LocalWorkPolicy::default();
    let status = f.store.folders(&id, &off).expect("status");
    assert!(!status.allowed_by_policy && !status.editable);
    assert!(!status.folders[0].active);
    assert!(f.store.read_roots(&id, &off).is_empty());
    assert_eq!(
        f.store.can_add_folder(&id, &off).expect_err("off").code,
        "folders_not_allowed"
    );
    assert_eq!(
        f.store
            .folder_picked(&id, &off, &f.outside("more"))
            .expect_err("off")
            .code,
        "folders_not_allowed"
    );
    let removed = f
        .store
        .folder_remove(&id, &off, &specs.display().to_string())
        .expect("removed");
    assert!(removed.folders.is_empty());
    // Back on, nothing returns by itself.
    assert!(f.store.read_roots(&id, &local_work()).is_empty());
}

#[test]
fn a_worktree_has_its_folders_list_and_cannot_change_it() {
    let f = fixture();
    let parent = f.folder("repo");
    let tree = f.dir.path().join("trees").join("t1");
    std::fs::create_dir_all(&tree).expect("tree");
    let child = f
        .workspaces
        .add_worktree(&parent, &tree, "thread-1", "task/t1")
        .expect("worktree")
        .id;
    let specs = f.outside("specs");
    f.add(&parent, &specs);
    let policy = local_work();
    let status = f.store.folders(&child, &policy).expect("status");
    assert_eq!(status.inherited_from.as_deref(), Some(parent.as_str()));
    assert!(!status.editable);
    assert_eq!(f.store.read_roots(&child, &policy), vec![specs.clone()]);
    assert_eq!(
        f.store
            .can_add_folder(&child, &policy)
            .expect_err("worktree")
            .code,
        "folder_refused"
    );
    assert_eq!(
        f.store
            .folder_remove(&child, &policy, &specs.display().to_string())
            .expect_err("worktree")
            .code,
        "folder_refused"
    );
    // The folders list names the root folder only.
    let list = f.store.folders_list(&policy).expect("list");
    assert_eq!(list.len(), 1);
    assert_eq!(list[0].workspace_id, parent);
}

#[test]
fn a_list_is_capped() {
    let f = fixture();
    let id = f.folder("repo");
    for index in 0..elitea_local_tools::read_roots::MAX_READ_ROOTS {
        f.add(&id, &f.outside(&format!("f{index}")));
    }
    let policy = local_work();
    assert_eq!(
        f.store.can_add_folder(&id, &policy).expect_err("full").code,
        "too_many_folders"
    );
}
