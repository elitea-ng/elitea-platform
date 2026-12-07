//! The assembler key's custody (ADR-0058 E9.10b): generated on the first
//! registration, kept in the credentials file's slot, deleted on sign-out
//! and wipe, and never readable or printable. Most tests run on an in-memory
//! slot; the cross-process ones on a real credentials file in a temporary
//! directory.

use std::sync::Arc;
use std::sync::atomic::Ordering;

use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use ed25519_dalek::{Signature, VerifyingKey};

use super::testing::{MemoryStore, expire_backoff, in_file, keys};
use super::{AssemblerKeys, proof_message, signed_string};
use crate::credentials_file::CredentialsFile;

const DEVICE: &str = "3F2A9C1E-7B4D-4E8A-9C2F-1D6B5A4E3C21";
const OTHER_DEVICE: &str = "9b1c2d3e-4f5a-4b6c-8d7e-0f1a2b3c4d5e";

fn verifying_key(public_key: &str) -> VerifyingKey {
    let bytes: [u8; 32] = URL_SAFE_NO_PAD
        .decode(public_key)
        .expect("base64url key")
        .try_into()
        .expect("32 bytes");
    VerifyingKey::from_bytes(&bytes).expect("an Ed25519 key")
}

fn signature(value: &str) -> Signature {
    let bytes: [u8; 64] = URL_SAFE_NO_PAD
        .decode(value)
        .expect("base64url signature")
        .try_into()
        .expect("64 bytes");
    Signature::from_bytes(&bytes)
}

/// Register `keys` for `device` as the server would: check the proof, then
/// accept. Answers the registered public key.
fn register(keys: &AssemblerKeys, device: &str) -> String {
    let registration = keys.registration(device).expect("a registration");
    let key = verifying_key(&registration.public_key);
    // The proof is the server's (nativeauth.ParseAssemblerKeyRegistration):
    // over the lower-case device id and the key as unpadded base64url.
    key.verify_strict(
        proof_message(device, &registration.public_key).as_bytes(),
        &signature(&registration.proof),
    )
    .expect("the proof verifies");
    assert!(
        registration.public_key.len() == 43 && !registration.public_key.contains('='),
        "canonical unpadded base64url: {}",
        registration.public_key
    );
    keys.registered(device, &registration.public_key);
    registration.public_key
}

#[test]
fn the_first_registration_makes_a_key_and_keeps_it_in_the_slot() {
    let store = Arc::new(MemoryStore::default());
    let keys = keys(&store);
    assert!(keys.available());
    assert!(!store.holds());
    // No key is registered yet: nothing is signed.
    assert_eq!(keys.sign(DEVICE, "exec-1", b"{}", "user_turn"), None);
    let public_key = register(&keys, DEVICE);
    assert!(store.holds(), "the key is written to the slot");
    // Registered: nothing more to register for the same device, in either case.
    assert!(keys.registration(DEVICE).is_none());
    assert!(keys.registration(&DEVICE.to_ascii_lowercase()).is_none());
    // A request is signed and verifies against the registered key.
    let body = br#"{"model":"m"}"#;
    let signed = keys
        .sign(DEVICE, "exec-1", body, "user_turn")
        .expect("a signature");
    verifying_key(&public_key)
        .verify_strict(
            signed_string(DEVICE, "exec-1", body, "user_turn").as_bytes(),
            &signature(&signed),
        )
        .expect("the request signature verifies");
}

#[test]
fn a_new_process_reads_the_registered_key_from_the_record() {
    let store = Arc::new(MemoryStore::default());
    let public_key = register(&keys(&store), DEVICE);
    // The next launch: the record names the device, so nothing is
    // registered again and requests are signed with the same key.
    let relaunched = keys(&store);
    assert!(relaunched.registration(DEVICE).is_none());
    let signed = relaunched
        .sign(DEVICE, "exec-2", b"x", "envelope")
        .expect("signed after a relaunch");
    verifying_key(&public_key)
        .verify_strict(
            signed_string(DEVICE, "exec-2", b"x", "envelope").as_bytes(),
            &signature(&signed),
        )
        .expect("the same key");
}

#[test]
fn a_device_change_registers_the_key_again() {
    let store = Arc::new(MemoryStore::default());
    let keys = keys(&store);
    let first = register(&keys, DEVICE);
    // The session now names another device: no signature until that device
    // has the key registered.
    assert_eq!(keys.sign(OTHER_DEVICE, "exec-3", b"x", "user_turn"), None);
    let again = register(&keys, OTHER_DEVICE);
    assert_eq!(first, again, "the same key, registered for the new device");
    assert!(
        keys.sign(OTHER_DEVICE, "exec-3", b"x", "user_turn")
            .is_some()
    );
    assert_eq!(keys.sign(DEVICE, "exec-3", b"x", "user_turn"), None);
}

#[test]
fn sign_out_and_wipe_delete_the_key_and_a_new_sign_in_registers_a_new_one() {
    let store = Arc::new(MemoryStore::default());
    let keys = keys(&store);
    let first = register(&keys, DEVICE);
    keys.forget();
    assert!(!store.holds(), "the record is deleted");
    assert_eq!(keys.sign(DEVICE, "exec-4", b"x", "user_turn"), None);
    // A new process sees no key either.
    assert_eq!(
        super::testing::keys(&store).sign(DEVICE, "exec-4", b"x", "user_turn"),
        None
    );
    // The next sign-in (a new device session) makes and registers a new key.
    let second = register(&keys, OTHER_DEVICE);
    assert_ne!(first, second, "a new key after the delete");
    assert!(store.holds());
}

#[test]
fn a_build_without_a_slot_has_no_key() {
    let keys = AssemblerKeys::none();
    assert!(!keys.available());
    assert!(keys.registration(DEVICE).is_none());
    assert_eq!(keys.sign(DEVICE, "exec-5", b"x", "user_turn"), None);
    keys.forget();
}

/// An accepted registration of a key this process no longer holds (deleted
/// by a sign-out meanwhile) marks nothing as registered.
#[test]
fn an_accepted_registration_of_a_deleted_key_signs_nothing() {
    let store = Arc::new(MemoryStore::default());
    let keys = keys(&store);
    let registration = keys.registration(DEVICE).expect("a registration");
    keys.forget();
    keys.registered(DEVICE, &registration.public_key);
    assert_eq!(keys.sign(DEVICE, "exec-9", b"x", "user_turn"), None);
    assert!(!store.holds(), "nothing written back");
}

#[test]
fn a_failed_registration_waits_before_it_is_tried_again() {
    let store = Arc::new(MemoryStore::default());
    let keys = keys(&store);
    assert!(keys.registration(DEVICE).is_some());
    keys.registration_failed(DEVICE);
    assert!(keys.registration(DEVICE).is_none(), "backed off");
    // Another device is not held back by this one's failure.
    assert!(keys.registration(OTHER_DEVICE).is_some());
}

#[test]
fn a_malformed_record_is_replaced_by_a_new_key() {
    let store = Arc::new(MemoryStore::default());
    *store.item.lock().unwrap() = Some("not a record".into());
    let keys = keys(&store);
    register(&keys, DEVICE);
    assert!(
        store
            .item
            .lock()
            .unwrap()
            .as_deref()
            .is_some_and(|r| r.starts_with("v1\n"))
    );
}

/// The key type is not printable, serialisable or cloneable, and no log
/// line of this module formats key material: asserted on the source, since
/// a missing trait cannot be asserted at run time without a compile-fail
/// harness.
#[test]
fn the_key_type_has_no_debug_serialize_or_clone_and_no_log_line_holds_key_bytes() {
    let source =
        std::fs::read_to_string(concat!(env!("CARGO_MANIFEST_DIR"), "/src/assembler_key.rs"))
            .expect("source")
            // A Windows checkout may write the file with CRLF line endings.
            .replace("\r\n", "\n");
    let production = source
        .split("#[cfg(test)]")
        .next()
        .expect("the production part");
    for name in ["AssemblerKey", "StoredKey"] {
        let at = production
            .find(&format!("struct {name} {{"))
            .unwrap_or_else(|| panic!("struct {name}"));
        // The attributes right above the struct (its doc comment and derives).
        let head = &production[..at];
        let attributes = head.rsplit("\n\n").next().unwrap_or(head);
        for derive in attributes
            .lines()
            .filter(|line| line.trim_start().starts_with("#[derive("))
        {
            for derived in ["Debug", "Serialize", "Clone"] {
                assert!(
                    !derive.contains(derived),
                    "{name} derives {derived}: {derive}"
                );
            }
        }
        for imp in ["Debug for", "Serialize for", "Clone for"] {
            assert!(
                !production.contains(&format!("impl {imp} {name}")),
                "{name} implements {imp}"
            );
        }
    }
    // Every log line of the module names only the credentials file's error.
    let mut logs = 0;
    for (at, _) in production.match_indices("log::") {
        let call = &production[at..];
        let call = &call[..call.find(");").expect("end of the log call")];
        logs += 1;
        for forbidden in ["signing", "seed", "to_bytes", "record", "key."] {
            assert!(
                !call.contains(forbidden),
                "a log line formats {forbidden}: {call}"
            );
        }
        assert!(
            call.contains("{error}"),
            "a log line names only the credentials file's error: {call}"
        );
    }
    assert!(logs > 0, "the scan found the module's log lines");
    // The signer is crate-private.
    assert!(production.contains("pub(crate) fn sign("));
    assert!(!production.contains("pub fn sign("));
}

#[test]
fn a_credentials_file_that_refuses_gives_no_key_and_no_signature() {
    let store = Arc::new(MemoryStore::default());
    store.refuse.store(true, Ordering::SeqCst);
    let keys = keys(&store);
    assert!(keys.registration(DEVICE).is_none());
    assert_eq!(keys.sign(DEVICE, "exec-6", b"x", "user_turn"), None);
    // Once it answers again, the key is made (after the wait).
    store.refuse.store(false, Ordering::SeqCst);
    expire_backoff(&keys);
    register(&keys, DEVICE);
}

/// A credentials file that refuses is not read again on every request: the
/// request path's check is answered from memory until the registration wait
/// is over.
#[test]
fn a_refused_credentials_file_is_not_read_again_on_every_request() {
    let store = Arc::new(MemoryStore::default());
    store.refuse.store(true, Ordering::SeqCst);
    let keys = keys(&store);
    assert!(keys.wants_registration(DEVICE));
    assert!(keys.registration(DEVICE).is_none());
    let reads = store.reads.load(Ordering::SeqCst);
    for _ in 0..5 {
        assert!(!keys.wants_registration(DEVICE), "waiting");
        assert!(keys.registration(DEVICE).is_none());
    }
    assert_eq!(store.reads.load(Ordering::SeqCst), reads, "no further read");
    expire_backoff(&keys);
    assert!(keys.wants_registration(DEVICE));
}

/// A delete the file refused leaves the record: this process forgets the
/// key, and the next registration reads the record again instead of making
/// a second key.
#[test]
fn a_refused_delete_leaves_the_record_to_the_next_read() {
    let store = Arc::new(MemoryStore::default());
    let keys = keys(&store);
    let first = register(&keys, DEVICE);
    store.refuse.store(true, Ordering::SeqCst);
    keys.forget();
    assert_eq!(keys.sign(DEVICE, "exec-7", b"x", "user_turn"), None);
    store.refuse.store(false, Ordering::SeqCst);
    assert_eq!(
        register(&keys, OTHER_DEVICE),
        first,
        "the same key, read again"
    );
}

/// The app (served from memory) and the ACP agent (reading the file every
/// time) over one credentials file: the record is the source of truth, so
/// the second process adopts the key the first one made or registered.
#[test]
fn a_second_process_adopts_the_key_another_one_made_or_registered() {
    let dir = tempfile::tempdir().unwrap();
    let app = in_file(&CredentialsFile::new(dir.path().to_path_buf()));
    let agent = in_file(&CredentialsFile::rereading(dir.path().to_path_buf()));
    // The app made a key and is registering it.
    let made = app.registration(DEVICE).expect("a registration");
    // The agent asks meanwhile: it proposes the same key, never a second.
    let proposed = agent.registration(DEVICE).expect("a registration");
    assert_eq!(made.public_key, proposed.public_key);
    app.registered(DEVICE, &made.public_key);
    // A process starting now finds it registered and signs with it.
    let later = in_file(&CredentialsFile::new(dir.path().to_path_buf()));
    assert!(later.registration(DEVICE).is_none());
    let signed = later
        .sign(DEVICE, "exec-8", b"x", "user_turn")
        .expect("signed with the shared key");
    verifying_key(&made.public_key)
        .verify_strict(
            signed_string(DEVICE, "exec-8", b"x", "user_turn").as_bytes(),
            &signature(&signed),
        )
        .expect("the registered key");
}

/// Two processes that both find no key at once make one key between them:
/// the record is read and written under the credentials file's lock.
#[test]
fn two_processes_racing_for_the_first_key_make_one() {
    let dir = tempfile::tempdir().unwrap();
    let barrier = Arc::new(std::sync::Barrier::new(2));
    let handles: Vec<_> = [false, true]
        .into_iter()
        .map(|rereading| {
            let dir = dir.path().to_path_buf();
            let barrier = barrier.clone();
            std::thread::spawn(move || {
                let file = if rereading {
                    CredentialsFile::rereading(dir)
                } else {
                    CredentialsFile::new(dir)
                };
                let keys = in_file(&file);
                barrier.wait();
                keys.registration(DEVICE)
                    .expect("a registration")
                    .public_key
            })
        })
        .collect();
    let keys: Vec<String> = handles.into_iter().map(|h| h.join().unwrap()).collect();
    assert_eq!(keys[0], keys[1], "one key between the two");
}

/// The record is a slot of the owner-only credentials file, beside the
/// session, and never anywhere else.
#[cfg(unix)]
#[test]
fn the_key_lives_in_the_owner_only_credentials_file() {
    use std::os::unix::fs::PermissionsExt as _;
    let dir = tempfile::tempdir().unwrap();
    let file = CredentialsFile::new(dir.path().to_path_buf());
    register(&in_file(&file), DEVICE);
    let path = file.path();
    let mode = std::fs::metadata(&path).unwrap().permissions().mode() & 0o777;
    assert_eq!(mode, 0o600, "{path:?}");
    let slots: std::collections::BTreeMap<String, String> =
        serde_json::from_str(&std::fs::read_to_string(&path).unwrap()).unwrap();
    assert!(slots.contains_key(super::ASSEMBLER_KEY_SLOT));
    let names: Vec<_> = std::fs::read_dir(dir.path())
        .unwrap()
        .map(|entry| entry.unwrap().file_name())
        .collect();
    assert!(
        names.iter().all(|n| n == crate::credentials_file::FILE_NAME
            || n == crate::credentials_file::LOCK_FILE_NAME),
        "{names:?}"
    );
}

/// Only a build marked signed with exactly `1` holds a key.
#[test]
fn only_exactly_one_marks_a_signed_release_and_an_unsigned_build_has_no_key() {
    assert!(super::is_one(Some("1")));
    for value in [
        None,
        Some(""),
        Some("0"),
        Some("11"),
        Some("true"),
        Some(" 1"),
    ] {
        assert!(!super::is_one(value), "{value:?}");
    }
    // A test build has debug assertions: never a key from the real file.
    let dir = tempfile::tempdir().unwrap();
    let keys = AssemblerKeys::in_credentials(&CredentialsFile::new(dir.path().to_path_buf()));
    assert!(!keys.available());
}
