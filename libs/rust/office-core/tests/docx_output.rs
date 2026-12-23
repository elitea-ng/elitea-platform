//! What `zavora-docx` 0.2.0 changed in the file this crate writes, as a user
//! sees it in Word.
#![allow(clippy::pedantic)]
mod common;
use common::*;

/// A new document declares Word 2013 compatibility (`w:compat`, mode 15), so
/// Word opens it without "Compatibility Mode". 0.1.4 declared nothing.
#[test]
fn a_new_document_opens_in_word_without_compatibility_mode() {
    let parts = entries(&good_docx());
    let settings = parts
        .iter()
        .find(|(n, _)| n == "word/settings.xml")
        .map(|(_, b)| String::from_utf8_lossy(b).into_owned())
        .expect("a settings part");
    assert!(
        settings.contains("compatibilityMode") && settings.contains("w:val=\"15\""),
        "{settings}"
    );
}
