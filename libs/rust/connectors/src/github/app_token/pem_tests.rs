//! #3900: an App key whose line breaks were lost on the way in still signs.
//!
//! The credential form rendered the key in a single-line input, which drops
//! every line break of a pasted `.pem`; other paths turn them into spaces or
//! into the two characters `\n`. Each shape must sign, in PKCS#1 (the form
//! GitHub issues) and PKCS#8, and a key that is still unusable must fail with
//! the fixed configuration error, which carries nothing of the input.

use std::time::{Duration, SystemTime, UNIX_EPOCH};

use base64::Engine as _;
use base64::engine::general_purpose::{STANDARD, URL_SAFE_NO_PAD};
use ring::signature::{KeyPair as _, RSA_PKCS1_2048_8192_SHA256, RsaKeyPair, UnparsedPublicKey};

use super::super::client::{GitHubClientErrorCode, github_app_jwt};
use super::tests::KEY_BODY;

/// The PKCS#8 wrapper of a 2048-bit RSA key: SEQUENCE, version 0, the
/// rsaEncryption algorithm identifier and the OCTET STRING header. What
/// follows it is the PKCS#1 `RSAPrivateKey` itself.
const PKCS8_RSA_2048_PREFIX: usize = 26;

fn wrap(kind: &str, body: &str) -> String {
    let lines = body
        .as_bytes()
        .chunks(64)
        .map(|line| std::str::from_utf8(line).expect("base64 is ASCII"))
        .collect::<Vec<_>>()
        .join("\n");
    format!("-----BEGIN {kind}-----\n{lines}\n-----END {kind}-----\n")
}

/// Any fixed instant: the JWT's window is not what these tests check.
fn signing_time() -> SystemTime {
    UNIX_EPOCH + Duration::from_hours(500_000)
}

fn pkcs8_pem() -> String {
    wrap("PRIVATE KEY", KEY_BODY)
}

fn pkcs1_pem() -> String {
    let der = STANDARD.decode(KEY_BODY).expect("the fixture is base64");
    let pkcs1 = der.get(PKCS8_RSA_2048_PREFIX..).expect("a PKCS#8 body");
    wrap("RSA PRIVATE KEY", &STANDARD.encode(pkcs1))
}

fn public_key() -> Vec<u8> {
    let der = STANDARD.decode(KEY_BODY).expect("the fixture is base64");
    RsaKeyPair::from_pkcs8(&der)
        .expect("the fixture is an RSA key")
        .public_key()
        .as_ref()
        .to_vec()
}

fn assert_signs(private_key: &str) {
    let now = signing_time();
    let jwt = github_app_jwt("4242", private_key, now).expect("the key must sign");
    let (signed, signature) = jwt.rsplit_once('.').expect("a three-part JWT");
    let signature = URL_SAFE_NO_PAD
        .decode(signature)
        .expect("a base64url signature");
    UnparsedPublicKey::new(&RSA_PKCS1_2048_8192_SHA256, public_key())
        .verify(signed.as_bytes(), &signature)
        .expect("the JWT must be signed by the stored key");
}

fn flattened(pem: &str) -> [(&'static str, String); 4] {
    [
        ("no separator", pem.replace('\n', "")),
        ("spaces", pem.trim().replace('\n', " ")),
        ("escaped \\n", pem.trim().replace('\n', "\\n")),
        ("escaped \\r\\n", pem.trim().replace('\n', "\\r\\n")),
    ]
}

#[test]
fn a_well_formed_key_signs_in_both_encodings() {
    assert_signs(&pkcs1_pem());
    assert_signs(&pkcs8_pem());
}

#[test]
fn a_pkcs1_key_whose_line_breaks_were_lost_still_signs() {
    for (shape, key) in flattened(&pkcs1_pem()) {
        assert!(!key.contains('\n'), "{shape}: the fixture kept its breaks");
        assert_signs(&key);
    }
}

#[test]
fn a_pkcs8_key_whose_line_breaks_were_lost_still_signs() {
    for (shape, key) in flattened(&pkcs8_pem()) {
        assert!(!key.contains('\n'), "{shape}: the fixture kept its breaks");
        assert_signs(&key);
    }
}

#[test]
fn an_unusable_flattened_key_fails_without_echoing_it() {
    let flat = pkcs1_pem().replace('\n', "");
    let cut = format!(
        "{}-----END RSA PRIVATE KEY-----",
        flat.get(..flat.len() / 2).expect("ASCII")
    );
    let mismatched = flat.replace("-----END RSA PRIVATE KEY-----", "-----END PRIVATE KEY-----");
    let now = signing_time();
    for key in [cut, mismatched] {
        let failure = github_app_jwt("4242", &key, now).expect_err("an unusable key must not sign");
        assert_eq!(failure.code(), GitHubClientErrorCode::InvalidConfiguration);
        let shown = format!("{failure} {failure:?}");
        assert!(
            !shown.contains("PRIVATE KEY"),
            "the error echoed the key: {shown}"
        );
        assert!(
            !shown.contains(KEY_BODY.get(40..80).expect("ASCII")),
            "the error echoed the key: {shown}"
        );
    }
}
