//! The desktop assembler key (ADR-0058 §3, story E9.10b).
//!
//! A signed desktop holds one Ed25519 key per device and signs each
//! local-turn model request with it, so the gateway can tell a request this
//! binary assembled from one any other caller put together (verification is
//! E9.11). The key is **attested, not trusted**: it says which binary built
//! the request, never who wrote its parts, because the person still controls
//! the local tools and files.
//!
//! Custody: the key's seed lives where the device session does, in the
//! owner-only credentials file (`credentials_file.rs`, slot
//! `assembler-key`): `0700` directory, `0600` file, atomic replace, one
//! cross-process lock. Never the OS keychain: an ad-hoc-signed build was
//! asked for the login password on every keychain read, which is why the
//! session left it (`config_tests::no_keychain_crate_is_linked`). The file's
//! permissions are the protection, as for the refresh token. Only a release
//! build that the packaging workflow signed with a stable code identity
//! holds a key ([`SIGNED_RELEASE`]): an unsigned build attests nothing. Such
//! a build registers nothing and sends unsigned requests, which the gateway
//! reads as caller text.
//!
//! Lifecycle: generated on the first sign-in, its public half registered with
//! `PUT /api/v2/auth/native/devices/{device_id}/assembler_key` (E9.10a) with
//! a proof of possession, registered again when the session names another
//! device, and deleted on sign-out and on wipe. The record also names the
//! device the key was registered for, so a launch does not register it
//! again. The app and the ACP agent share the slot: the record is read again
//! under the file's lock before a key is made, so only one key is ever made.
//!
//! The private key never leaves this module: no host command, event, log line
//! or serialised struct carries it. [`AssemblerKey`] has no `Debug`,
//! `Serialize` or `Clone`, and the only thing done with it outside a record
//! write is [`AssemblerKeys::sign`], which answers a signature.

use std::sync::{Arc, Mutex, MutexGuard, PoisonError};
use std::time::{Duration, Instant};

use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use ed25519_dalek::{Signer as _, SigningKey};
use serde::Serialize;
use sha2::{Digest as _, Sha256};
use zeroize::{Zeroize as _, Zeroizing};

use crate::credentials_file::CredentialsFile;
use crate::store::SecretStore;

/// The credentials file's slot that holds the key's record.
pub(crate) const ASSEMBLER_KEY_SLOT: &str = "assembler-key";

/// The request header with the ordered kinds of the request's parts.
pub(crate) const PART_KINDS_HEADER: &str = "X-Elitea-Part-Kinds";

/// The request header with the assembler signature.
pub(crate) const SIGNATURE_HEADER: &str = "X-Elitea-Assembler-Signature";

/// The first line of the string a request signature covers.
pub(crate) const SIGNATURE_CONTEXT: &str = "elitea-assembler-v1";

/// The first line of the message a registration's proof signs (the server's
/// `nativeauth.AssemblerKeyProofContext`).
pub(crate) const PROOF_CONTEXT: &str = "elitea-assembler-key-v1";

/// The part kinds a request can claim, in the gateway's closed set.
pub(crate) const PART_USER_TURN: &str = "user_turn";
pub(crate) const PART_TOOL_RESULT: &str = "tool_result";
pub(crate) const PART_ENVELOPE: &str = "envelope";

/// Whether this build may hold a key: a release build (no debug assertions)
/// that the packaging workflow marked as signed with a stable code identity
/// (`ELITEA_DESKTOP_SIGNED_RELEASE=1` at build time). Every other build has
/// no key.
pub(crate) const SIGNED_RELEASE: bool =
    !cfg!(debug_assertions) && is_one(option_env!("ELITEA_DESKTOP_SIGNED_RELEASE"));

/// Whether a build-time variable is exactly `1`, compared byte by byte (a
/// constant cannot match on or compare a `str`).
const fn is_one(value: Option<&str>) -> bool {
    match value {
        Some(value) => matches!(value.as_bytes(), [b'1']),
        None => false,
    }
}

/// How long a failed registration for one device waits before it is tried
/// again: a registration the deployment refused (an older deployment without
/// the route answers 404 every time), or a credentials file that could not
/// be read or written.
const REGISTRATION_BACKOFF: Duration = Duration::from_secs(10 * 60);

/// The record's format line.
const RECORD_VERSION: &str = "v1";

/// What a registration sends: the public key and the proof, both unpadded
/// base64url. Public data only.
#[derive(Serialize, PartialEq, Eq)]
pub(crate) struct Registration {
    pub public_key: String,
    pub proof: String,
}

/// A device's private key. No `Debug`, `Serialize` or `Clone`: it is never
/// printed, sent or copied out of this module (the signing key zeroes its
/// bytes when dropped, and so does every buffer here that held the seed).
pub(crate) struct AssemblerKey {
    signing: SigningKey,
}

impl AssemblerKey {
    fn generate() -> Self {
        let seed = Zeroizing::new(rand::random::<[u8; 32]>());
        Self {
            signing: SigningKey::from_bytes(&seed),
        }
    }

    fn public_key(&self) -> String {
        URL_SAFE_NO_PAD.encode(self.signing.verifying_key().as_bytes())
    }
}

/// The record: the key's seed and the device it was registered for (""
/// when it was not registered yet).
struct StoredKey {
    key: AssemblerKey,
    registered_for: String,
}

/// The record of `stored`. It holds the seed: zeroed when dropped.
fn encode_record(stored: &StoredKey) -> Zeroizing<String> {
    let mut seed = stored.key.signing.to_bytes();
    let record = format!(
        "{RECORD_VERSION}\n{}\n{}",
        stored.registered_for,
        URL_SAFE_NO_PAD.encode(seed.as_slice())
    );
    seed.zeroize();
    Zeroizing::new(record)
}

/// The record's key, or `None` for a record of another shape (it is then
/// replaced by a new key).
fn decode_record(record: &str) -> Option<StoredKey> {
    let mut lines = record.split('\n');
    if lines.next()? != RECORD_VERSION {
        return None;
    }
    let registered_for = lines.next()?.to_owned();
    let decoded = Zeroizing::new(URL_SAFE_NO_PAD.decode(lines.next()?).ok()?);
    if lines.next().is_some() {
        return None;
    }
    let seed = Zeroizing::new(<[u8; 32]>::try_from(decoded.as_slice()).ok()?);
    Some(StoredKey {
        key: AssemblerKey {
            signing: SigningKey::from_bytes(&seed),
        },
        registered_for,
    })
}

/// What is known of the key in this process.
#[derive(Default)]
struct State {
    /// The key as last read from (or written to) the record.
    stored: Option<StoredKey>,
    /// The last failed registration: the device and when.
    failed: Option<(String, Instant)>,
}

impl State {
    /// Whether the key in memory is registered for `device_id` (lower case).
    fn registered_for(&self, device_id: &str) -> bool {
        self.stored.as_ref().is_some_and(|stored| {
            !stored.registered_for.is_empty() && stored.registered_for == device_id
        })
    }

    /// Whether a recent failure for `device_id` holds the next try back.
    fn backed_off(&self, device_id: &str) -> bool {
        self.failed
            .as_ref()
            .is_some_and(|(device, at)| device == device_id && at.elapsed() < REGISTRATION_BACKOFF)
    }
}

/// The device's assembler key, behind its slot of the credentials file. One
/// per process (the app's and the ACP agent's
/// [`crate::auth::AuthService`]), both over the same slot: the record is the
/// source of truth, read again under the file's lock before a key is made
/// or registered.
///
/// Only [`Self::registration`], [`Self::registered`] and [`Self::forget`]
/// touch the file (blocking calls that may wait on the other process's
/// lock: the caller runs them off the async runtime). [`Self::sign`], on the
/// request path, reads memory only.
pub(crate) struct AssemblerKeys {
    store: Option<Arc<dyn SecretStore>>,
    state: Mutex<State>,
}

impl AssemblerKeys {
    /// The keys of this build: the credentials file's `assembler-key` slot on
    /// a signed release build, none otherwise.
    pub(crate) fn in_credentials(credentials: &Arc<CredentialsFile>) -> Self {
        if !SIGNED_RELEASE {
            return Self::none();
        }
        let slot: Arc<dyn SecretStore> = Arc::new(credentials.slot(ASSEMBLER_KEY_SLOT));
        Self::with_store(Some(slot))
    }

    /// No key: a build or a process that never holds one.
    pub(crate) fn none() -> Self {
        Self::with_store(None)
    }

    fn with_store(store: Option<Arc<dyn SecretStore>>) -> Self {
        Self {
            store,
            state: Mutex::new(State::default()),
        }
    }

    fn state(&self) -> MutexGuard<'_, State> {
        self.state.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// Whether this build can hold a key at all.
    pub(crate) fn available(&self) -> bool {
        self.store.is_some()
    }

    /// Whether [`Self::registration`] has anything to do for `device_id`,
    /// from memory only: false once the key is registered for it, and while
    /// a recent failure holds the next try back. Cheap: the request path asks
    /// it before every request.
    pub(crate) fn wants_registration(&self, device_id: &str) -> bool {
        let device_id = device_id.to_ascii_lowercase();
        let state = self.state();
        self.store.is_some() && !state.registered_for(&device_id) && !state.backed_off(&device_id)
    }

    /// What to register for `device_id`, or `None` when the key is already
    /// registered for it, the build has no key, the credentials file refuses,
    /// or a recent failure holds the try back. The record is read again
    /// under the file's lock (the other process may have made or registered
    /// the key), and a device with no key there gets a new one, written
    /// before the lock is released: of two processes, only one makes a key.
    /// Blocking: it may wait on the lock.
    pub(crate) fn registration(&self, device_id: &str) -> Option<Registration> {
        let device_id = device_id.to_ascii_lowercase();
        let store = self.store.as_ref()?;
        if !self.wants_registration(&device_id) {
            return None;
        }
        // The file's lock first, then this process's state: a request being
        // signed never waits on the other process's lock.
        let read = store.lock_exclusive().and_then(|lock| {
            let record = store.load()?.map(Zeroizing::new);
            Ok((lock, record))
        });
        let mut state = self.state();
        let (lock, record) = match read {
            Ok(read) => read,
            Err(error) => {
                state.failed = Some((device_id, Instant::now()));
                log::warn!("could not read the assembler key from the credentials file: {error}");
                return None;
            }
        };
        state.stored = record
            .as_deref()
            .map(String::as_str)
            .and_then(decode_record);
        if state.registered_for(&device_id) {
            return None; // registered by the other process
        }
        if state.stored.is_none() {
            let fresh = StoredKey {
                key: AssemblerKey::generate(),
                registered_for: String::new(),
            };
            if let Err(error) = store.save(&encode_record(&fresh)) {
                state.failed = Some((device_id, Instant::now()));
                log::warn!("could not write the assembler key to the credentials file: {error}");
                return None;
            }
            state.stored = Some(fresh);
        }
        drop(lock);
        let stored = state.stored.as_ref()?;
        let public_key = stored.key.public_key();
        let message = proof_message(&device_id, &public_key);
        let proof = URL_SAFE_NO_PAD.encode(stored.key.signing.sign(message.as_bytes()).to_bytes());
        Some(Registration { public_key, proof })
    }

    /// The registration of `public_key` for `device_id` was accepted:
    /// requests are signed from now on, and the record names the device.
    /// Nothing changes when the key in memory is no longer that one (deleted
    /// or replaced meanwhile). Blocking: it writes the credentials file.
    pub(crate) fn registered(&self, device_id: &str, public_key: &str) {
        let device_id = device_id.to_ascii_lowercase();
        let mut state = self.state();
        state.failed = None;
        let Some(stored) = state
            .stored
            .as_mut()
            .filter(|stored| stored.key.public_key() == public_key)
        else {
            return;
        };
        stored.registered_for = device_id;
        let record = encode_record(stored);
        if let Some(store) = &self.store
            && let Err(error) = store.save(&record)
        {
            // Signing goes on in this process; the next launch registers the
            // key once more.
            log::warn!(
                "could not note the assembler key's registration in the credentials file: {error}"
            );
        }
    }

    /// The registration for `device_id` failed: it is tried again after
    /// [`REGISTRATION_BACKOFF`].
    pub(crate) fn registration_failed(&self, device_id: &str) {
        self.state().failed = Some((device_id.to_ascii_lowercase(), Instant::now()));
    }

    /// The signature of one local-turn model request, unpadded base64url, or
    /// `None` when the key in memory is not registered for `device_id`.
    /// `body` is the exact bytes sent; `part_kinds` the header's value.
    /// Memory only: the key was read by [`Self::registration`], which the
    /// request path runs first.
    pub(crate) fn sign(
        &self,
        device_id: &str,
        execution_id: &str,
        body: &[u8],
        part_kinds: &str,
    ) -> Option<String> {
        let device_id = device_id.to_ascii_lowercase();
        let state = self.state();
        if !state.registered_for(&device_id) {
            return None;
        }
        let stored = state.stored.as_ref()?;
        let message = signed_string(&device_id, execution_id, body, part_kinds);
        Some(URL_SAFE_NO_PAD.encode(stored.key.signing.sign(message.as_bytes()).to_bytes()))
    }

    /// Delete the key (sign-out, wipe, an ended session): from the
    /// credentials file and from this process. The next sign-in makes and
    /// registers a new one. Blocking: it writes the credentials file.
    pub(crate) fn forget(&self) {
        let mut state = self.state();
        *state = State::default();
        if let Some(store) = &self.store
            && let Err(error) = store.clear()
        {
            // The next registration reads the record again and finds it.
            log::warn!("could not delete the assembler key from the credentials file: {error}");
        }
    }
}

/// The message a registration's proof signs:
/// `elitea-assembler-key-v1\n<device_id>\n<public key>`.
pub(crate) fn proof_message(device_id: &str, public_key: &str) -> String {
    format!(
        "{PROOF_CONTEXT}\n{}\n{public_key}",
        device_id.to_ascii_lowercase()
    )
}

/// The string a request signature covers:
/// `elitea-assembler-v1\n<device_id>\n<execution_id>\n<hex SHA-256 of body>\n<part kinds>`.
pub(crate) fn signed_string(
    device_id: &str,
    execution_id: &str,
    body: &[u8],
    part_kinds: &str,
) -> String {
    use std::fmt::Write as _;
    let mut digest = String::with_capacity(64);
    for byte in Sha256::digest(body) {
        let _ = write!(digest, "{byte:02x}");
    }
    format!(
        "{SIGNATURE_CONTEXT}\n{}\n{execution_id}\n{digest}\n{part_kinds}",
        device_id.to_ascii_lowercase()
    )
}

#[cfg(test)]
#[path = "assembler_key_tests.rs"]
mod tests;

/// An in-memory credentials slot for the tests of other modules (auth,
/// signing).
#[cfg(test)]
pub(crate) mod testing {
    use super::{AssemblerKeys, REGISTRATION_BACKOFF};
    use crate::error::HostError;
    use crate::store::SecretStore;
    use std::sync::{Arc, Mutex};
    use std::time::Instant;

    /// The slot's value; `refuse` makes every call fail; `reads` counts the
    /// reads asked of it.
    #[derive(Default)]
    pub(crate) struct MemoryStore {
        pub(crate) item: Mutex<Option<String>>,
        pub(crate) refuse: std::sync::atomic::AtomicBool,
        pub(crate) reads: std::sync::atomic::AtomicUsize,
    }

    impl MemoryStore {
        fn check(&self) -> Result<(), HostError> {
            if self.refuse.load(std::sync::atomic::Ordering::SeqCst) {
                Err(HostError::Credentials("refused".into()))
            } else {
                Ok(())
            }
        }

        /// Whether the slot holds a value.
        pub(crate) fn holds(&self) -> bool {
            self.item.lock().unwrap().is_some()
        }
    }

    impl SecretStore for MemoryStore {
        fn load(&self) -> Result<Option<String>, HostError> {
            self.reads.fetch_add(1, std::sync::atomic::Ordering::SeqCst);
            self.check()?;
            Ok(self.item.lock().unwrap().clone())
        }

        fn save(&self, secret: &str) -> Result<(), HostError> {
            self.check()?;
            *self.item.lock().unwrap() = Some(secret.to_owned());
            Ok(())
        }

        fn clear(&self) -> Result<(), HostError> {
            self.check()?;
            *self.item.lock().unwrap() = None;
            Ok(())
        }
    }

    /// Keys over `store`.
    pub(crate) fn keys(store: &Arc<MemoryStore>) -> AssemblerKeys {
        let store: Arc<dyn SecretStore> = store.clone();
        AssemblerKeys::with_store(Some(store))
    }

    /// Keys over a real credentials file slot (signed release or not).
    pub(crate) fn in_file(file: &Arc<crate::credentials_file::CredentialsFile>) -> AssemblerKeys {
        let slot: Arc<dyn SecretStore> = Arc::new(file.slot(super::ASSEMBLER_KEY_SLOT));
        AssemblerKeys::with_store(Some(slot))
    }

    /// Keys over a store that holds the conformance vector's key, registered
    /// for its device.
    pub(crate) fn from_seed(seed: [u8; 32], device_id: &str) -> AssemblerKeys {
        let store = Arc::new(MemoryStore::default());
        let stored = super::StoredKey {
            key: super::AssemblerKey {
                signing: ed25519_dalek::SigningKey::from_bytes(&seed),
            },
            registered_for: device_id.to_ascii_lowercase(),
        };
        *store.item.lock().unwrap() = Some(super::encode_record(&stored).as_str().to_owned());
        let keys = keys(&store);
        // Read the record, as the request path's registration check does.
        assert!(keys.registration(device_id).is_none());
        keys
    }

    /// Let the registration waits of `keys` run out (a test cannot sleep ten
    /// minutes).
    pub(crate) fn expire_backoff(keys: &AssemblerKeys) {
        let long_ago = Instant::now().checked_sub(REGISTRATION_BACKOFF);
        let mut state = keys.state();
        if let Some((_, at)) = state.failed.as_mut() {
            *at = long_ago.unwrap_or(*at);
        }
    }
}
