//! What PowerPoint needs from a saved deck, and what a caller needs from the engine, checked on
//! every kind of part the writer can emit.
//!
//! The package checks are the ones that decide whether PowerPoint opens a file or offers to
//! repair it: every part has a content type (a `.jpg` picture with only a `jpeg` default was the
//! repair prompt), every relationship target exists, every `r:id` a slide names is in its
//! relationships, and a deck with speaker notes names its notes master in `presentation.xml`.
//! The editing checks run every editing call on a deck that was created and never saved, and the
//! reading checks reopen a saved deck and expect back what was written.

use std::collections::HashSet;
use std::io::Cursor;

use zavora_slide::{
    AutoFit, Bullet, BulletKind, ChartDataUpdate, ChartKind, ChartSpec, CoreProperties, Emu, Fill,
    ImageSrc, Layout, OutlineElement, Presentation, RenderFormat, RunFormat, SlideSize,
    SpacingValue, ThemeSpec, to_outline,
};
use zavora_slide_opc::OpcPackage;
use zavora_slide_oxml::{
    ClickAction, ColorSpec, ConnectorType, Document, FillSpec, FreeformPath, LineSpec,
};

/// A 2×2 PNG, correctly encoded (the PDF writer decodes it).
fn png() -> Vec<u8> {
    vec![
        137, 80, 78, 71, 13, 10, 26, 10, 0, 0, 0, 13, 73, 72, 68, 82, 0, 0, 0, 2, 0, 0, 0, 2, 8, 2,
        0, 0, 0, 253, 212, 154, 115, 0, 0, 0, 16, 73, 68, 65, 84, 120, 156, 99, 56, 33, 39, 7, 68,
        12, 16, 10, 0, 31, 38, 4, 17, 162, 143, 34, 175, 0, 0, 0, 0, 73, 69, 78, 68, 174, 66, 96,
        130,
    ]
}

/// Bytes a JPEG starts with: enough for the type check, which reads the first bytes.
fn jpeg() -> Vec<u8> {
    vec![
        0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, b'J', b'F', b'I', b'F', 0x00,
    ]
}

fn gif() -> Vec<u8> {
    let mut data = b"GIF89a".to_vec();
    data.extend_from_slice(&[0x01, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x3B]);
    data
}

fn resolve(base_part: &str, target: &str) -> String {
    if target.starts_with('/') {
        return target.to_string();
    }
    let dir = base_part.rsplit_once('/').map(|(d, _)| d).unwrap_or("");
    let mut segs: Vec<&str> = Vec::new();
    for s in dir.split('/').chain(target.split('/')) {
        match s {
            "" | "." => {}
            ".." => {
                segs.pop();
            }
            other => segs.push(other),
        }
    }
    format!("/{}", segs.join("/"))
}

/// Every `r:id`/`r:embed`/`r:link` attribute value in an XML part.
fn referenced_ids(xml: &str) -> Vec<String> {
    let mut ids = Vec::new();
    for attr in ["r:id=\"", "r:embed=\"", "r:link=\"", "r:pict=\""] {
        let mut rest = xml;
        while let Some(at) = rest.find(attr) {
            rest = &rest[at + attr.len()..];
            if let Some(end) = rest.find('"') {
                ids.push(rest[..end].to_string());
            }
        }
    }
    ids
}

/// The package checks PowerPoint's repair prompt comes from. Panics with the first problem.
fn assert_package_valid(bytes: &[u8]) -> OpcPackage {
    let pkg = OpcPackage::from_reader(Cursor::new(bytes)).unwrap();
    let names: Vec<String> = pkg.part_names().map(str::to_string).collect();
    for name in &names {
        assert!(
            pkg.content_types.content_type_for(name).is_some(),
            "part {name} has no content type"
        );
        if name.ends_with(".xml") {
            let xml = pkg.get_part(name).unwrap();
            Document::parse(xml).unwrap_or_else(|e| panic!("{name} is not well-formed: {e}"));
        }
    }
    // An override for a part that does not exist is a broken package too.
    let types = String::from_utf8(pkg.content_types.to_xml().unwrap()).unwrap();
    let mut rest = types.as_str();
    while let Some(at) = rest.find("PartName=\"") {
        rest = &rest[at + 10..];
        let end = rest.find('"').unwrap();
        let part = &rest[..end];
        assert!(
            pkg.get_part(part).is_some(),
            "content type override for missing part {part}"
        );
    }
    for rel in &pkg.package_rels.items {
        let target = resolve("/", &rel.target);
        assert!(
            pkg.get_part(&target).is_some(),
            "dangling package rel {target}"
        );
    }
    for (part, rels) in &pkg.part_rels {
        assert!(
            pkg.get_part(part).is_some(),
            "relationships for missing part {part}"
        );
        let mut ids = HashSet::new();
        for rel in &rels.items {
            assert!(
                ids.insert(rel.id.clone()),
                "{part}: duplicate rel id {}",
                rel.id
            );
            if rel.target_mode.as_deref() == Some("External") {
                continue;
            }
            let target = resolve(part, &rel.target);
            assert!(
                pkg.get_part(&target).is_some(),
                "{part}: {} -> {} does not exist",
                rel.id,
                rel.target
            );
        }
        // Every relationship id the part's XML names is one of its relationships.
        if part.ends_with(".xml") {
            let xml = String::from_utf8_lossy(pkg.get_part(part).unwrap()).into_owned();
            for id in referenced_ids(&xml) {
                assert!(
                    ids.contains(&id),
                    "{part} names {id}, which is not in its .rels"
                );
            }
        }
    }
    for part in names.iter().filter(|n| n.starts_with("/ppt/slides/")) {
        let xml = String::from_utf8_lossy(pkg.get_part(part).unwrap()).into_owned();
        assert!(
            referenced_ids(&xml).is_empty() || pkg.get_part_rels(part).is_some(),
            "{part} names relationships but has no .rels"
        );
        // Shape ids are unique within a slide.
        let mut seen = HashSet::new();
        let mut rest = xml.as_str();
        while let Some(at) = rest.find("<p:cNvPr id=\"") {
            rest = &rest[at + 13..];
            let id = &rest[..rest.find('"').unwrap()];
            assert!(
                seen.insert(id.to_string()),
                "{part}: shape id {id} used twice"
            );
        }
    }
    // A deck with notes names its notes master.
    if names.iter().any(|n| n.starts_with("/ppt/notesSlides/")) {
        let pres =
            String::from_utf8_lossy(pkg.get_part("/ppt/presentation.xml").unwrap()).into_owned();
        assert!(
            pres.contains("<p:notesMasterIdLst>"),
            "notes slides without notesMasterIdLst"
        );
        let master = pres.find("<p:sldMasterIdLst>").unwrap();
        let notes = pres.find("<p:notesMasterIdLst>").unwrap();
        let slides = pres.find("<p:sldIdLst>").unwrap_or(usize::MAX);
        assert!(
            master < notes && notes < slides,
            "presentation.xml list order"
        );
    }
    pkg
}

fn chart_spec(kind: ChartKind) -> ChartSpec {
    ChartSpec {
        kind,
        categories: vec!["Q1".into(), "Q2".into(), "Q3".into()],
        series: vec![
            ("North".into(), vec![3.0, 5.0, 4.0]),
            ("South".into(), vec![2.0, 4.0, 6.0]),
        ],
        title: Some("Revenue".into()),
        legend_position: Some("b".into()),
        data_labels: false,
    }
}

fn scratch(name: &str) -> std::path::PathBuf {
    let dir = std::env::temp_dir().join(format!("zs-compat-{}-{name}", std::process::id()));
    std::fs::create_dir_all(&dir).unwrap();
    dir
}

/// S-1: a picture is stored under an extension whose content type the package declares — for
/// a `.jpg` file, a `.jpeg` path, raw JPEG bytes, a PNG, a GIF, and as a background.
#[test]
fn every_image_kind_has_a_content_type_on_a_new_and_an_opened_deck() {
    let dir = scratch("images");
    std::fs::write(dir.join("photo.jpg"), jpeg()).unwrap();
    std::fs::write(dir.join("photo.jpeg"), jpeg()).unwrap();
    std::fs::write(dir.join("logo.png"), png()).unwrap();

    let mut deck = Presentation::new();
    deck.add_slide(Layout::Blank);
    {
        let mut s = deck.slide_mut(0).unwrap();
        for name in ["photo.jpg", "photo.jpeg", "logo.png"] {
            s.add_image(
                ImageSrc::Path(dir.join(name)),
                Emu::inches(1.0),
                Emu::inches(1.0),
                Emu::inches(2.0),
                Emu::inches(2.0),
            )
            .unwrap();
        }
        s.add_image(
            ImageSrc::Bytes {
                data: jpeg(),
                ext: "jpg".into(),
            },
            Emu(0),
            Emu(0),
            Emu(10),
            Emu(10),
        )
        .unwrap();
        s.insert_image_bytes(&gif(), Emu(0), Emu(0), Emu(10), Emu(10))
            .unwrap();
        s.set_background_image(ImageSrc::Path(dir.join("photo.jpg")))
            .unwrap();
    }
    let created = deck.save_to_buffer().unwrap();
    let pkg = assert_package_valid(&created);
    let media: Vec<&str> = pkg
        .part_names()
        .filter(|n| n.starts_with("/ppt/media/"))
        .collect();
    assert!(media.iter().any(|m| m.ends_with(".jpeg")), "{media:?}");
    assert!(media.iter().any(|m| m.ends_with(".png")), "{media:?}");
    assert!(media.iter().any(|m| m.ends_with(".gif")), "{media:?}");
    assert_eq!(
        pkg.content_types
            .content_type_for(media.iter().find(|m| m.ends_with(".jpeg")).unwrap()),
        Some("image/jpeg")
    );

    // The same pictures added to a deck opened from a file.
    let mut opened = Presentation::open_from_bytes(&created).unwrap();
    opened.add_slide(Layout::Blank);
    {
        let mut s = opened.slide_mut(1).unwrap();
        s.add_image(
            ImageSrc::Path(dir.join("photo.jpg")),
            Emu(0),
            Emu(0),
            Emu(10),
            Emu(10),
        )
        .unwrap();
        s.set_background(Fill::Picture {
            data: png(),
            ext: "png".into(),
        });
    }
    {
        let mut s = opened.slide_mut(0).unwrap();
        s.add_image(
            ImageSrc::Bytes {
                data: jpeg(),
                ext: "jpeg".into(),
            },
            Emu(0),
            Emu(0),
            Emu(10),
            Emu(10),
        )
        .unwrap();
    }
    assert_package_valid(&opened.save_to_buffer().unwrap());
    std::fs::remove_dir_all(&dir).ok();
}

/// Every part kind the writer emits — slides, notes, notes master and its theme, charts with
/// embedded workbooks, media, core properties — on a new deck, after a save and reopen, and after
/// structural edits of the reopened deck.
#[test]
fn every_part_kind_is_declared_and_linked() {
    let mut deck = Presentation::new();
    for _ in 0..3 {
        deck.add_slide(Layout::TitleContent);
    }
    for (i, kind) in [
        ChartKind::ClusteredColumn,
        ChartKind::Pie,
        ChartKind::Scatter,
    ]
    .into_iter()
    .enumerate()
    {
        let index = deck.next_chart_index();
        let mut s = deck.slide_mut(i).unwrap();
        s.set_title(&format!("Slide {i}")).unwrap();
        s.set_notes(&format!("Notes {i}\nsecond line"));
        s.add_chart(
            &chart_spec(kind),
            Emu::inches(1.0),
            Emu::inches(2.0),
            Emu::inches(6.0),
            Emu::inches(4.0),
            index,
        )
        .unwrap();
    }
    deck.set_core_properties(&CoreProperties {
        title: Some("Compat".into()),
        ..Default::default()
    });
    let created = deck.save_to_buffer().unwrap();
    let pkg = assert_package_valid(&created);
    assert!(pkg.get_part("/ppt/notesMasters/notesMaster1.xml").is_some());
    assert!(
        pkg.get_part("/ppt/embeddings/Microsoft_Excel_Worksheet1.xlsx")
            .is_some()
    );

    let mut opened = Presentation::open_from_bytes(&created).unwrap();
    opened.duplicate_slide(0).unwrap();
    opened.move_slide(3, 0).unwrap();
    opened.delete_slide(2).unwrap();
    let index = opened.next_chart_index();
    opened
        .slide_mut(1)
        .unwrap()
        .add_chart(
            &chart_spec(ChartKind::Line),
            Emu(0),
            Emu(0),
            Emu::inches(3.0),
            Emu::inches(2.0),
            index,
        )
        .unwrap();
    let edited = opened.save_to_buffer().unwrap();
    let pkg = assert_package_valid(&edited);
    // The copy has notes of its own rather than sharing its original's part.
    let notes: Vec<&str> = pkg
        .part_names()
        .filter(|n| n.starts_with("/ppt/notesSlides/"))
        .collect();
    assert_eq!(notes.len(), 3, "{notes:?}");
}

/// A reopened deck that gains its first speaker notes gains a notes master, named in
/// `presentation.xml` — PowerPoint's own structure, which Quick Look also needs.
#[test]
fn first_notes_on_an_opened_deck_add_a_notes_master() {
    let mut deck = Presentation::new();
    deck.add_slide(Layout::TitleContent);
    deck.slide_mut(0).unwrap().set_title("No notes").unwrap();
    let mut opened = Presentation::open_from_bytes(&deck.save_to_buffer().unwrap()).unwrap();
    opened.slide_mut(0).unwrap().set_notes("Added later");
    let bytes = opened.save_to_buffer().unwrap();
    let pkg = assert_package_valid(&bytes);
    assert!(
        pkg.part_names()
            .any(|n| n.starts_with("/ppt/notesMasters/")),
        "a notes master was added"
    );
    let reread = Presentation::open_from_bytes(&bytes).unwrap();
    assert_eq!(reread.slide(0).unwrap().notes(), Some("Added later"));
    // The rest of the slide is untouched: its title is still there.
    assert_eq!(reread.slide(0).unwrap().shapes()[0].text, "No notes");
}

/// S-2: every editing call works on a deck that was created and never saved.
#[test]
fn every_editing_call_works_on_a_new_deck() {
    let mut deck = Presentation::new();
    deck.add_slide(Layout::TitleContent);
    deck.add_slide(Layout::Blank);
    let chart_index = deck.next_chart_index();
    let mut s = deck.slide_mut(0).unwrap();
    s.set_title("Title").unwrap(); // shape 0
    s.add_bullets(&[Bullet::new("one"), Bullet::new("two")])
        .unwrap(); // shape 1
    let text = s
        .add_text_box(
            "box",
            Emu::inches(1.0),
            Emu::inches(5.0),
            Emu::inches(3.0),
            Emu::inches(1.0),
        )
        .index(); // shape 2
    assert_eq!(text, 2);
    let table = s.add_table(
        2,
        2,
        Emu::inches(5.0),
        Emu::inches(1.0),
        Emu::inches(4.0),
        Emu::inches(2.0),
    );
    let table_idx = s.table_shape_index(table).unwrap(); // shape 3
    let picture = s
        .add_image(
            ImageSrc::Bytes {
                data: png(),
                ext: "png".into(),
            },
            Emu::inches(9.0),
            Emu::inches(4.0),
            Emu::inches(2.0),
            Emu::inches(2.0),
        )
        .unwrap(); // shape 4
    let chart = s
        .add_chart(
            &chart_spec(ChartKind::ClusteredBar),
            Emu(0),
            Emu(0),
            Emu::inches(4.0),
            Emu::inches(3.0),
            chart_index,
        )
        .unwrap(); // shape 5
    let star = s
        .add_autoshape_preset("star5", 0, 0, 914_400, 914_400)
        .unwrap();
    let connector = s
        .add_connector(ConnectorType::Elbow, 0, 0, 914_400, 914_400)
        .unwrap();
    let mut path = FreeformPath::new(100, 100);
    path.line_to(100, 0).line_to(0, 100).close();
    let freeform = s.add_freeform(&path, 0, 0, 914_400, 914_400).unwrap();
    assert_eq!(
        (table_idx, picture, chart, star, connector, freeform),
        (3, 4, 5, 6, 7, 8)
    );

    // Paragraphs and runs.
    s.add_paragraph(1, "three").unwrap();
    s.insert_paragraph(1, 0, "zero").unwrap();
    s.move_paragraph(1, 0, 3).unwrap();
    s.delete_paragraph(1, 3).unwrap();
    s.set_paragraph_alignment(1, 0, "ctr").unwrap();
    s.set_paragraph_level(1, 1, 1).unwrap();
    s.set_paragraph_space_before(1, 0, SpacingValue::Points(600))
        .unwrap();
    s.set_paragraph_space_after(1, 0, SpacingValue::Points(600))
        .unwrap();
    s.set_paragraph_line_spacing(1, 0, SpacingValue::Percent(120_000))
        .unwrap();
    s.set_paragraph_bullet(1, 0, &BulletKind::Char("–".into()))
        .unwrap();
    s.add_run(2, 0, " more").unwrap();
    s.edit_run_text(2, 0, 1, " extra").unwrap();
    s.add_line_break(2, 0, None).unwrap();
    s.add_run(2, 0, "after").unwrap();
    s.delete_run(2, 0, 2).unwrap();
    s.format_run(
        2,
        0,
        0,
        &RunFormat {
            bold: Some(true),
            color: Some("C00000".into()),
            ..Default::default()
        },
    )
    .unwrap();
    s.format_placeholder(
        "title",
        RunFormat {
            italic: Some(true),
            ..Default::default()
        },
    )
    .unwrap();
    s.set_autofit(
        2,
        &AutoFit::ShrinkToFit {
            font_scale: Some(90_000),
        },
    )
    .unwrap();
    s.add_paragraph(star, "Star").unwrap();
    // Shapes.
    s.set_shape_geometry(2, 914_400, 4_572_000, 2_743_200, 914_400, Some(0))
        .unwrap();
    s.set_shape_fill(
        star,
        &FillSpec::Solid {
            color: ColorSpec::Rgb("FFC000".into()),
        },
    )
    .unwrap();
    s.set_shape_line(
        star,
        &LineSpec::Styled {
            color: ColorSpec::Rgb("000000".into()),
            width_emu: 12_700,
            dash: Some("dash".into()),
        },
    )
    .unwrap();
    // Tables.
    s.table_set_cell_text(table_idx, 0, 0, "H").unwrap();
    s.table_add_row(table_idx, 457_200).unwrap();
    s.table_add_column(table_idx, 914_400).unwrap();
    s.table_merge_cells(table_idx, 1, 0, 1, 1).unwrap();
    s.table_split_cell(table_idx, 1, 0).unwrap();
    s.table_set_column_width(table_idx, 0, 1_828_800).unwrap();
    s.table_set_row_height(table_idx, 0, 457_200).unwrap();
    s.table_set_cell_fill(table_idx, 0, 0, "DDEBF7").unwrap();
    s.table_remove_row(table_idx, 2).unwrap();
    s.table_remove_column(table_idx, 2).unwrap();
    s.set_table_cell(table, 1, 1, "v").unwrap();
    // Pictures.
    s.set_image_crop(picture, 10_000, 0, 10_000, 0).unwrap();
    s.set_image_rotation(picture, 15.0).unwrap();
    // Links and footer.
    s.set_run_hyperlink(2, 0, 0, "https://example.com").unwrap();
    s.set_shape_hyperlink(star, "https://example.com/star")
        .unwrap();
    s.set_footer_text("Confidential").unwrap();
    s.set_footer_visible(true).unwrap();
    s.reorder_shape(star, 0).unwrap();
    s.delete_shape(8).unwrap();
    s.set_shape_click_action(
        0,
        &ClickAction::ExternalUrl {
            r_id: "rId999".into(),
        },
    )
    .ok();
    // The click action above names a relationship the caller did not add; replace it.
    deck.slide_mut(0)
        .unwrap()
        .set_shape_hyperlink(0, "https://example.com/0")
        .unwrap();
    deck.set_shape_jump(0, 1, 1).unwrap();
    // The star moved to the bottom of the z-order, so the chart is one place further up.
    deck.set_chart_data(
        0,
        chart + 1,
        &ChartDataUpdate {
            categories: vec!["A".into(), "B".into()],
            series: vec![("Only".into(), vec![1.0, 2.0])],
        },
    )
    .unwrap();

    let bytes = deck.save_to_buffer().unwrap();
    assert_package_valid(&bytes);
    let reread = Presentation::open_from_bytes(&bytes).unwrap();
    let shapes = reread.slide(0).unwrap().shapes();
    let kinds: Vec<&str> = shapes.iter().map(|s| s.kind.as_str()).collect();
    assert_eq!(
        kinds,
        [
            "shape",
            "title",
            "body",
            "textbox",
            "table",
            "picture",
            "chart",
            "connector",
            "ftr"
        ],
        "{shapes:#?}"
    );
    assert_eq!(shapes[1].text, "Title");
    // "zero" was inserted first, moved last, then deleted.
    assert_eq!(shapes[2].text, "one\ntwo\nthree");
    // Run 2 was the line break, which was deleted.
    assert_eq!(shapes[3].text, "box extraafter");
    assert_eq!(shapes[0].text, "Star");
    assert_eq!(shapes[8].text, "Confidential");
    assert_eq!(shapes[4].table, Some((2, 2)));
    assert_eq!(shapes[4].text, "H\t\n\tv");
    let outline = to_outline(&reread);
    let chart = outline.slides[0]
        .elements
        .iter()
        .find_map(|e| match e {
            OutlineElement::Chart {
                categories, series, ..
            } => Some((categories.clone(), series.clone())),
            _ => None,
        })
        .unwrap();
    assert_eq!(chart.0, ["A", "B"]);
    assert_eq!(chart.1[0].values, [1.0, 2.0]);
}

/// S-3: reading a reopened deck returns what was written: titles, body paragraphs with levels,
/// text boxes, tables and notes, at the shape indices the editing calls take.
#[test]
fn a_reopened_deck_reads_back_what_was_written() {
    let mut deck = Presentation::new();
    deck.add_slide(Layout::TitleContent);
    {
        let mut s = deck.slide_mut(0).unwrap();
        s.set_title("T").unwrap();
        s.add_bullets(&[
            Bullet::new("a"),
            Bullet {
                text: "b".into(),
                level: 1,
                bold: false,
            },
        ])
        .unwrap();
        s.add_text_box("box", Emu(0), Emu(0), Emu::inches(2.0), Emu::inches(1.0));
        let t = s.add_table(
            2,
            2,
            Emu(0),
            Emu::inches(3.0),
            Emu::inches(4.0),
            Emu::inches(1.0),
        );
        s.set_table_cell(t, 0, 0, "x").unwrap();
        s.set_notes("speaker");
    }
    let reread = Presentation::open_from_bytes(&deck.save_to_buffer().unwrap()).unwrap();
    let slide = reread.slide(0).unwrap();
    let shapes = slide.shapes();
    assert_eq!(
        shapes
            .iter()
            .map(|s| (s.index, s.kind.as_str(), s.text.as_str()))
            .collect::<Vec<_>>(),
        [
            (0, "title", "T"),
            (1, "body", "a\nb"),
            (2, "textbox", "box"),
            (3, "table", "x\t\n\t"),
        ]
    );
    assert_eq!(shapes[1].paragraphs[1].level, 1);
    assert_eq!(slide.notes(), Some("speaker"));
    let outline = to_outline(&reread);
    assert_eq!(outline.slides[0].title.as_deref(), Some("T"));
    assert_eq!(outline.slides[0].title_shape_idx, Some(0));
    let md = reread.to_markdown();
    assert!(md.contains("## Slide 1: T"), "{md}");
    assert!(md.contains("  - b"), "{md}");
    assert!(md.contains("**textbox:** box"), "{md}");
    assert!(md.contains("> **Note:** speaker"), "{md}");
}

/// S-4: the render of a reopened deck draws its pictures and charts, and a chart is drawn as a
/// chart on a new deck too.
#[test]
fn renders_draw_pictures_and_charts_on_new_and_reopened_decks() {
    use zavora_slide::Item;
    let mut deck = Presentation::new();
    deck.add_slide(Layout::Blank);
    let index = deck.next_chart_index();
    {
        let mut s = deck.slide_mut(0).unwrap();
        s.add_image(
            ImageSrc::Bytes {
                data: png(),
                ext: "png".into(),
            },
            Emu(0),
            Emu(0),
            Emu::inches(2.0),
            Emu::inches(2.0),
        )
        .unwrap();
        s.add_chart(
            &chart_spec(ChartKind::Line),
            Emu::inches(3.0),
            Emu(0),
            Emu::inches(6.0),
            Emu::inches(4.0),
            index,
        )
        .unwrap();
    }
    let reopened = Presentation::open_from_bytes(&deck.save_to_buffer().unwrap()).unwrap();
    for (label, pres) in [("new", &deck), ("reopened", &reopened)] {
        let scene = pres.slide(0).unwrap().scene();
        assert!(
            scene.items.iter().any(|i| matches!(i, Item::Image { .. })),
            "{label}: the picture is drawn"
        );
        let paths = scene
            .items
            .iter()
            .filter(|i| matches!(i, Item::Path { closed: false, .. }))
            .count();
        assert!(paths >= 2, "{label}: the line chart's lines are drawn");
        let labels: Vec<String> = scene
            .items
            .iter()
            .filter_map(|i| match i {
                Item::Text { lines, .. } => Some(lines[0].text.clone()),
                _ => None,
            })
            .collect();
        for expected in ["Revenue", "Q1", "Q3", "North", "South"] {
            assert!(
                labels.iter().any(|l| l == expected),
                "{label}: {expected} in {labels:?}"
            );
        }
        let png = pres.render_slide(0, RenderFormat::Png).unwrap();
        assert!(png.starts_with(&[0x89, b'P', b'N', b'G']));
    }
    assert!(reopened.to_pdf_bytes().unwrap().starts_with(b"%PDF"));
}

/// Changing the theme or the slide size of an opened deck edits those parts in place; the slides,
/// pictures and charts stay. (Both used to rebuild the deck from its text alone.)
#[test]
fn theme_and_size_changes_keep_an_opened_deck() {
    let mut deck = Presentation::new();
    deck.add_slide(Layout::Blank);
    let index = deck.next_chart_index();
    {
        let mut s = deck.slide_mut(0).unwrap();
        s.add_image(
            ImageSrc::Bytes {
                data: png(),
                ext: "png".into(),
            },
            Emu(0),
            Emu(0),
            Emu(100),
            Emu(100),
        )
        .unwrap();
        s.add_chart(
            &chart_spec(ChartKind::Pie),
            Emu(0),
            Emu(0),
            Emu::inches(3.0),
            Emu::inches(3.0),
            index,
        )
        .unwrap();
    }
    let mut opened = Presentation::open_from_bytes(&deck.save_to_buffer().unwrap()).unwrap();
    opened
        .apply_theme(&ThemeSpec {
            accent: Some("#112233".into()),
            heading_font: Some("Georgia \"Bold\"".into()),
            ..Default::default()
        })
        .unwrap();
    opened.set_slide_size(SlideSize::Standard);
    let bytes = opened.save_to_buffer().unwrap();
    let pkg = assert_package_valid(&bytes);
    let theme =
        String::from_utf8_lossy(pkg.get_part("/ppt/theme/theme1.xml").unwrap()).into_owned();
    assert!(
        theme.contains("<a:accent1><a:srgbClr val=\"112233\"/></a:accent1>"),
        "{theme}"
    );
    assert!(theme.contains("typeface=\"Georgia &quot;Bold&quot;\""));
    let pres = String::from_utf8_lossy(pkg.get_part("/ppt/presentation.xml").unwrap()).into_owned();
    assert!(pres.contains("cx=\"9144000\""), "{pres}");
    let kinds: Vec<String> = Presentation::open_from_bytes(&bytes)
        .unwrap()
        .slide(0)
        .unwrap()
        .shapes()
        .into_iter()
        .map(|s| s.kind)
        .collect();
    assert_eq!(kinds, ["picture", "chart"]);
    assert!(matches!(
        opened.apply_theme(&ThemeSpec {
            accent: Some("blue".into()),
            ..Default::default()
        }),
        Err(zavora_slide::SlideError::InvalidInput(_))
    ));
}

/// S-5: a footer can be set on a new deck and on a reopened one; it is a footer placeholder
/// that reads back.
#[test]
fn a_footer_can_be_set_on_new_and_reopened_decks() {
    let mut deck = Presentation::new();
    deck.add_slide(Layout::TitleContent);
    deck.slide_mut(0).unwrap().set_footer_text("Draft").unwrap();
    let bytes = deck.save_to_buffer().unwrap();
    assert_package_valid(&bytes);
    let mut opened = Presentation::open_from_bytes(&bytes).unwrap();
    opened.add_slide(Layout::Blank);
    opened
        .slide_mut(1)
        .unwrap()
        .set_footer_text("Second")
        .unwrap();
    opened
        .slide_mut(0)
        .unwrap()
        .set_footer_text("Final")
        .unwrap();
    let reread = Presentation::open_from_bytes(&opened.save_to_buffer().unwrap()).unwrap();
    for (i, text) in [(0, "Final"), (1, "Second")] {
        let footer = reread
            .slide(i)
            .unwrap()
            .shapes()
            .into_iter()
            .find(|s| s.kind == "ftr")
            .unwrap();
        assert_eq!(footer.text, text);
    }
}

/// S-6: document properties set on a new deck read back before saving, and a second call keeps
/// what the first set.
#[test]
fn document_properties_of_a_new_deck_read_back() {
    let mut deck = Presentation::new();
    deck.set_core_properties(&CoreProperties {
        title: Some("Plan".into()),
        ..Default::default()
    });
    deck.set_core_properties(&CoreProperties {
        author: Some("Ana".into()),
        ..Default::default()
    });
    let props = deck.core_properties();
    assert_eq!(
        (props.title.as_deref(), props.author.as_deref()),
        (Some("Plan"), Some("Ana"))
    );
    let reread = Presentation::open_from_bytes(&deck.save_to_buffer().unwrap()).unwrap();
    assert_eq!(reread.core_properties().title.as_deref(), Some("Plan"));
}

/// S-8: rotating a picture refuses a table; rotating a table through its geometry writes the
/// frame's own transform, never a `p:spPr` inside a graphic frame.
#[test]
fn rotation_stays_inside_the_schema() {
    let mut deck = Presentation::new();
    deck.add_slide(Layout::Blank);
    let mut s = deck.slide_mut(0).unwrap();
    let t = s.add_table(1, 1, Emu(0), Emu(0), Emu(914_400), Emu(914_400));
    let idx = s.table_shape_index(t).unwrap();
    assert!(s.set_image_rotation(idx, 10.0).is_err());
    s.set_shape_geometry(idx, 0, 0, 914_400, 914_400, Some(600_000))
        .unwrap();
    assert!(s.set_shape_fill(idx, &FillSpec::None).is_err());
    let xml = String::from_utf8(deck.slides_for_test()[0].to_xml()).unwrap();
    let frame = &xml[xml.find("<p:graphicFrame>").unwrap()..];
    assert!(!frame.contains("<p:spPr>"), "{frame}");
    assert!(frame.contains("<p:xfrm rot=\"600000\">"), "{frame}");
}

/// S-10: a slide id whose relationship names no slide is not read as a slide, and saving drops
/// it from the slide list.
#[test]
fn a_dangling_slide_id_is_not_a_slide() {
    let mut deck = Presentation::new();
    deck.add_slide(Layout::Blank);
    deck.add_slide(Layout::Blank);
    let mut pkg = OpcPackage::from_reader(Cursor::new(deck.save_to_buffer().unwrap())).unwrap();
    let pres = String::from_utf8(pkg.get_part("/ppt/presentation.xml").unwrap().to_vec()).unwrap();
    let pres = pres.replace(
        "</p:sldIdLst>",
        "<p:sldId id=\"999\" r:id=\"rId77\"/></p:sldIdLst>",
    );
    pkg.set_part("/ppt/presentation.xml", pres.into_bytes());
    let mut buf = Cursor::new(Vec::new());
    pkg.write_to(&mut buf).unwrap();
    let opened = Presentation::open_from_bytes(&buf.into_inner()).unwrap();
    assert_eq!(opened.slide_count(), 2);
    let saved = opened.save_to_buffer().unwrap();
    let pkg = assert_package_valid(&saved);
    let pres = String::from_utf8_lossy(pkg.get_part("/ppt/presentation.xml").unwrap()).into_owned();
    assert!(!pres.contains("rId77"), "{pres}");
}

/// Text edits and geometry edits take the same shape index: a picture before a text box does not
/// shift which shape a paragraph lands in.
#[test]
fn one_shape_index_names_one_shape_for_every_call() {
    let mut deck = Presentation::new();
    deck.add_slide(Layout::Blank);
    let mut s = deck.slide_mut(0).unwrap();
    let picture = s
        .add_image(
            ImageSrc::Bytes {
                data: png(),
                ext: "png".into(),
            },
            Emu(0),
            Emu(0),
            Emu(10),
            Emu(10),
        )
        .unwrap();
    let text = s
        .add_text_box("x", Emu(0), Emu(0), Emu(10), Emu(10))
        .index();
    assert_eq!((picture, text), (0, 1));
    s.add_paragraph(text, "y").unwrap();
    let err = s.add_paragraph(picture, "z").unwrap_err().to_string();
    assert!(err.contains("is a picture and has no text frame"), "{err}");
    assert_eq!(s.shapes()[1].text, "x\ny");
}

/// Values that would make XML outside the schema, or break it, are refused or escaped.
#[test]
fn hostile_values_do_not_break_the_xml() {
    let mut deck = Presentation::new();
    deck.add_slide(Layout::Blank);
    let mut s = deck.slide_mut(0).unwrap();
    let b = s
        .add_text_box("<&>", Emu(0), Emu(0), Emu(10), Emu(10))
        .index();
    assert!(s.add_autoshape_preset("notAShape", 0, 0, 10, 10).is_err());
    assert!(s.set_paragraph_alignment(b, 0, "middle").is_err());
    s.set_paragraph_bullet(b, 0, &BulletKind::Char("\"<".into()))
        .unwrap();
    s.format_run(
        b,
        0,
        0,
        &RunFormat {
            lang: Some("en\"US".into()),
            ..Default::default()
        },
    )
    .unwrap();
    assert_package_valid(&deck.save_to_buffer().unwrap());
}

/// A paragraph is drawn in its first run's formatting even when that run has none of its own; a
/// line break starts a new line; each line of a text box's text is its own paragraph.
#[test]
fn text_is_drawn_line_by_line_in_the_first_runs_formatting() {
    use zavora_slide::Item;
    let mut deck = Presentation::new();
    deck.add_slide(Layout::Blank);
    {
        let mut s = deck.slide_mut(0).unwrap();
        let b = s
            .add_text_box("x", Emu(0), Emu(0), Emu::inches(8.0), Emu::inches(2.0))
            .index();
        // add_paragraph writes a run with no properties of its own.
        s.add_paragraph(b, "plain").unwrap();
        s.add_run(b, 1, " bold").unwrap();
        s.format_run(
            b,
            1,
            1,
            &RunFormat {
                bold: Some(true),
                ..Default::default()
            },
        )
        .unwrap();
        s.add_line_break(b, 1, None).unwrap();
        s.add_run(b, 1, "after").unwrap();
        s.add_text_box(
            "one\ntwo",
            Emu(0),
            Emu::inches(3.0),
            Emu::inches(8.0),
            Emu::inches(2.0),
        );
    }
    let slide = deck.slide(0).unwrap();
    assert_eq!(
        slide.shapes()[1].paragraphs.len(),
        2,
        "one paragraph per line"
    );
    let lines: Vec<(String, bool)> = slide
        .scene()
        .items
        .iter()
        .filter_map(|i| match i {
            Item::Text { lines, .. } => Some(lines.iter().map(|l| (l.text.clone(), l.bold))),
            _ => None,
        })
        .flatten()
        .collect();
    let expected = [
        ("x", false),
        ("plain bold", false),
        ("after", false),
        ("one", false),
        ("two", false),
    ];
    assert_eq!(
        lines,
        expected.map(|(t, b)| (t.to_string(), b)).to_vec(),
        "lines as drawn"
    );
}
