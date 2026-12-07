//! Where the device session lives: one owner-only JSON file in the app's
//! config directory, like `~/.aws/credentials` (README, "Security model").
//!
//! `~/Library/Application Support/ai.elitea.desktop/credentials.json` on
//! macOS, `$XDG_CONFIG_HOME/ai.elitea.desktop/` on Linux,
//! `%APPDATA%\ai.elitea.desktop\` on Windows. It replaced the OS keychain: a
//! debug or ad-hoc-signed build gets a new code identity on every build, and
//! macOS asked for the login password on every keychain read. The old
//! keychain item is never read (reading it is what prompts); people sign in
//! once more.
//!
//! The file holds named slots (`device-session`, `pending-revoke`, and on a
//! signed release build `assembler-key`, the device's assembler key,
//! src/assembler_key.rs), each the raw value the slot's owner wrote. The app serves its reads from memory
//! after the first; every change is written through.
//!
//! Two processes share it: the app and the ACP agent (`elitea-desktop
//! --acp`, src/acp), and either may rotate the refresh token. So every
//! change is a read-modify-write of the FILE (never of a cached copy) under
//! an exclusive advisory lock (`std::fs::File::lock`) on `.credentials.lock`
//! beside it, and a refresh holds that lock from reading the session to
//! storing its rotation ([`SecretStore::lock_exclusive`]): one process
//! refreshes at a time, and the other then reads the rotated token instead
//! of spending the used one. Taking the lock also drops the app's cached
//! copy. The lock is held per process and counted, so a write made while
//! the refresh holds it does not wait on itself.
//!
//! Protection, on Unix: the directory is `0700`; the file is created `0600`
//! from the start (a temp file opened with that mode, never a chmod after a
//! write), filled, fsynced and renamed over the old one in the same
//! directory, then the directory is fsynced.
//!
//! A file we own that only group or others can READ (a backup restore that
//! lost the mode) is narrowed to `0600` and read, with a warning: nobody else
//! could have written it. A file that is a symlink, is not a regular file,
//! belongs to another user, or is WRITABLE by group or others is never read
//! and never written over (an error naming Help ▸ Run Diagnostics…, and a
//! warning in the log): its contents may not be ours, and it may not be ours
//! to replace. The Doctor (`doctor.rs`) offers to move it aside, after which
//! sign-in works again. Its contents are never logged.

use std::collections::BTreeMap;
use std::fs;
use std::io::Write as _;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex};

use crate::error::HostError;
use crate::store::{SecretStore, StoreLock};

pub const FILE_NAME: &str = "credentials.json";
/// The advisory lock file beside [`FILE_NAME`]. Never the credentials file
/// itself: a write replaces that by a rename, which a lock would not follow.
pub const LOCK_FILE_NAME: &str = ".credentials.lock";

type Slots = BTreeMap<String, String>;

pub struct CredentialsFile {
    dir: PathBuf,
    /// `None` until the first access reads the file.
    cache: Mutex<Option<Slots>>,
    /// Read the file at every access, never from `cache`: the ACP agent
    /// (src/acp) runs beside the app, which may rotate the refresh token
    /// at any time.
    reread: bool,
    /// This process's hold on the cross-process lock.
    lock: Mutex<ProcessLock>,
}

/// The lock file, open and locked while `holders` is above zero.
#[derive(Default)]
struct ProcessLock {
    file: Option<fs::File>,
    holders: usize,
}

/// One hold on the cross-process lock; the last one dropped unlocks it.
pub struct FileLock {
    file: Arc<CredentialsFile>,
}

impl Drop for FileLock {
    fn drop(&mut self) {
        let mut state = self
            .file
            .lock
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        state.holders = state.holders.saturating_sub(1);
        if state.holders == 0 {
            // Closing the descriptor releases the lock.
            state.file = None;
        }
    }
}

fn refuse(path: &Path, why: &str) -> HostError {
    log::warn!("refusing the credentials file {}: {why}", path.display());
    HostError::Credentials(format!(
        "{} {why}; open Help › Run Diagnostics… to repair it",
        path.display()
    ))
}

fn io_error(what: &str, error: &std::io::Error) -> HostError {
    HostError::Credentials(format!("{what}: {error}"))
}

impl CredentialsFile {
    #[must_use]
    pub fn new(dir: PathBuf) -> Arc<Self> {
        Arc::new(Self {
            dir,
            cache: Mutex::new(None),
            reread: false,
            lock: Mutex::new(ProcessLock::default()),
        })
    }

    /// The file read again at every access (a second process beside the app).
    #[must_use]
    pub fn rereading(dir: PathBuf) -> Arc<Self> {
        Arc::new(Self {
            dir,
            cache: Mutex::new(None),
            reread: true,
            lock: Mutex::new(ProcessLock::default()),
        })
    }

    #[must_use]
    pub fn path(&self) -> PathBuf {
        self.dir.join(FILE_NAME)
    }

    /// One named slot of this file, as a [`SecretStore`].
    #[must_use]
    pub fn slot(self: &Arc<Self>, name: &'static str) -> FileSlot {
        FileSlot {
            file: self.clone(),
            name,
        }
    }

    fn read(&self) -> Result<Slots, ReadError> {
        let path = self.path();
        let meta = match fs::symlink_metadata(&path) {
            Ok(meta) => meta,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(Slots::new()),
            Err(e) => {
                return Err(ReadError::Io(io_error(
                    "could not inspect the credentials file",
                    &e,
                )));
            }
        };
        if meta.file_type().is_symlink() {
            return Err(ReadError::Untrusted(refuse(&path, "is a symbolic link")));
        }
        if !meta.is_file() {
            return Err(ReadError::Untrusted(refuse(&path, "is not a regular file")));
        }
        let mut file = open_no_follow(&path)
            .map_err(|e| ReadError::Io(io_error("could not read the credentials file", &e)))?;
        // Checked again on the open descriptor, so a swap between the
        // `symlink_metadata` above and the open cannot slip a file past.
        trust_open_file(&path, &file)?;
        let mut raw = String::new();
        std::io::Read::read_to_string(&mut file, &mut raw)
            .map_err(|e| ReadError::Io(io_error("could not read the credentials file", &e)))?;
        // A damaged file must not wedge sign-in: it reads as signed out (and
        // is replaced on the next sign-in).
        Ok(serde_json::from_str(&raw).unwrap_or_else(|_| {
            log::warn!("the credentials file does not parse; treating it as empty");
            Slots::new()
        }))
    }

    fn write(&self, slots: &Slots) -> Result<(), HostError> {
        let path = self.path();
        create_private_dir(&self.dir)?;
        if slots.is_empty() {
            return match fs::remove_file(&path) {
                Ok(()) => sync_dir(&self.dir),
                Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(()),
                Err(e) => Err(io_error("could not delete the credentials file", &e)),
            };
        }
        let body = serde_json::to_vec(slots).map_err(|e| HostError::Internal(e.to_string()))?;
        let temp = self.dir.join(format!(
            ".{FILE_NAME}.{}.tmp",
            uuid::Uuid::new_v4().simple()
        ));
        let written = (|| {
            let mut file = create_private_file(&temp)?;
            file.write_all(&body)?;
            file.sync_all()?;
            fs::rename(&temp, &path)
        })();
        if let Err(e) = written {
            let _ = fs::remove_file(&temp);
            return Err(io_error("could not write the credentials file", &e));
        }
        sync_dir(&self.dir)
    }

    /// Take the cross-process lock (blocking while another process holds
    /// it). Taken afresh, it drops the cached copy: the other process may
    /// have changed the file meanwhile.
    ///
    /// # Errors
    ///
    /// The directory or the lock file cannot be created, opened or locked.
    pub fn hold(self: &Arc<Self>) -> Result<FileLock, HostError> {
        let fresh = {
            let mut state = self
                .lock
                .lock()
                .map_err(|_| HostError::Internal("credentials lock poisoned".into()))?;
            let fresh = state.holders == 0;
            if fresh {
                create_private_dir(&self.dir)?;
                let file = open_lock_file(&self.dir.join(LOCK_FILE_NAME))
                    .map_err(|e| io_error("could not open the credentials lock", &e))?;
                file.lock()
                    .map_err(|e| io_error("could not lock the credentials file", &e))?;
                state.file = Some(file);
            }
            state.holders += 1;
            fresh
        };
        if fresh {
            self.forget_cache();
        }
        Ok(FileLock { file: self.clone() })
    }

    /// One slot's value: from memory once read (unless `reread`), else read
    /// under the lock.
    fn load(self: &Arc<Self>, name: &str) -> Result<Option<String>, HostError> {
        if !self.reread {
            let cache = self
                .cache
                .lock()
                .map_err(|_| HostError::Internal("credentials lock poisoned".into()))?;
            if let Some(slots) = cache.as_ref() {
                return Ok(slots.get(name).cloned());
            }
        }
        self.update(|slots| (slots.get(name).cloned(), false))
    }

    /// Run `change` on the slots the FILE holds now, under the cross-process
    /// lock; when it reports a change, write the result through. The cache
    /// is only updated once the write succeeded.
    fn update<T>(
        self: &Arc<Self>,
        change: impl FnOnce(&mut Slots) -> (T, bool),
    ) -> Result<T, HostError> {
        // Declared first so it is dropped last, after the cache guard.
        let _held = self.hold()?;
        let mut cache = self
            .cache
            .lock()
            .map_err(|_| HostError::Internal("credentials lock poisoned".into()))?;
        let mut slots = self.read()?;
        let (value, changed) = change(&mut slots);
        if changed {
            self.write(&slots)?;
        }
        *cache = Some(slots);
        Ok(value)
    }

    /// Read the file again on next use (the Doctor moved or repaired it).
    pub fn forget_cache(&self) {
        *self
            .cache
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner) = None;
    }
}

/// Why the file could not be read: `Untrusted` is a file whose contents may
/// not be ours (the Doctor moves it aside), `Io` anything else.
enum ReadError {
    Untrusted(HostError),
    Io(HostError),
}

impl From<ReadError> for HostError {
    fn from(error: ReadError) -> Self {
        match error {
            ReadError::Untrusted(e) | ReadError::Io(e) => e,
        }
    }
}

/// The ownership and mode rules (module docs) on an open descriptor: a file
/// another user owns, or one group or others can write, is untrusted; one
/// they can only read is narrowed to `0600` (a backup restore loses modes).
fn trust_open_file(path: &Path, file: &fs::File) -> Result<(), ReadError> {
    let meta = file
        .metadata()
        .map_err(|e| ReadError::Io(io_error("could not inspect the credentials file", &e)))?;
    if !meta.is_file() {
        return Err(ReadError::Untrusted(refuse(path, "is not a regular file")));
    }
    #[cfg(unix)]
    {
        use std::os::unix::fs::{MetadataExt as _, PermissionsExt as _};
        if meta.uid() != rustix::process::geteuid().as_raw() {
            return Err(ReadError::Untrusted(refuse(
                path,
                "belongs to another user",
            )));
        }
        if meta.mode() & 0o022 != 0 {
            return Err(ReadError::Untrusted(refuse(
                path,
                "is writable by other users",
            )));
        }
        if meta.mode() & 0o077 != 0 {
            log::warn!(
                "the credentials file {} was readable by other users; restricting it to 0600",
                path.display()
            );
            file.set_permissions(fs::Permissions::from_mode(0o600))
                .map_err(|e| {
                    ReadError::Io(io_error("could not restrict the credentials file", &e))
                })?;
        }
    }
    #[cfg(not(unix))]
    let _ = path;
    Ok(())
}

pub(crate) fn open_no_follow(path: &Path) -> std::io::Result<fs::File> {
    let mut options = fs::OpenOptions::new();
    options.read(true);
    no_follow(&mut options);
    options.open(path)
}

/// The lock file: created owner-only when absent, never through a symlink.
fn open_lock_file(path: &Path) -> std::io::Result<fs::File> {
    let mut options = fs::OpenOptions::new();
    options.read(true).write(true).create(true).truncate(false);
    owner_only(&mut options);
    no_follow(&mut options);
    options.open(path)
}

pub(crate) fn create_private_file(path: &Path) -> std::io::Result<fs::File> {
    let mut options = fs::OpenOptions::new();
    options.write(true).create_new(true);
    owner_only(&mut options);
    no_follow(&mut options);
    options.open(path)
}

/// Never through a symlink: `O_NOFOLLOW` on Unix; on Windows the link
/// itself is opened (a reparse point), which is then not a regular file.
fn no_follow(options: &mut fs::OpenOptions) {
    use elitea_local_tools::sys::os::OpenOptionsExt as _;
    options.custom_flags(
        elitea_local_tools::sys::fs::OFlags::NOFOLLOW
            .bits()
            .cast_signed(),
    );
}

/// `0600` on Unix; Windows keeps the profile's owner-only ACL.
fn owner_only(options: &mut fs::OpenOptions) {
    use elitea_local_tools::sys::os::OpenOptionsExt as _;
    options.mode(0o600);
}

/// Create `dir` (and its parents) owner-only, or narrow an existing one to
/// `0700`; refused when it is a symlink or not a directory. Also used by the
/// thread history (`history.rs`), which lives in the same directory.
pub(crate) fn create_private_dir(dir: &Path) -> Result<(), HostError> {
    let mut builder = fs::DirBuilder::new();
    builder.recursive(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::DirBuilderExt as _;
        builder.mode(0o700);
    }
    builder
        .create(dir)
        .map_err(|e| io_error("could not create the app's private directory", &e))?;
    // An existing directory keeps its mode under `create`: narrow it.
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt as _;
        let meta = fs::symlink_metadata(dir)
            .map_err(|e| io_error("could not inspect the app's private directory", &e))?;
        if meta.file_type().is_symlink() || !meta.is_dir() {
            return Err(refuse(dir, "is not a directory"));
        }
        if meta.permissions().mode() & 0o077 != 0 {
            fs::set_permissions(dir, fs::Permissions::from_mode(0o700))
                .map_err(|e| io_error("could not restrict the app's private directory", &e))?;
        }
    }
    Ok(())
}

fn sync_dir(dir: &Path) -> Result<(), HostError> {
    #[cfg(unix)]
    {
        fs::File::open(dir)
            .and_then(|d| d.sync_all())
            .map_err(|e| io_error("could not sync the credentials directory", &e))?;
    }
    #[cfg(not(unix))]
    let _ = dir;
    Ok(())
}

/// One named slot of the credentials file.
pub struct FileSlot {
    file: Arc<CredentialsFile>,
    name: &'static str,
}

impl SecretStore for FileSlot {
    fn load(&self) -> Result<Option<String>, HostError> {
        self.file.load(self.name)
    }

    fn save(&self, secret: &str) -> Result<(), HostError> {
        self.file.update(|slots| {
            let changed = slots.get(self.name).map(String::as_str) != Some(secret);
            slots.insert(self.name.to_owned(), secret.to_owned());
            ((), changed)
        })
    }

    fn clear(&self) -> Result<(), HostError> {
        self.file
            .update(|slots| ((), slots.remove(self.name).is_some()))
    }

    fn lock_exclusive(&self) -> Result<StoreLock, HostError> {
        Ok(StoreLock::held(self.file.hold()?))
    }
}

#[cfg(all(test, unix))]
mod tests {
    use super::*;

    fn file() -> (tempfile::TempDir, Arc<CredentialsFile>) {
        let root = tempfile::tempdir().unwrap();
        let file = CredentialsFile::new(root.path().join("ai.elitea.desktop"));
        (root, file)
    }

    #[test]
    fn slots_round_trip_and_survive_a_new_launch() {
        let (_root, file) = file();
        let session = file.slot("device-session");
        let pending = file.slot("pending-revoke");
        assert_eq!(session.load().unwrap(), None);
        session.save(r#"{"refresh_token":"r1"}"#).unwrap();
        pending.save("[]").unwrap();
        // A new launch reads what the last one wrote.
        let again = CredentialsFile::new(file.dir.clone());
        assert_eq!(
            again.slot("device-session").load().unwrap().as_deref(),
            Some(r#"{"refresh_token":"r1"}"#)
        );
        assert_eq!(
            again.slot("pending-revoke").load().unwrap().as_deref(),
            Some("[]")
        );
    }

    #[test]
    fn the_file_is_read_once_and_then_served_from_memory() {
        let (_root, file) = file();
        file.slot("device-session").save("s1").unwrap();
        let launch = CredentialsFile::new(file.dir.clone());
        assert_eq!(
            launch.slot("device-session").load().unwrap().as_deref(),
            Some("s1")
        );
        fs::remove_file(file.path()).unwrap();
        assert_eq!(
            launch.slot("device-session").load().unwrap().as_deref(),
            Some("s1")
        );
    }

    #[test]
    fn clearing_every_slot_deletes_the_file() {
        let (_root, file) = file();
        let session = file.slot("device-session");
        let pending = file.slot("pending-revoke");
        session.save("s").unwrap();
        pending.save("p").unwrap();
        session.clear().unwrap();
        assert!(file.path().exists(), "the pending revokes are still kept");
        pending.clear().unwrap();
        assert!(!file.path().exists());
        session.clear().unwrap(); // clearing an absent slot is fine
    }

    #[test]
    fn a_replace_is_atomic_and_leaves_no_temp_file() {
        let (_root, file) = file();
        let session = file.slot("device-session");
        session.save("one").unwrap();
        session.save("two").unwrap();
        let names: Vec<String> = fs::read_dir(&file.dir)
            .unwrap()
            .map(|e| e.unwrap().file_name().to_string_lossy().into_owned())
            .filter(|name| name != LOCK_FILE_NAME)
            .collect();
        assert_eq!(names, [FILE_NAME]);
        let raw = fs::read_to_string(file.path()).unwrap();
        assert_eq!(raw, r#"{"device-session":"two"}"#);
    }

    #[test]
    fn a_damaged_file_reads_as_signed_out() {
        let (_root, file) = file();
        file.slot("device-session").save("s").unwrap();
        fs::write(file.path(), "not json").unwrap();
        let launch = CredentialsFile::new(file.dir.clone());
        assert_eq!(launch.slot("device-session").load().unwrap(), None);
    }

    #[cfg(unix)]
    #[test]
    fn the_directory_and_file_are_owner_only() {
        use std::os::unix::fs::PermissionsExt as _;
        let (_root, file) = file();
        fs::create_dir_all(&file.dir).unwrap();
        fs::set_permissions(&file.dir, fs::Permissions::from_mode(0o755)).unwrap();
        file.slot("device-session").save("s").unwrap();
        let mode = |p: &Path| fs::metadata(p).unwrap().permissions().mode() & 0o777;
        assert_eq!(mode(&file.dir), 0o700);
        assert_eq!(mode(&file.path()), 0o600);
    }

    #[cfg(unix)]
    #[test]
    fn a_symlinked_file_is_refused_and_not_followed() {
        let (root, file) = file();
        fs::create_dir_all(&file.dir).unwrap();
        let target = root.path().join("elsewhere.json");
        fs::write(&target, r#"{"device-session":"planted"}"#).unwrap();
        std::os::unix::fs::symlink(&target, file.path()).unwrap();
        let err = file.slot("device-session").load().unwrap_err();
        assert!(matches!(err, HostError::Credentials(_)), "{err:?}");
        assert!(err.to_string().contains("symbolic link"));
    }

    #[cfg(unix)]
    #[test]
    fn a_file_others_can_only_read_is_narrowed_and_read() {
        use std::os::unix::fs::PermissionsExt as _;
        let (_root, file) = file();
        file.slot("device-session").save("s").unwrap();
        // A backup restore that lost the mode.
        fs::set_permissions(file.path(), fs::Permissions::from_mode(0o644)).unwrap();
        let launch = CredentialsFile::new(file.dir.clone());
        assert_eq!(
            launch.slot("device-session").load().unwrap().as_deref(),
            Some("s")
        );
        let mode = fs::metadata(file.path()).unwrap().permissions().mode() & 0o777;
        assert_eq!(mode, 0o600);
        // And it keeps working: sign-in is not wedged.
        launch.slot("device-session").save("s2").unwrap();
    }

    #[cfg(unix)]
    #[test]
    fn a_file_others_can_write_is_never_read_nor_written_over() {
        use std::os::unix::fs::PermissionsExt as _;
        let (_root, file) = file();
        file.slot("device-session").save("planted?").unwrap();
        fs::set_permissions(file.path(), fs::Permissions::from_mode(0o666)).unwrap();
        let before = fs::read_to_string(file.path()).unwrap();
        let launch = CredentialsFile::new(file.dir.clone());
        let err = launch.slot("device-session").load().unwrap_err();
        assert!(err.to_string().contains("writable by other users"), "{err}");
        // Sign-in and sign-out point to the Doctor rather than overwrite it.
        let err = launch.slot("device-session").save("fresh").unwrap_err();
        assert!(err.to_string().contains("Run Diagnostics"), "{err}");
        assert!(launch.slot("device-session").clear().is_err());
        assert_eq!(fs::read_to_string(file.path()).unwrap(), before);
    }

    #[cfg(unix)]
    #[test]
    fn a_save_never_replaces_a_symlink_or_touches_its_target() {
        let (root, file) = file();
        fs::create_dir_all(&file.dir).unwrap();
        let target = root.path().join("elsewhere.json");
        fs::write(&target, r#"{"device-session":"planted"}"#).unwrap();
        std::os::unix::fs::symlink(&target, file.path()).unwrap();
        assert!(file.slot("device-session").save("mine").is_err());
        assert!(
            fs::symlink_metadata(file.path())
                .unwrap()
                .file_type()
                .is_symlink()
        );
        assert_eq!(
            fs::read_to_string(&target).unwrap(),
            r#"{"device-session":"planted"}"#
        );
    }

    #[test]
    fn a_rereading_file_sees_another_process_rotate_the_session() {
        let root = tempfile::tempdir().unwrap();
        let dir = root.path().join("ai.elitea.desktop");
        let app = CredentialsFile::new(dir.clone());
        let acp = CredentialsFile::rereading(dir.clone());
        app.slot("device-session").save("first").unwrap();
        assert_eq!(
            acp.slot("device-session").load().unwrap().as_deref(),
            Some("first")
        );
        // The app rotates the token; a cached copy would still say "first".
        CredentialsFile::new(dir)
            .slot("device-session")
            .save("second")
            .unwrap();
        assert_eq!(
            acp.slot("device-session").load().unwrap().as_deref(),
            Some("second")
        );
        // A write merges into what the file holds now, not into a stale copy.
        acp.slot("pending-revoke").save("queued").unwrap();
        let fresh = CredentialsFile::new(root.path().join("ai.elitea.desktop"));
        assert_eq!(
            fresh.slot("device-session").load().unwrap().as_deref(),
            Some("second")
        );
        assert_eq!(
            fresh.slot("pending-revoke").load().unwrap().as_deref(),
            Some("queued")
        );
    }

    /// Two handles on one file, as the app (cached) and the ACP agent
    /// (rereading) are: a write never puts back a stale copy, the lock makes
    /// the app read the other's rotation, and only one holds it at a time.
    #[test]
    fn two_handles_share_the_file_under_one_lock() {
        let root = tempfile::tempdir().unwrap();
        let dir = root.path().join("ai.elitea.desktop");
        let app = CredentialsFile::new(dir.clone());
        let acp = CredentialsFile::rereading(dir.clone());
        app.slot("device-session").save("r1").unwrap();
        assert_eq!(
            app.slot("device-session").load().unwrap().as_deref(),
            Some("r1")
        );

        // The agent rotates; the app's next WRITE merges into the file as it
        // is now, never writing its cached "r1" back.
        acp.slot("device-session").save("r2").unwrap();
        app.slot("pending-revoke").save("queued").unwrap();
        let fresh = CredentialsFile::new(dir.clone());
        assert_eq!(
            fresh.slot("device-session").load().unwrap().as_deref(),
            Some("r2")
        );
        assert_eq!(
            fresh.slot("pending-revoke").load().unwrap().as_deref(),
            Some("queued")
        );

        // Taking the lock (as a refresh does) drops the app's cached copy.
        acp.slot("device-session").save("r3").unwrap();
        let held = app.slot("device-session").lock_exclusive().unwrap();
        assert_eq!(
            app.slot("device-session").load().unwrap().as_deref(),
            Some("r3")
        );
        // The holder's own writes go through while it holds the lock.
        app.slot("device-session").save("r4").unwrap();

        // The other handle waits for the lock.
        let (done_tx, done_rx) = std::sync::mpsc::channel();
        let other = acp.clone();
        let writer = std::thread::spawn(move || {
            other.slot("device-session").save("r5").unwrap();
            done_tx.send(()).unwrap();
        });
        assert!(
            done_rx
                .recv_timeout(std::time::Duration::from_millis(200))
                .is_err(),
            "the other handle wrote while the lock was held"
        );
        drop(held);
        done_rx
            .recv_timeout(std::time::Duration::from_secs(10))
            .expect("the other handle never got the lock");
        writer.join().unwrap();
        let held = app.slot("device-session").lock_exclusive().unwrap();
        assert_eq!(
            app.slot("device-session").load().unwrap().as_deref(),
            Some("r5")
        );
        drop(held);
    }
}
