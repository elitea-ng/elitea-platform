//! Malformed and hostile packages: opening, reading, drawing and saving them
//! returns errors, never panics, and never reaches outside the package.

use std::io::{Cursor, Read, Write};
use std::panic::{AssertUnwindSafe, catch_unwind};

use zavora_slide::{PackageLimits, Presentation, RenderFormat, SlideError};
use zavora_slide_opc::OpcError;

const SAMPLE: &str = "tests/corpus/powerpoint_sample.pptx";
const CHART: &str = "tests/corpus/deck_with_a_chart.pptx";

/// The entries of a ZIP archive, in archive order.
fn entries(bytes: &[u8]) -> Vec<(String, Vec<u8>)> {
    let mut archive = zip::ZipArchive::new(Cursor::new(bytes)).unwrap();
    (0..archive.len())
        .map(|i| {
            let mut entry = archive.by_index(i).unwrap();
            let name = entry.name().unwrap().into_owned();
            let mut data = Vec::new();
            entry.read_to_end(&mut data).unwrap();
            (name, data)
        })
        .collect()
}

fn zip_of(entries: &[(String, Vec<u8>)]) -> Vec<u8> {
    let mut writer = zip::ZipWriter::new(Cursor::new(Vec::new()));
    let options = zip::write::SimpleFileOptions::default()
        .compression_method(zip::CompressionMethod::Deflated);
    for (name, data) in entries {
        writer.start_file(name.as_str(), options).unwrap();
        writer.write_all(data).unwrap();
    }
    writer.finish().unwrap().into_inner()
}

/// Everything a caller can do with an opened deck that reads its content.
fn exercise(bytes: &[u8]) {
    let Ok(deck) = Presentation::open_from_bytes(bytes) else {
        return;
    };
    for index in 0..deck.slide_count() {
        if let Ok(slide) = deck.slide(index) {
            let scene = slide.scene();
            let _ = zavora_slide::qa::analyze_layout(&scene);
            let _ = zavora_slide::design_lint(&scene);
            let _ = slide.shapes();
            let _ = slide.notes();
        }
        let _ = deck.render_slide(index, RenderFormat::Svg);
    }
    let _ = deck.to_markdown();
    let _ = zavora_slide::to_outline(&deck);
    let _ = deck.core_properties();
    let _ = deck.save_to_buffer();
}

/// A small deterministic generator, so a failure names a mutation that reproduces.
struct XorShift(u64);

impl XorShift {
    fn next(&mut self) -> u64 {
        self.0 ^= self.0 << 13;
        self.0 ^= self.0 >> 7;
        self.0 ^= self.0 << 17;
        self.0
    }

    fn below(&mut self, bound: usize) -> usize {
        (self.next() % bound.max(1) as u64) as usize
    }
}

#[test]
fn mutated_parts_never_panic() {
    let mut failures = Vec::new();
    for deck in [SAMPLE, CHART] {
        let original = entries(&std::fs::read(deck).unwrap());
        let mut rng = XorShift(0x9E37_79B9_7F4A_7C15);
        for (index, (name, data)) in original.iter().enumerate() {
            if !(name.ends_with(".xml") || name.ends_with(".rels")) || data.is_empty() {
                continue;
            }
            let mut variants: Vec<(String, Vec<u8>)> = [4, 2, 1]
                .iter()
                .map(|quarter| {
                    let cut = data.len() * quarter / 5;
                    (format!("truncated to {cut}"), data[..cut].to_vec())
                })
                .collect();
            for round in 0..6 {
                let mut mutated = data.clone();
                for _ in 0..1 + round {
                    let at = rng.below(mutated.len());
                    mutated[at] = *[b'<', b'>', b'"', b'&', b'/', b'=', 0, 0xFF, b'9']
                        .get(rng.below(9))
                        .unwrap();
                }
                variants.push((format!("byte mutation {round}"), mutated));
            }
            variants.push(("emptied".into(), Vec::new()));

            for (what, bytes) in variants {
                let mut package = original.clone();
                package[index].1 = bytes;
                let zipped = zip_of(&package);
                if catch_unwind(AssertUnwindSafe(|| exercise(&zipped))).is_err() {
                    failures.push(format!("{deck}: {name} {what}"));
                }
            }
        }
    }
    assert!(failures.is_empty(), "panicked on: {failures:#?}");
}

#[test]
fn truncated_and_foreign_archives_are_errors() {
    let bytes = std::fs::read(SAMPLE).unwrap();
    for cut in [0, 4, 22, bytes.len() / 2, bytes.len() - 1] {
        let result = catch_unwind(|| Presentation::open_from_bytes(&bytes[..cut]).is_err());
        assert_eq!(result.ok(), Some(true), "truncated to {cut} bytes");
    }
    assert!(Presentation::open_from_bytes(b"not a zip at all").is_err());
}

#[test]
fn a_slide_listed_twice_is_refused() {
    let mut package = entries(&std::fs::read(SAMPLE).unwrap());
    let presentation = package
        .iter_mut()
        .find(|(name, _)| name == "ppt/presentation.xml")
        .unwrap();
    let xml = String::from_utf8(presentation.1.clone()).unwrap();
    let doubled = xml.replace(
        "<p:sldId id=\"256\" r:id=\"rId7\"/>",
        "<p:sldId id=\"256\" r:id=\"rId7\"/><p:sldId id=\"300\" r:id=\"rId7\"/>",
    );
    assert_ne!(xml, doubled, "the corpus deck lists slide rId7 first");
    presentation.1 = doubled.into_bytes();

    match Presentation::open_from_bytes(&zip_of(&package)) {
        Err(SlideError::InvalidInput(message)) => assert!(message.contains("more than once")),
        Err(other) => panic!("expected InvalidInput, got {other}"),
        Ok(_) => panic!("a slide listed twice opened"),
    }
}

#[test]
fn package_limits_reach_the_presentation_api() {
    let bytes = std::fs::read(SAMPLE).unwrap();
    let tight = PackageLimits {
        max_total_size: 1024,
        ..PackageLimits::default()
    };
    assert!(matches!(
        Presentation::open_from_bytes_with_limits(&bytes, &tight),
        Err(SlideError::Opc(OpcError::LimitExceeded(_)))
    ));
    assert!(Presentation::open_from_bytes_with_limits(&bytes, &PackageLimits::default()).is_ok());
}

#[test]
fn an_external_picture_link_is_never_read() {
    // A PNG on disk that a hostile deck points at through an external relationship.
    let dir = std::env::temp_dir().join(format!("zslide-external-{}", std::process::id()));
    std::fs::create_dir_all(&dir).unwrap();
    let secret = dir.join("secret.png");
    let png = {
        let mut buf = Vec::new();
        let mut encoder = png::Encoder::new(&mut buf, 2, 2);
        encoder.set_color(png::ColorType::Rgba);
        encoder.set_depth(png::BitDepth::Eight);
        let mut writer = encoder.write_header().unwrap();
        writer.write_image_data(&[7u8; 16]).unwrap();
        drop(writer);
        buf
    };
    std::fs::write(&secret, &png).unwrap();

    let mut package = entries(&std::fs::read(SAMPLE).unwrap());
    let target = format!("file://{}", secret.display());
    for (name, data) in package.iter_mut() {
        if name == "ppt/slides/_rels/slide1.xml.rels" {
            let rels = String::from_utf8(data.clone()).unwrap().replace(
                "</Relationships>",
                &format!(
                    "<Relationship Id=\"rId99\" \
                     Type=\"http://schemas.openxmlformats.org/officeDocument/2006/relationships/image\" \
                     Target=\"{target}\" TargetMode=\"External\"/></Relationships>"
                ),
            );
            *data = rels.into_bytes();
        }
        if name == "ppt/slides/slide1.xml" {
            let slide = String::from_utf8(data.clone()).unwrap().replace(
                "</p:spTree>",
                "<p:pic><p:nvPicPr><p:cNvPr id=\"9\" name=\"Linked\"/><p:cNvPicPr/><p:nvPr/></p:nvPicPr>\
                 <p:blipFill><a:blip r:embed=\"rId99\" r:link=\"rId99\"/><a:stretch><a:fillRect/></a:stretch></p:blipFill>\
                 <p:spPr><a:xfrm><a:off x=\"0\" y=\"0\"/><a:ext cx=\"914400\" cy=\"914400\"/></a:xfrm>\
                 <a:prstGeom prst=\"rect\"><a:avLst/></a:prstGeom></p:spPr></p:pic></p:spTree>",
            );
            *data = slide.into_bytes();
        }
    }

    let deck = Presentation::open_from_bytes(&zip_of(&package)).unwrap();
    let svg = String::from_utf8(deck.render_slide(0, RenderFormat::Svg).unwrap()).unwrap();
    std::fs::remove_dir_all(&dir).unwrap();
    assert!(
        !svg.contains("data:image"),
        "a picture outside the package was drawn"
    );
}
