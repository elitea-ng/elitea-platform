//! A part the workbook model does not know survives open, edit, save and
//! reopen, a part whose name is not UTF-8 included.
//!
//! This is the proof that lived in the vendored `zavora-xlsx` copy
//! (`tests/passthrough_survives_a_round_trip.rs`) until the crate came from
//! the registry again (0.2.0 carries the same name handling). It runs through
//! `elitea-office-core`, the only crate that names the library, so the proof
//! also covers the checks this crate puts around it.
#![allow(clippy::pedantic)]
mod common;
use common::*;

use elitea_office_core::{CellValue, Workbook};

const CUSTOM: &str = "customXml/item1.xml";
const CUSTOM_BODY: &[u8] = b"<root>kept</root>";
/// Name bytes that are not UTF-8.
const RAW_NAME: &[u8] = b"customXml/\xff\xfe-opaque.bin";
const RAW_BODY: &[u8] = b"opaque bytes";

/// A saved workbook plus a custom part and a part whose name bytes are not
/// UTF-8. The `zip` writer takes a name only from a `str`, so that part is
/// written under an ASCII placeholder of the same length, and its bytes are
/// then replaced in the local and in the central header.
fn workbook_with_extra_parts() -> Vec<u8> {
    let mut e = entries(&good_xlsx());
    e.push((CUSTOM.to_owned(), CUSTOM_BODY.to_vec()));
    let placeholder = "x".repeat(RAW_NAME.len());
    e.push((placeholder.clone(), RAW_BODY.to_vec()));
    let mut bytes = zip_of(&e);

    let from = placeholder.as_bytes();
    let mut replaced = 0;
    let mut i = 0;
    while i + from.len() <= bytes.len() {
        if &bytes[i..i + from.len()] == from {
            bytes[i..i + from.len()].copy_from_slice(RAW_NAME);
            replaced += 1;
            i += from.len();
        } else {
            i += 1;
        }
    }
    assert_eq!(replaced, 2, "the local and the central header name");
    bytes
}

/// The names of every entry of `bytes` whose content is `body`.
fn names_holding(bytes: &[u8], body: &[u8]) -> Vec<String> {
    let mut zip = zip::ZipArchive::new(std::io::Cursor::new(bytes)).unwrap();
    let mut out = Vec::new();
    for i in 0..zip.len() {
        let mut e = zip.by_index(i).unwrap();
        let mut got = Vec::new();
        std::io::Read::read_to_end(&mut e, &mut got).unwrap();
        if got == body {
            out.push(e.name().unwrap().into_owned());
        }
    }
    out
}

#[test]
fn unknown_parts_survive_open_edit_save_reopen() {
    let l = limits();
    let original = workbook_with_extra_parts();
    let decoded = {
        let zip = zip::ZipArchive::new(std::io::Cursor::new(&original)).unwrap();
        let i = zip
            .file_names_raw()
            .position(|n| n == RAW_NAME)
            .expect("the fixture holds the name bytes that are not UTF-8");
        zip.name_for_index(i).unwrap().unwrap().into_owned()
    };

    let mut book = Workbook::open(&original, &l).expect("the workbook opens");
    book.write_cell(0, 5, 0, &CellValue::Text("edited".into()))
        .unwrap();
    let saved = book.save().expect("the workbook saves");

    assert_eq!(names_holding(&saved, CUSTOM_BODY), vec![CUSTOM.to_owned()]);
    // The part keeps its content and the name the zip reader decodes from its bytes.
    assert_eq!(names_holding(&saved, RAW_BODY), vec![decoded]);

    // The saved file opens again, with the edit and both parts.
    let again = Workbook::open(&saved, &l).expect("the saved workbook reopens");
    assert_eq!(
        again.read_cell(0, 5, 0).unwrap(),
        CellValue::Text("edited".into())
    );
    let resaved = again.save().unwrap();
    assert_eq!(names_holding(&resaved, CUSTOM_BODY).len(), 1);
    assert_eq!(names_holding(&resaved, RAW_BODY).len(), 1);
}

/// zavora-xlsx 0.2.0 writes a formula with no known result without a cached
/// value. 0.1.2 wrote `0`, so a file saved here showed a wrong `0` in every
/// reader that does not recalculate. This crate stores formulas and never
/// computes them, so a formula it wrote reads back as the formula.
#[test]
fn a_formula_without_a_result_reads_back_without_a_cached_value() {
    let l = limits();
    let w = Workbook::open(&good_xlsx(), &l).unwrap();
    let saved = Workbook::open(&w.save().unwrap(), &l).unwrap();
    assert_eq!(
        saved.read_cell(0, 2, 0).unwrap(),
        CellValue::Formula {
            formula: "SUM(A2:B2)".into(),
            cached: None
        }
    );
    assert!(
        saved.sheet_to_markdown(0).unwrap().contains("=SUM(A2:B2)"),
        "{}",
        saved.sheet_to_markdown(0).unwrap()
    );
}
