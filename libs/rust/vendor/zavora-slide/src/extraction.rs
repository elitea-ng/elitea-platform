//! Structured extraction of deck content for programmatic consumers.
//!
//! Provides [`to_outline`] which walks a presentation's slides in reading order,
//! extracting titles, body paragraphs (with indent level), tables (as grids),
//! shape text, alt-text, and speaker notes into a serde-serializable
//! [`DeckOutline`].

use serde::{Deserialize, Serialize};

use crate::Presentation;

/// A structured outline of an entire deck.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct DeckOutline {
    /// Per-slide outlines in presentation order.
    pub slides: Vec<SlideOutline>,
}

/// A structured outline of a single slide.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct SlideOutline {
    /// 1-based slide number.
    pub number: usize,
    /// Slide title text (from the title placeholder), if any.
    pub title: Option<String>,
    /// The shape index of the title placeholder, if any.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub title_shape_idx: Option<usize>,
    /// Content elements in reading order.
    pub elements: Vec<OutlineElement>,
    /// Speaker notes text, if any.
    pub notes: Option<String>,
}

/// An individual content element extracted from a slide. `shape_idx` is the index the editing
/// calls take for the shape the element came from.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(tag = "type")]
pub enum OutlineElement {
    /// A paragraph of a body, subtitle or other content placeholder, with its indent level.
    Paragraph {
        text: String,
        /// Indent level (0 = top-level).
        level: u8,
        #[serde(default)]
        shape_idx: usize,
        /// The paragraph's index within its shape.
        #[serde(default)]
        para_idx: usize,
    },
    /// A table represented as a grid of cell strings (row-major).
    Table {
        rows: usize,
        cols: usize,
        /// Cell contents in row-major order (`rows * cols` entries).
        cells: Vec<String>,
        #[serde(default)]
        shape_idx: usize,
    },
    /// Text from a non-placeholder shape (text box or auto-shape), or from a footer.
    ShapeText {
        /// "textbox", "shape" or "footer".
        kind: String,
        text: String,
        #[serde(default)]
        shape_idx: usize,
    },
    /// Alt-text (description) of a picture or other shape.
    AltText {
        text: String,
        #[serde(default)]
        shape_idx: usize,
    },
    /// A chart, with the values it caches.
    Chart {
        /// The chart type element: "barChart", "lineChart", "pieChart", ...
        kind: String,
        title: Option<String>,
        categories: Vec<String>,
        series: Vec<OutlineSeries>,
        #[serde(default)]
        shape_idx: usize,
    },
}

/// One series of a chart.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct OutlineSeries {
    pub name: String,
    pub values: Vec<f64>,
}

/// Extract a structured [`DeckOutline`] from a presentation.
///
/// Walks each slide's shapes in z-order (reading order), collecting the title, the paragraphs
/// of content placeholders with their levels, text boxes and shapes, footers, tables as grids,
/// charts with their values, alt text, and speaker notes. Every element carries the shape index
/// the editing calls take.
pub fn to_outline(presentation: &Presentation) -> DeckOutline {
    let slides_data = presentation.slides_for_test();
    let mut slides = Vec::with_capacity(slides_data.len());

    for (i, slide_data) in slides_data.iter().enumerate() {
        let mut title: Option<String> = None;
        let mut title_shape_idx = None;
        let mut elements: Vec<OutlineElement> = Vec::new();
        let frames = slide_data.dom.all_shapes();

        for shape in slide_data.shapes() {
            let shape_idx = shape.index;
            match shape.kind.as_str() {
                "title" | "ctrTitle" => {
                    if title.is_none() && !shape.text.is_empty() {
                        title = Some(shape.text.clone());
                        title_shape_idx = Some(shape_idx);
                    } else if !shape.text.is_empty() {
                        elements.push(OutlineElement::ShapeText {
                            kind: shape.kind.clone(),
                            text: shape.text.clone(),
                            shape_idx,
                        });
                    }
                }
                // Slide-number and date placeholders hold generated text, not content.
                "sldNum" | "dt" => {}
                "ftr" => {
                    if !shape.text.is_empty() {
                        elements.push(OutlineElement::ShapeText {
                            kind: "footer".into(),
                            text: shape.text.clone(),
                            shape_idx,
                        });
                    }
                }
                "textbox" | "shape" => {
                    if !shape.text.is_empty() {
                        elements.push(OutlineElement::ShapeText {
                            kind: shape.kind.clone(),
                            text: shape.text.clone(),
                            shape_idx,
                        });
                    }
                }
                "table" => {
                    let (rows, cols) = shape.table.unwrap_or((0, 0));
                    let mut cells: Vec<String> = Vec::with_capacity(rows * cols);
                    for line in shape.text.split('\n').take(rows) {
                        let mut row: Vec<String> = line.split('\t').map(String::from).collect();
                        row.resize(cols, String::new());
                        cells.extend(row);
                    }
                    cells.resize(rows * cols, String::new());
                    elements.push(OutlineElement::Table {
                        rows,
                        cols,
                        cells,
                        shape_idx,
                    });
                }
                "chart" => {
                    let summary = frames
                        .get(shape_idx)
                        .and_then(|frame| frame.find_descendant(b"chart"))
                        .and_then(|chart| chart.attr(b"r:id"))
                        .and_then(|id| slide_data.media.get(&*String::from_utf8_lossy(id)))
                        .and_then(|xml| crate::from_dom::chart_summary(xml));
                    if let Some(summary) = summary {
                        elements.push(OutlineElement::Chart {
                            kind: summary.kind,
                            title: summary.title,
                            categories: summary.categories,
                            series: summary
                                .series
                                .into_iter()
                                .map(|(name, values)| OutlineSeries { name, values })
                                .collect(),
                            shape_idx,
                        });
                    }
                }
                "picture" | "connector" | "group" | "graphic" => {}
                // A body, subtitle, object or other content placeholder.
                _ => {
                    for (para_idx, para) in shape.paragraphs.iter().enumerate() {
                        if !para.text.is_empty() {
                            elements.push(OutlineElement::Paragraph {
                                text: para.text.clone(),
                                level: para.level,
                                shape_idx,
                                para_idx,
                            });
                        }
                    }
                }
            }
            if let Some(alt) = &shape.alt_text {
                elements.push(OutlineElement::AltText {
                    text: alt.clone(),
                    shape_idx,
                });
            }
        }

        slides.push(SlideOutline {
            number: i + 1,
            title,
            title_shape_idx,
            elements,
            notes: slide_data.notes.clone(),
        });
    }

    DeckOutline { slides }
}

/// Produce a Markdown rendering of the deck, equal-or-richer than `markitdown`.
///
/// Output format:
/// - Slide boundaries marked with `---` (horizontal rule) between slides
/// - Each slide headed with `## Slide N: {title}` (or `## Slide N` if untitled)
/// - Body paragraphs rendered as bullet lists (`- ` for level 0, `  - ` for deeper)
/// - Tables rendered as Markdown tables with `|` separators and header row separator
/// - Speaker notes rendered as blockquotes (`> **Note:** ...`)
/// - Shape text included with a label (`**{kind}:** ...`)
/// - Alt-text included in brackets (`[Alt: ...]`)
pub fn to_markdown(presentation: &Presentation) -> String {
    let outline = to_outline(presentation);
    let mut out = String::new();

    for (i, slide) in outline.slides.iter().enumerate() {
        // Slide separator (between slides, not before the first)
        if i > 0 {
            out.push_str("\n---\n\n");
        }

        // Slide header
        match &slide.title {
            Some(title) => out.push_str(&format!("## Slide {}: {}\n\n", slide.number, title)),
            None => out.push_str(&format!("## Slide {}\n\n", slide.number)),
        }

        // Content elements
        for element in &slide.elements {
            match element {
                OutlineElement::Paragraph { text, level, .. } => {
                    let indent = "  ".repeat(*level as usize);
                    // A line break inside a paragraph continues the same bullet.
                    let text = text.replace('\n', &format!("\n{indent}  "));
                    out.push_str(&format!("{indent}- {text}\n"));
                }
                OutlineElement::Table {
                    rows, cols, cells, ..
                } => {
                    if *rows == 0 || *cols == 0 {
                        continue;
                    }
                    // Header row
                    out.push('|');
                    for c in 0..*cols {
                        let cell = cells.get(c).map(String::as_str).unwrap_or("");
                        out.push_str(&format!(" {} |", table_cell(cell)));
                    }
                    out.push('\n');
                    // Separator row
                    out.push('|');
                    for _ in 0..*cols {
                        out.push_str(" --- |");
                    }
                    out.push('\n');
                    // Data rows
                    for r in 1..*rows {
                        out.push('|');
                        for c in 0..*cols {
                            let cell = cells.get(r * cols + c).map(String::as_str).unwrap_or("");
                            out.push_str(&format!(" {} |", table_cell(cell)));
                        }
                        out.push('\n');
                    }
                    out.push('\n');
                }
                OutlineElement::ShapeText { kind, text, .. } => {
                    out.push_str(&format!("**{kind}:** {text}\n\n"));
                }
                OutlineElement::AltText { text, .. } => {
                    out.push_str(&format!("[Alt: {text}]\n\n"));
                }
                OutlineElement::Chart {
                    kind,
                    title,
                    categories,
                    series,
                    ..
                } => {
                    let name = title.as_deref().unwrap_or("untitled");
                    out.push_str(&format!("**chart ({kind}):** {name}\n\n"));
                    // A scatter chart has no categories; its columns are point numbers.
                    let columns = series
                        .iter()
                        .map(|one| one.values.len())
                        .chain([categories.len()])
                        .max()
                        .unwrap_or(0);
                    out.push_str("| Series |");
                    for c in 0..columns {
                        match categories.get(c) {
                            Some(category) => out.push_str(&format!(" {} |", table_cell(category))),
                            None => out.push_str(&format!(" {} |", c + 1)),
                        }
                    }
                    out.push_str("\n| --- |");
                    for _ in 0..columns {
                        out.push_str(" --- |");
                    }
                    out.push('\n');
                    for one in series {
                        out.push_str(&format!("| {} |", table_cell(&one.name)));
                        for c in 0..columns {
                            match one.values.get(c) {
                                Some(value) => out.push_str(&format!(" {value} |")),
                                None => out.push_str("  |"),
                            }
                        }
                        out.push('\n');
                    }
                    out.push('\n');
                }
            }
        }

        // Speaker notes as blockquote
        if let Some(notes) = &slide.notes {
            let notes = notes.replace('\n', "\n> ");
            out.push_str(&format!("> **Note:** {notes}\n\n"));
        }
    }

    out
}

/// Escape a value for a Markdown table cell: pipes and line breaks would end the cell or row.
fn table_cell(text: &str) -> String {
    text.replace('|', "\\|").replace('\n', "<br>")
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::{Bullet, Emu, Layout, Presentation};

    #[test]
    fn empty_deck_produces_empty_outline() {
        let p = Presentation::new();
        let outline = to_outline(&p);
        assert_eq!(outline.slides.len(), 0);
    }

    #[test]
    fn single_slide_with_title_and_bullets() {
        let mut p = Presentation::new();
        p.add_slide(Layout::TitleContent);
        {
            let mut s = p.slide_mut(0).unwrap();
            s.set_title("Hello World").unwrap();
            s.add_bullets(&[
                Bullet::new("First point"),
                Bullet {
                    text: "Sub point".into(),
                    level: 1,
                    bold: false,
                },
                Bullet::new("Second point"),
            ])
            .unwrap();
        }
        let outline = to_outline(&p);
        assert_eq!(outline.slides.len(), 1);

        let slide = &outline.slides[0];
        assert_eq!(slide.number, 1);
        assert_eq!(slide.title.as_deref(), Some("Hello World"));

        // Body paragraphs
        assert_eq!(slide.elements.len(), 3);
        assert_eq!(
            slide.elements[0],
            OutlineElement::Paragraph {
                text: "First point".into(),
                level: 0,
                shape_idx: 1,
                para_idx: 0,
            }
        );
        assert_eq!(
            slide.elements[1],
            OutlineElement::Paragraph {
                text: "Sub point".into(),
                level: 1,
                shape_idx: 1,
                para_idx: 1,
            }
        );
        assert_eq!(
            slide.elements[2],
            OutlineElement::Paragraph {
                text: "Second point".into(),
                level: 0,
                shape_idx: 1,
                para_idx: 2,
            }
        );
    }

    #[test]
    fn slide_with_notes() {
        let mut p = Presentation::new();
        p.add_slide(Layout::TitleContent);
        {
            let mut s = p.slide_mut(0).unwrap();
            s.set_title("Noted").unwrap();
            s.set_notes("Speaker notes here");
        }
        let outline = to_outline(&p);
        assert_eq!(
            outline.slides[0].notes.as_deref(),
            Some("Speaker notes here")
        );
    }

    #[test]
    fn slide_with_table() {
        let mut p = Presentation::new();
        p.add_slide(Layout::TitleContent);
        {
            let mut s = p.slide_mut(0).unwrap();
            let tid = s.add_table(2, 3, Emu(0), Emu(0), Emu(5000000), Emu(2000000));
            s.set_table_cell(tid, 0, 0, "A1").unwrap();
            s.set_table_cell(tid, 0, 1, "B1").unwrap();
            s.set_table_cell(tid, 0, 2, "C1").unwrap();
            s.set_table_cell(tid, 1, 0, "A2").unwrap();
            s.set_table_cell(tid, 1, 1, "B2").unwrap();
            s.set_table_cell(tid, 1, 2, "C2").unwrap();
        }
        let outline = to_outline(&p);
        let slide = &outline.slides[0];

        // Find the table element
        let table_el = slide
            .elements
            .iter()
            .find(|e| matches!(e, OutlineElement::Table { .. }));
        assert!(table_el.is_some());
        match table_el.unwrap() {
            OutlineElement::Table {
                rows, cols, cells, ..
            } => {
                assert_eq!(*rows, 2);
                assert_eq!(*cols, 3);
                assert_eq!(cells, &["A1", "B1", "C1", "A2", "B2", "C2"]);
            }
            _ => unreachable!(),
        }
    }

    #[test]
    fn slide_with_text_box() {
        let mut p = Presentation::new();
        p.add_slide(Layout::TitleContent);
        {
            let mut s = p.slide_mut(0).unwrap();
            s.add_text_box(
                "Extra info",
                Emu(100000),
                Emu(100000),
                Emu(2000000),
                Emu(500000),
            );
        }
        let outline = to_outline(&p);
        let slide = &outline.slides[0];

        let shape_text = slide
            .elements
            .iter()
            .find(|e| matches!(e, OutlineElement::ShapeText { .. }));
        assert!(shape_text.is_some());
        match shape_text.unwrap() {
            OutlineElement::ShapeText { kind, text, .. } => {
                assert_eq!(kind, "textbox");
                assert_eq!(text, "Extra info");
            }
            _ => unreachable!(),
        }
    }

    #[test]
    fn outline_serializes_to_json() {
        let mut p = Presentation::new();
        p.add_slide(Layout::TitleContent);
        {
            let mut s = p.slide_mut(0).unwrap();
            s.set_title("JSON Test").unwrap();
            s.add_bullets(&[Bullet::new("Item 1")]).unwrap();
        }
        let outline = to_outline(&p);
        let json = serde_json::to_string_pretty(&outline).unwrap();
        assert!(json.contains("\"JSON Test\""));
        assert!(json.contains("\"Item 1\""));

        // Round-trip: deserialize back
        let parsed: DeckOutline = serde_json::from_str(&json).unwrap();
        assert_eq!(parsed, outline);
    }

    #[test]
    fn multiple_slides_numbered_correctly() {
        let mut p = Presentation::new();
        p.add_slide(Layout::TitleContent);
        p.add_slide(Layout::TitleContent);
        p.add_slide(Layout::TitleContent);
        {
            let mut s = p.slide_mut(0).unwrap();
            s.set_title("Slide One").unwrap();
        }
        {
            let mut s = p.slide_mut(2).unwrap();
            s.set_title("Slide Three").unwrap();
        }
        let outline = to_outline(&p);
        assert_eq!(outline.slides.len(), 3);
        assert_eq!(outline.slides[0].number, 1);
        assert_eq!(outline.slides[1].number, 2);
        assert_eq!(outline.slides[2].number, 3);
        assert_eq!(outline.slides[0].title.as_deref(), Some("Slide One"));
        assert_eq!(outline.slides[1].title, None);
        assert_eq!(outline.slides[2].title.as_deref(), Some("Slide Three"));
    }

    // --- to_markdown tests ---

    #[test]
    fn markdown_title_and_bullets() {
        let mut p = Presentation::new();
        p.add_slide(Layout::TitleContent);
        {
            let mut s = p.slide_mut(0).unwrap();
            s.set_title("Hello World").unwrap();
            s.add_bullets(&[
                Bullet::new("First point"),
                Bullet {
                    text: "Sub point".into(),
                    level: 1,
                    bold: false,
                },
                Bullet::new("Second point"),
            ])
            .unwrap();
        }
        let md = to_markdown(&p);
        assert!(
            md.contains("## Slide 1: Hello World"),
            "slide header with title"
        );
        assert!(md.contains("- First point"), "top-level bullet");
        assert!(md.contains("  - Sub point"), "indented bullet");
        assert!(md.contains("- Second point"), "second top-level bullet");
    }

    #[test]
    fn markdown_tables_rendered_as_markdown_tables() {
        let mut p = Presentation::new();
        p.add_slide(Layout::TitleContent);
        {
            let mut s = p.slide_mut(0).unwrap();
            let tid = s.add_table(2, 3, Emu(0), Emu(0), Emu(5000000), Emu(2000000));
            s.set_table_cell(tid, 0, 0, "Name").unwrap();
            s.set_table_cell(tid, 0, 1, "Age").unwrap();
            s.set_table_cell(tid, 0, 2, "City").unwrap();
            s.set_table_cell(tid, 1, 0, "Alice").unwrap();
            s.set_table_cell(tid, 1, 1, "30").unwrap();
            s.set_table_cell(tid, 1, 2, "NYC").unwrap();
        }
        let md = to_markdown(&p);
        assert!(md.contains("| Name | Age | City |"), "header row");
        assert!(md.contains("| --- | --- | --- |"), "separator row");
        assert!(md.contains("| Alice | 30 | NYC |"), "data row");
    }

    #[test]
    fn markdown_notes_as_blockquotes() {
        let mut p = Presentation::new();
        p.add_slide(Layout::TitleContent);
        {
            let mut s = p.slide_mut(0).unwrap();
            s.set_title("Noted").unwrap();
            s.set_notes("Remember to mention the deadline");
        }
        let md = to_markdown(&p);
        assert!(
            md.contains("> **Note:** Remember to mention the deadline"),
            "notes rendered as blockquote"
        );
    }

    #[test]
    fn markdown_slide_boundaries() {
        let mut p = Presentation::new();
        p.add_slide(Layout::TitleContent);
        p.add_slide(Layout::TitleContent);
        p.add_slide(Layout::TitleContent);
        {
            let mut s = p.slide_mut(0).unwrap();
            s.set_title("First").unwrap();
        }
        {
            let mut s = p.slide_mut(1).unwrap();
            s.set_title("Second").unwrap();
        }
        {
            let mut s = p.slide_mut(2).unwrap();
            s.set_title("Third").unwrap();
        }
        let md = to_markdown(&p);
        // Should have --- separators between slides
        assert!(md.contains("---"), "slide separator present");
        // Count separators: should be 2 for 3 slides
        let separator_count = md.matches("\n---\n").count();
        assert_eq!(separator_count, 2, "two separators for three slides");
        // All slide headers present
        assert!(md.contains("## Slide 1: First"));
        assert!(md.contains("## Slide 2: Second"));
        assert!(md.contains("## Slide 3: Third"));
    }

    #[test]
    fn markdown_multiple_slides_correct_separators() {
        let mut p = Presentation::new();
        p.add_slide(Layout::TitleContent);
        p.add_slide(Layout::TitleContent);
        {
            let mut s = p.slide_mut(0).unwrap();
            s.set_title("Intro").unwrap();
            s.add_bullets(&[Bullet::new("Welcome")]).unwrap();
            s.set_notes("Opening remarks");
        }
        {
            let mut s = p.slide_mut(1).unwrap();
            s.set_title("Data").unwrap();
            let tid = s.add_table(2, 2, Emu(0), Emu(0), Emu(4000000), Emu(2000000));
            s.set_table_cell(tid, 0, 0, "X").unwrap();
            s.set_table_cell(tid, 0, 1, "Y").unwrap();
            s.set_table_cell(tid, 1, 0, "1").unwrap();
            s.set_table_cell(tid, 1, 1, "2").unwrap();
        }
        let md = to_markdown(&p);
        // First slide content
        assert!(md.contains("## Slide 1: Intro"));
        assert!(md.contains("- Welcome"));
        assert!(md.contains("> **Note:** Opening remarks"));
        // Separator
        assert!(md.contains("---"));
        // Second slide content
        assert!(md.contains("## Slide 2: Data"));
        assert!(md.contains("| X | Y |"));
        assert!(md.contains("| 1 | 2 |"));
    }

    #[test]
    fn markdown_shape_text_included() {
        let mut p = Presentation::new();
        p.add_slide(Layout::TitleContent);
        {
            let mut s = p.slide_mut(0).unwrap();
            s.add_text_box(
                "Extra info",
                Emu(100000),
                Emu(100000),
                Emu(2000000),
                Emu(500000),
            );
        }
        let md = to_markdown(&p);
        assert!(
            md.contains("**textbox:** Extra info"),
            "shape text with label"
        );
    }

    #[test]
    fn markdown_keeps_breaks_notes_and_scatter_charts_well_formed() {
        use crate::chart::{ChartKind, ChartSpec};

        let mut p = Presentation::new();
        p.add_slide(Layout::TitleContent);
        let index = p.next_chart_index();
        {
            let mut s = p.slide_mut(0).unwrap();
            s.add_bullets(&[Bullet::new("First line")]).unwrap();
            s.add_line_break(0, 0, None).unwrap();
            s.add_run(0, 0, "second line").unwrap();
            s.set_notes("Line one\nLine two");
            let spec = ChartSpec {
                kind: ChartKind::Scatter,
                categories: vec!["1".into(), "2".into(), "3".into()],
                series: vec![("Price | volume".into(), vec![3.0, 5.0, 4.0])],
                title: Some("Spread".into()),
                legend_position: None,
                data_labels: false,
            };
            s.add_chart(&spec, Emu(0), Emu(0), Emu(4_000_000), Emu(3_000_000), index)
                .unwrap();
        }
        let md = to_markdown(&p);
        assert!(md.contains("- First line\n  second line\n"), "{md}");
        assert!(md.contains("> **Note:** Line one\n> Line two\n"), "{md}");
        assert!(md.contains("| Price \\| volume | 3 | 5 | 4 |"), "{md}");
        // Every row of the chart table has as many cells as its header.
        let rows: Vec<&str> = md.lines().filter(|l| l.starts_with("| ")).collect();
        let cells = |row: &str| row.replace("\\|", "").matches('|').count();
        assert!(rows.iter().all(|row| cells(row) == cells(rows[0])), "{md}");
    }

    #[test]
    fn markdown_empty_deck() {
        let p = Presentation::new();
        let md = to_markdown(&p);
        assert!(md.is_empty(), "empty deck produces empty markdown");
    }
}
