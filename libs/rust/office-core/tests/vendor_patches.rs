//! The reasons `zavora-slide`, `zavora-slide-render` and `zavora-slide-pdf`
//! are vendored under `libs/rust/vendor` (ADR-0032 Risks, decision 5), pinned
//! so that a re-vendor which loses a patch fails here:
//!
//! - renders and PDFs use the bundled fonts only (render, pdf);
//! - the patched crates really are the ones the locks resolve (a patch that no
//!   dependant accepts is dropped by cargo with a warning, and every other
//!   test would still pass on the registry crate);
//! - a table cell keeps one paragraph per line (see `tests/facts.rs`);
//! - table sizes are computed with checked arithmetic.
//!
//! The test that tables and charts added to an opened deck survive a save is
//! kept although 0.2.0 fixed that upstream: it runs against the stock crate.
#![allow(clippy::pedantic)]
mod common;
use common::*;
use elitea_office_core::{Deck, Rect, SlideLayout};
use std::path::PathBuf;

fn vendor(name: &str) -> PathBuf {
    PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("../vendor")
        .join(name)
}

fn rust_files(dir: &std::path::Path, out: &mut Vec<PathBuf>) {
    for entry in std::fs::read_dir(dir).unwrap().flatten() {
        let path = entry.path();
        if path.is_dir() {
            rust_files(&path, out);
        } else if path.extension().is_some_and(|e| e == "rs") {
            out.push(path);
        }
    }
}

/// Renders use the bundled font set only: no `load_system_fonts()` call in
/// any crate that draws a slide (a comment naming it is fine).
#[test]
fn no_vendored_renderer_loads_system_fonts() {
    for krate in ["zavora-slide-render", "zavora-slide-pdf", "zavora-slide"] {
        let mut files = Vec::new();
        rust_files(&vendor(krate).join("src"), &mut files);
        assert!(!files.is_empty(), "{krate} is vendored");
        for file in files {
            let text = std::fs::read_to_string(&file).unwrap();
            for (n, line) in text.lines().enumerate() {
                let code = line.split("//").next().unwrap();
                assert!(
                    !code.contains("load_system_fonts") && !code.contains("load_fonts_dir"),
                    "{}:{} loads host fonts: renders would differ between hosts",
                    file.display(),
                    n + 1
                );
            }
        }
    }
}

/// Tables and charts added to a deck opened from bytes are saved, in the same
/// session or later ones, beside everything the file already held. Upstream
/// dropped a table (the surgical save serialised the slide DOM and the table
/// lives only in the build model) and re-authored a slide that gained a chart
/// from that model, dropping the tables, charts and pictures it had read from
/// the file.
#[test]
fn tables_and_charts_added_to_opened_decks_survive_and_keep_what_was_there() {
    let l = limits();
    let reopen = |b: &[u8]| Deck::open(b, &l).unwrap();
    let mut d = Deck::new(&l);
    let s = d.add_slide(SlideLayout::Blank).unwrap();
    d.add_text(s, "keep me", Rect::inches(1.0, 0.5, 3.0, 1.0))
        .unwrap();
    let mut bytes = d.save().unwrap();

    // Session 2: a table.
    let mut o = reopen(&bytes);
    let t = o
        .add_table(0, 2, 2, Rect::inches(1.0, 1.5, 4.0, 1.0))
        .unwrap();
    o.set_table_cell(0, t, 1, 1, "cell").unwrap();
    bytes = o.save().unwrap();
    // Session 3: a chart on the slide that holds the table.
    let mut o = reopen(&bytes);
    o.add_chart(0, &chart(), Rect::inches(1.0, 3.0, 5.0, 3.0))
        .unwrap();
    bytes = o.save().unwrap();
    // Session 4: a picture, then a second table and a text box.
    let mut o = reopen(&bytes);
    o.add_image(0, TINY_PNG, Rect::inches(7.0, 0.5, 1.0, 1.0))
        .unwrap();
    o.add_text(0, "later", Rect::inches(1.0, 6.5, 3.0, 0.5))
        .unwrap();
    let t2 = o
        .add_table(0, 1, 1, Rect::inches(6.0, 3.0, 2.0, 0.5))
        .unwrap();
    o.set_table_cell(0, t2, 0, 0, "second").unwrap();
    bytes = o.save().unwrap();

    let facts = reopen(&bytes).facts().unwrap();
    let f = &facts[0];
    assert_eq!(f.tables.len(), 2, "{f:?}");
    assert_eq!(f.tables[0].cells[1][1], "cell");
    assert_eq!(f.tables[1].cells[0][0], "second");
    assert_eq!(f.charts.len(), 1, "{f:?}");
    assert_eq!(f.charts[0].series[0].1, vec![Some(1.0), Some(2.0)]);
    for text in ["keep me", "later"] {
        assert!(
            f.shapes.iter().any(|s| s.text == text),
            "{text}: {:?}",
            f.shapes
        );
    }
    assert_eq!(
        f.shapes
            .iter()
            .filter(|s| s.kind == elitea_office_core::ShapeKind::Picture)
            .count(),
        1
    );
    // Shape ids on the slide are unique (the model numbers from 2 on every
    // slide; the patch renumbers above the file's own).
    let xml = entries(&bytes)
        .into_iter()
        .find(|(n, _)| n == "ppt/slides/slide1.xml")
        .map(|(_, b)| String::from_utf8(b).unwrap())
        .unwrap();
    let mut ids: Vec<u32> = xml
        .split("<p:cNvPr id=\"")
        .skip(1)
        .map(|r| r.split('"').next().unwrap().parse().unwrap())
        .collect();
    let all = ids.len();
    ids.sort_unstable();
    ids.dedup();
    assert_eq!(ids.len(), all, "duplicate shape ids: {xml}");
    // And a render of it still works.
    assert!(
        reopen(&bytes)
            .render_preview(0)
            .unwrap()
            .starts_with(b"\x89PNG")
    );
}

/// The three patches only count if the lock resolves the vendored copy: a
/// path-patched package has no `source` line, a registry package has one.
/// `cargo` drops a patch that no dependant accepts (a version moved out of
/// range) and only prints a warning.
#[test]
fn every_lock_resolves_the_patched_crates_to_their_copies() {
    let root = PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("../../..");
    let locks = [
        root.join("libs/rust/Cargo.lock"),
        root.join("services/elitea-worker-rust/Cargo.lock"),
    ];
    for krate in ["zavora-slide", "zavora-slide-render", "zavora-slide-pdf"] {
        let manifest = std::fs::read_to_string(vendor(krate).join("Cargo.toml")).unwrap();
        let version = manifest
            .lines()
            .skip_while(|l| l.trim() != "[package]")
            .find_map(|l| l.strip_prefix("version = \""))
            .map(|v| v.trim_end_matches('"').to_owned())
            .expect("a vendored version");
        for lock in &locks {
            let text = std::fs::read_to_string(lock).unwrap();
            let block = text
                .split("\n\n")
                .find(|b| b.contains(&format!("name = \"{krate}\"\n")))
                .unwrap_or_else(|| panic!("{}: no {krate}", lock.display()));
            assert!(
                block.contains(&format!("version = \"{version}\"")),
                "{}: {krate} is not the vendored {version}:\n{block}",
                lock.display()
            );
            assert!(
                !block.contains("source ="),
                "{}: {krate} resolves from a registry, so its patch entry was dropped:\n{block}",
                lock.display()
            );
        }
    }
}

/// The patched copy computes table sizes with saturating arithmetic. (The span
/// of a cell is bounded earlier, by the gate at open: `TableSpan`.)
#[test]
fn a_table_with_very_large_sizes_is_drawn() {
    let l = limits();
    let mut d = Deck::new(&l);
    let s = d.add_slide(SlideLayout::Blank).unwrap();
    d.add_table(s, 2, 2, Rect::inches(1.0, 1.5, 4.0, 1.0))
        .unwrap();
    let good = d.save().unwrap();
    let slide = String::from_utf8(
        entries(&good)
            .into_iter()
            .find(|(n, _)| n == "ppt/slides/slide1.xml")
            .unwrap()
            .1,
    )
    .unwrap();
    assert!(slide.contains("<a:gridCol w=\""), "{slide}");
    // Widths and heights of this size are legal numbers: 17 digits.
    let big = "21474836471143000".to_owned();
    let mut hostile = String::new();
    let mut rest = slide.as_str();
    while let Some(i) = rest
        .find("<a:gridCol w=\"")
        .or_else(|| rest.find("<a:tr h=\""))
    {
        let tag_end = rest[i..].find("=\"").unwrap() + i + 2;
        let value_end = rest[tag_end..].find('"').unwrap() + tag_end;
        hostile.push_str(&rest[..tag_end]);
        hostile.push_str(&big);
        rest = &rest[value_end..];
    }
    hostile.push_str(rest);
    let bytes = with_entry(&good, "ppt/slides/slide1.xml", hostile.into_bytes());

    let started = std::time::Instant::now();
    let d = Deck::open(&bytes, &l).expect("a table with large sizes opens");
    for r in [
        d.render_preview(0).map(|_| ()),
        d.export_pdf().map(|_| ()),
        d.to_markdown().map(|_| ()),
    ] {
        assert!(
            !matches!(r, Err(elitea_office_core::OfficeError::Internal(_))),
            "{r:?}"
        );
    }
    assert!(
        started.elapsed() < std::time::Duration::from_secs(5),
        "{:?}",
        started.elapsed()
    );
}
