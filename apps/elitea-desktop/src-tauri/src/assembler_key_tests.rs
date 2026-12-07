//! The assembler key's custody (ADR-0058 E9.10b): generated on the first
//! registration, kept in the keystore, deleted on sign-out and wipe, and
//! never readable or printable. The real keystore is never touched: every
//! test runs on the in-memory one.

use std::sync::Arc;
use std::sync::atomic::Ordering;

use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use ed25519_dalek::{Signature, VerifyingKey};

use super::testing::{MemoryStore, keys};
use super::{AssemblerKeys, proof_message, signed_string};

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
    keys.registered(device);
    registration.public_key
}

#[test]
fn the_first_registration_makes_a_key_and_keeps_it_in_the_keystore() {
    let store = Arc::new(MemoryStore::default());
    let keys = keys(&store);
    assert!(keys.available());
    assert!(!store.holds());
    // No key is registered yet: nothing is signed.
    assert_eq!(keys.sign(DEVICE, "exec-1", b"{}", "user_turn"), None);
    let public_key = register(&keys, DEVICE);
    assert!(store.holds(), "the key is written to the keystore");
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
fn a_new_process_reads_the_registered_key_from_the_keystore() {
    let store = Arc::new(MemoryStore::default());
    let public_key = register(&keys(&store), DEVICE);
    // The next launch: the keystore record names the device, so nothing is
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
    assert!(!store.holds(), "the keystore item is deleted");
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
fn a_build_without_a_keystore_has_no_key() {
    let keys = AssemblerKeys::none();
    assert!(!keys.available());
    assert!(keys.registration(DEVICE).is_none());
    assert_eq!(keys.sign(DEVICE, "exec-5", b"x", "user_turn"), None);
    keys.forget();
}

#[test]
fn a_keystore_that_refuses_gives_no_key_and_no_signature() {
    let store = Arc::new(MemoryStore::default());
    store.refuse.store(true, Ordering::SeqCst);
    let keys = keys(&store);
    assert!(keys.registration(DEVICE).is_none());
    assert_eq!(keys.sign(DEVICE, "exec-6", b"x", "user_turn"), None);
    // Once it answers again, the key is made.
    store.refuse.store(false, Ordering::SeqCst);
    register(&keys, DEVICE);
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
fn a_malformed_keystore_record_is_replaced_by_a_new_key() {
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
            .expect("source");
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
    // Every log line of the module names only the keystore's error text.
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
            call.contains("error.0"),
            "a log line names only the keystore's error: {call}"
        );
    }
    assert!(logs > 0, "the scan found the module's log lines");
    // The signer is crate-private.
    assert!(production.contains("pub(crate) fn sign("));
    assert!(!production.contains("pub fn sign("));
}
