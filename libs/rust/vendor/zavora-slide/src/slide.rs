//! Slide model and editing handle.
//!
//! Every slide is held as the XML tree of its slide part ([`SlideDom`]), whether it was created
//! here or opened from a file. Authoring calls write into that tree, reading calls read it back,
//! and saving serializes it. A new slide therefore accepts every edit an opened one does, and a
//! slide reads back the titles, text and shapes that were written — at the shape indices the
//! editing calls take.

use std::collections::{HashMap, HashSet};
use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering};

use zavora_slide_oxml::xml::Element;
use zavora_slide_oxml::{Paragraph, Run, RunProps, Shape, SlideDom, TextBody};

use crate::error::{Result, SlideError};
use crate::units::Emu;

/// One bullet line for [`Slide::add_bullets`].
#[derive(Debug, Clone)]
pub struct Bullet {
    pub text: String,
    pub level: u8,
    pub bold: bool,
}

impl Bullet {
    pub fn new(text: impl Into<String>) -> Self {
        Self {
            text: text.into(),
            level: 0,
            bold: false,
        }
    }
}

/// A shape/slide fill.
#[derive(Debug, Clone, PartialEq)]
pub enum Fill {
    /// Solid color (hex, with or without `#`).
    Solid(String),
    /// A stretched picture fill (background only). `ext` is "png"/"jpg"/"jpeg".
    Picture { data: Vec<u8>, ext: String },
}

/// Source of an image to embed.
#[derive(Debug, Clone)]
pub enum ImageSrc {
    /// Read from a filesystem path (extension determines the format).
    Path(std::path::PathBuf),
    /// Raw bytes with an explicit extension ("png", "jpg", "jpeg").
    Bytes { data: Vec<u8>, ext: String },
}

/// Resolve an [`ImageSrc`] to (bytes, lowercased ext), validating the type.
///
/// The bytes decide the type, not the name: data is embedded only when it is a
/// PNG or JPEG image, and the extension written to the package is the one its
/// content calls for.
fn read_image(src: ImageSrc) -> Result<(Vec<u8>, String)> {
    let (data, ext) = match src {
        ImageSrc::Path(p) => {
            let ext = p
                .extension()
                .and_then(|e| e.to_str())
                .map(|e| e.to_ascii_lowercase())
                .ok_or_else(|| SlideError::InvalidInput("image path has no extension".into()))?;
            check_image_ext(&ext)?;
            // A FIFO or device named like an image would block the read or never end it.
            if !std::fs::metadata(&p)?.is_file() {
                return Err(SlideError::InvalidInput(format!(
                    "image path '{}' is not a regular file",
                    p.display()
                )));
            }
            (std::fs::read(&p)?, ext)
        }
        ImageSrc::Bytes { data, ext } => (data, ext.to_ascii_lowercase()),
    };
    check_image_ext(&ext)?;
    let ext = match ImageFormat::detect(&data) {
        Some(format @ (ImageFormat::Png | ImageFormat::Jpeg)) => format.extension().to_string(),
        Some(ImageFormat::Gif) | None => {
            return Err(SlideError::InvalidInput(format!(
                "the image data is not a PNG or JPEG image (declared as '{ext}'); \
                 convert it to PNG or JPEG first"
            )));
        }
    };
    Ok((data, ext))
}

fn check_image_ext(ext: &str) -> Result<()> {
    if matches!(ext, "png" | "jpg" | "jpeg") {
        Ok(())
    } else {
        Err(SlideError::InvalidInput(format!(
            "unsupported image type '{ext}'; use a PNG or JPEG image"
        )))
    }
}

/// Supported image formats for surgical insert (Req 10.4).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ImageFormat {
    Png,
    Jpeg,
    Gif,
}

impl ImageFormat {
    /// Detect image format from magic bytes.
    pub fn detect(data: &[u8]) -> Option<Self> {
        if data.len() >= 8 && data[..8] == [0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A] {
            Some(ImageFormat::Png)
        } else if data.len() >= 2 && data[..2] == [0xFF, 0xD8] {
            Some(ImageFormat::Jpeg)
        } else if data.len() >= 6 && (&data[..6] == b"GIF87a" || &data[..6] == b"GIF89a") {
            Some(ImageFormat::Gif)
        } else {
            None
        }
    }

    /// File extension for this format: the extension its media part is written with.
    pub fn extension(&self) -> &'static str {
        match self {
            ImageFormat::Png => "png",
            ImageFormat::Jpeg => "jpeg",
            ImageFormat::Gif => "gif",
        }
    }

    /// MIME content type for this format.
    pub fn content_type(&self) -> &'static str {
        match self {
            ImageFormat::Png => "image/png",
            ImageFormat::Jpeg => "image/jpeg",
            ImageFormat::Gif => "image/gif",
        }
    }
}

/// The content type `[Content_Types].xml` must declare for a media part with extension `ext`.
///
/// Every image extension the library writes or keeps is covered, `jpg` included: a part whose
/// extension has no content type makes PowerPoint offer to repair the whole file.
///
/// ```
/// use zavora_slide::media_content_type;
///
/// assert_eq!(media_content_type("jpg"), Some("image/jpeg"));
/// assert_eq!(media_content_type("JPEG"), Some("image/jpeg"));
/// assert_eq!(media_content_type("txt"), None);
/// ```
pub fn media_content_type(ext: &str) -> Option<&'static str> {
    Some(match ext.to_ascii_lowercase().as_str() {
        "png" => "image/png",
        "jpg" | "jpeg" | "jpe" => "image/jpeg",
        "gif" => "image/gif",
        "bmp" => "image/bmp",
        "tif" | "tiff" => "image/tiff",
        "svg" => "image/svg+xml",
        "emf" => "image/x-emf",
        "wmf" => "image/x-wmf",
        _ => return None,
    })
}

/// Compute a hex-encoded SHA-256 content hash of the given bytes.
fn content_hash(data: &[u8]) -> String {
    use sha2::{Digest, Sha256};
    Sha256::digest(data)
        .iter()
        .map(|b| format!("{b:02x}"))
        .collect()
}

/// Identifies a table on a slide: its position among the slide's tables, in z-order
/// (`TableId(0)` is the first table drawn).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct TableId(pub usize);

/// A relationship a slide's edits introduced, added to the slide's `.rels` on save.
///
/// Without it an `r:id` in the slide names nothing, and PowerPoint offers to repair the file.
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) enum PendingRel {
    /// An external hyperlink, as a run's or a shape's click target.
    Hyperlink { r_id: String, url: String },
    /// Another slide of the deck, by its identity, as a jump target.
    Slide { r_id: String, slide_uid: u64 },
    /// A picture: the media part it is stored in and its bytes.
    Media {
        r_id: String,
        part: String,
        data: Arc<[u8]>,
    },
}

impl PendingRel {
    pub(crate) fn r_id(&self) -> &str {
        match self {
            PendingRel::Hyperlink { r_id, .. }
            | PendingRel::Slide { r_id, .. }
            | PendingRel::Media { r_id, .. } => r_id,
        }
    }
}

/// A slide identity that survives reordering, duplication of other slides and saving.
pub(crate) fn next_slide_uid() -> u64 {
    static NEXT: AtomicU64 = AtomicU64::new(1);
    NEXT.fetch_add(1, Ordering::Relaxed)
}

/// A blank slide part: an empty shape tree on the master's colours.
pub(crate) fn blank_slide_xml() -> &'static [u8] {
    concat!(
        "<?xml version=\"1.0\" encoding=\"UTF-8\" standalone=\"yes\"?>\n",
        "<p:sld xmlns:a=\"http://schemas.openxmlformats.org/drawingml/2006/main\" ",
        "xmlns:r=\"http://schemas.openxmlformats.org/officeDocument/2006/relationships\" ",
        "xmlns:p=\"http://schemas.openxmlformats.org/presentationml/2006/main\">",
        "<p:cSld><p:spTree><p:nvGrpSpPr><p:cNvPr id=\"1\" name=\"\"/><p:cNvGrpSpPr/><p:nvPr/>",
        "</p:nvGrpSpPr><p:grpSpPr/></p:spTree></p:cSld>",
        "<p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sld>"
    )
    .as_bytes()
}

/// One slide: its shape tree, notes, and what saving it must add to the package.
#[derive(Debug, Clone)]
pub struct SlideData {
    /// The slide part as an editable tree — the one representation of the slide's content.
    pub(crate) dom: SlideDom,
    /// Speaker notes text, if any.
    pub notes: Option<String>,
    /// Identity used by jump links; unique within the process.
    pub(crate) uid: u64,
    /// Set when this slide is edited after being opened from a source package,
    /// so the save overlay rewrites just this slide (see `Presentation::save`).
    pub(crate) dirty: bool,
    /// Part path this slide was opened from (e.g. "/ppt/slides/slide3.xml").
    pub(crate) source_part: Option<String>,
    /// Original `<p:sldId>` identity (numeric id, presentation rel id) for a
    /// slide opened from an existing deck.
    pub(crate) sld_id: Option<(u32, String)>,
    /// For a slide duplicated from a source-backed slide: the original's part
    /// path, whose relationships are cloned so the copy references the same
    /// layout/media.
    pub(crate) clone_rels_from: Option<String>,
    /// For a brand-new slide added to a source-backed deck: the `sldLayout@type`
    /// to bind to one of the deck's existing layouts.
    pub(crate) new_blank_layout_type: Option<String>,
    /// The pictures and charts this slide references, by the relationship id its shapes name.
    ///
    /// Kept for drawing: the package is not held past open. Shared, so a picture many slides
    /// point at is held once.
    pub(crate) media: HashMap<String, Arc<[u8]>>,
    /// Where the layout puts each placeholder: "title", "body/1" and so on, to the box the layout
    /// gives it. Shared by every slide on the same layout.
    pub(crate) layout_boxes: Arc<HashMap<String, (i64, i64, i64, i64)>>,
    /// The theme's colours by the names a slide calls them: "accent1", "lt1", "tx2".
    pub(crate) theme_colours: Arc<HashMap<String, String>>,
    /// Editable DOM of the notes-slide part when opened from an existing deck.
    pub(crate) notes_dom: Option<zavora_slide_oxml::NotesDom>,
    /// The part path of the notes slide (e.g. "/ppt/notesSlides/notesSlide1.xml").
    pub(crate) notes_part: Option<String>,
    /// Charts added to this slide, written as parts during save.
    pub(crate) charts: Vec<crate::chart::ChartEntry>,
    /// The relationship ids the slide's `.rels` holds or reserves, so a new relationship takes
    /// an id none of them uses.
    pub(crate) rel_ids: HashSet<String>,
    /// Relationships the slide's edits point at, added to its `.rels` on save.
    pub(crate) pending_rels: Vec<PendingRel>,
}

impl Default for SlideData {
    fn default() -> Self {
        Self::new()
    }
}

impl SlideData {
    /// A blank slide: an empty shape tree, with `rId1` (layout) and `rId2` (notes) reserved.
    pub fn new() -> Self {
        Self {
            dom: SlideDom::parse(blank_slide_xml())
                .expect("the blank slide part is well-formed XML"),
            notes: None,
            uid: next_slide_uid(),
            dirty: false,
            source_part: None,
            sld_id: None,
            clone_rels_from: None,
            new_blank_layout_type: None,
            media: HashMap::new(),
            layout_boxes: Default::default(),
            theme_colours: Default::default(),
            notes_dom: None,
            notes_part: None,
            charts: Vec::new(),
            rel_ids: ["rId1", "rId2"].into_iter().map(String::from).collect(),
            pending_rels: Vec::new(),
        }
    }

    /// A relationship id no relationship of this slide uses or reserves.
    pub(crate) fn next_rel_id(&self) -> String {
        let numeric = |id: &str| id.strip_prefix("rId").and_then(|n| n.parse::<u32>().ok());
        let highest = self
            .rel_ids
            .iter()
            .map(String::as_str)
            .chain(self.pending_rels.iter().map(PendingRel::r_id))
            .chain(self.charts.iter().map(|chart| chart.slide_r_id.as_str()))
            .filter_map(numeric)
            .max()
            .unwrap_or(0);
        format!("rId{}", highest + 1)
    }

    /// Test helper: whether this slide has a parsed notes DOM.
    #[doc(hidden)]
    pub fn has_notes_dom(&self) -> bool {
        self.notes_dom.is_some()
    }

    /// Test helper: whether this slide has a notes part path.
    #[doc(hidden)]
    pub fn has_notes_part(&self) -> bool {
        self.notes_part.is_some()
    }

    /// Test helper: read the notes text from the notes DOM (if present).
    #[doc(hidden)]
    pub fn notes_dom_text(&self) -> Option<String> {
        self.notes_dom.as_ref().map(|d| d.notes_text())
    }

    /// The slide part's XML, as saving writes it.
    pub fn to_xml(&self) -> Vec<u8> {
        self.dom.to_bytes()
    }

    /// Build a render-ready [`Scene`](zavora_slide_layout::Scene) from the slide's shape tree:
    /// each shape where it sits, its pictures from the bytes kept for them, its charts from the
    /// values their parts cache, and its background.
    pub fn scene(&self, width_emu: i64, height_emu: i64) -> zavora_slide_layout::Scene {
        let media = &self.media;
        let boxes = &self.layout_boxes;
        crate::from_dom::scene_from_dom(
            &self.dom,
            width_emu,
            height_emu,
            &|embed| media.get(embed).map(|bytes| bytes.to_vec()),
            &|kind, index| {
                // By type and index first, then by type alone, then by index alone: a slide can
                // name a placeholder any of those three ways and the layout may key it another.
                let keys = match index {
                    Some(index) => vec![
                        format!("{kind}/{index}"),
                        kind.to_string(),
                        format!("/{index}"),
                    ],
                    None => vec![kind.to_string()],
                };
                keys.iter().find_map(|key| {
                    boxes
                        .get(key)
                        .map(|(x, y, w, h)| zavora_slide_layout::Rect {
                            x: *x,
                            y: *y,
                            w: *w,
                            h: *h,
                        })
                })
            },
            &|named| {
                self.theme_colours
                    .get(named)
                    .and_then(|hex| zavora_slide_layout::Color::from_hex(hex))
                    .or_else(|| {
                        crate::theme::ThemeSpec::default()
                            .resolve(named)
                            .and_then(|hex| zavora_slide_layout::Color::from_hex(&hex))
                    })
            },
        )
    }

    /// What a render of this slide leaves out, one line per shape (see [`SlideRef::not_drawn`]).
    pub fn not_drawn(&self) -> Vec<String> {
        let media = &self.media;
        crate::from_dom::preview_gaps(&self.dom, &|embed| media.get(embed).map(|b| b.to_vec()))
    }

    /// The same scene as [`SlideData::scene`]; kept for callers of the earlier name.
    pub fn to_scene(&self, width_emu: i64, height_emu: i64) -> zavora_slide_layout::Scene {
        self.scene(width_emu, height_emu)
    }

    /// Every shape on the slide, in z-order: the shape index each editing call takes, what the
    /// shape is, and the text it holds.
    pub fn shapes(&self) -> Vec<ShapeInfo> {
        self.dom
            .all_shapes()
            .into_iter()
            .enumerate()
            .map(|(index, element)| shape_info(index, element, &self.layout_boxes))
            .collect()
    }

    /// The shape index of the `n`th table on the slide.
    fn table_shape_index(&self, table: TableId) -> Result<usize> {
        self.dom
            .all_shapes()
            .into_iter()
            .enumerate()
            .filter(|(_, el)| {
                el.local_name() == b"graphicFrame" && el.find_descendant(b"tbl").is_some()
            })
            .nth(table.0)
            .map(|(index, _)| index)
            .ok_or_else(|| SlideError::NotFound(format!("table {} on this slide", table.0)))
    }
}

/// Map a DOM edit's error to the library's: the DOM refuses only what the caller asked for.
fn edit<T>(result: zavora_slide_oxml::Result<T>) -> Result<T> {
    result.map_err(|e| SlideError::InvalidInput(e.to_string()))
}

/// A mutable handle to one slide, aware of the deck's slide size for placeholder
/// geometry.
pub struct Slide<'a> {
    pub(crate) data: &'a mut SlideData,
    pub(crate) slide_cx: i64,
    pub(crate) slide_cy: i64,
}

impl Slide<'_> {
    const MARGIN: i64 = 457200; // 0.5"
    const TITLE_H: i64 = 1143000; // 1.25"

    fn title_box(&self) -> (i64, i64, i64, i64) {
        (
            Self::MARGIN,
            Self::MARGIN,
            self.slide_cx - 2 * Self::MARGIN,
            Self::TITLE_H,
        )
    }

    fn body_box(&self) -> (i64, i64, i64, i64) {
        let y = 2 * Self::MARGIN + Self::TITLE_H;
        (
            Self::MARGIN,
            y,
            self.slide_cx - 2 * Self::MARGIN,
            self.slide_cy - y - Self::MARGIN,
        )
    }

    /// The box the slide's layout gives a placeholder, when the deck was opened from a file and
    /// the layout states one.
    fn layout_box(&self, keys: &[&str]) -> Option<(i64, i64, i64, i64)> {
        keys.iter()
            .find_map(|key| self.data.layout_boxes.get(*key).copied())
    }

    /// Set the slide title, replacing the title placeholder's text, or adding a title
    /// placeholder when the slide has none.
    pub fn set_title(&mut self, text: &str) -> Result<()> {
        if self.data.dom.set_title(text).is_ok() {
            return Ok(());
        }
        let geometry = self
            .layout_box(&["title", "ctrTitle"])
            .unwrap_or_else(|| self.title_box());
        let id = self.data.dom.next_shape_id();
        let mut shape = Shape::placeholder(
            id,
            &format!("Title {id}"),
            "title",
            None,
            TextBody {
                paragraphs: vec![Paragraph {
                    runs: vec![Run::new(text)],
                    ..Default::default()
                }],
            },
        );
        shape.xfrm = Some(geometry);
        edit(self.data.dom.append_shape_xml(&shape.to_xml())).map(|_| ())
    }

    /// Set the body placeholder's paragraphs, one per bullet, adding a body placeholder when the
    /// slide has none.
    pub fn add_bullets(&mut self, items: &[Bullet]) -> Result<()> {
        let pairs: Vec<(String, u8)> = items.iter().map(|b| (b.text.clone(), b.level)).collect();
        if self.data.dom.set_body_bullets(&pairs).is_ok() {
            let body = self
                .data
                .shapes()
                .into_iter()
                .find(|shape| matches!(shape.kind.as_str(), "body" | "subTitle"))
                .map(|shape| shape.index);
            if let Some(body) = body {
                for (para, bullet) in items.iter().enumerate() {
                    if bullet.bold {
                        let bold = zavora_slide_oxml::RunFormat {
                            bold: Some(true),
                            ..Default::default()
                        };
                        edit(self.data.dom.format_run(body, para, 0, &bold))?;
                    }
                }
            }
            return Ok(());
        }
        let geometry = self
            .layout_box(&["body/1", "body", "obj/1", "/1"])
            .unwrap_or_else(|| self.body_box());
        let id = self.data.dom.next_shape_id();
        let paragraphs = items
            .iter()
            .map(|b| Paragraph {
                runs: vec![Run {
                    text: b.text.clone(),
                    props: RunProps {
                        bold: b.bold.then_some(true),
                        ..Default::default()
                    },
                }],
                level: Some(b.level),
                ..Default::default()
            })
            .collect();
        let mut shape = Shape::placeholder(
            id,
            &format!("Content {id}"),
            "body",
            Some(1),
            TextBody { paragraphs },
        );
        shape.xfrm = Some(geometry);
        edit(self.data.dom.append_shape_xml(&shape.to_xml())).map(|_| ())
    }

    /// Apply character formatting to every run of a placeholder ("title" or
    /// "body"), mutating the slide in place.
    ///
    /// # Errors
    ///
    /// Returns [`SlideError::InvalidInput`] when the slide has no such placeholder or it holds
    /// no text yet.
    pub fn format_placeholder(
        &mut self,
        ph_type: &str,
        fmt: zavora_slide_oxml::RunFormat,
    ) -> Result<()> {
        edit(self.data.dom.format_placeholder(ph_type, &fmt))
    }

    // ─── Paragraph-level editing ──────────────────────────────────────────

    /// Append a paragraph with `text` to the text frame of the shape at `shape_idx`.
    pub fn add_paragraph(&mut self, shape_idx: usize, text: &str) -> Result<()> {
        edit(self.data.dom.add_paragraph(shape_idx, text))
    }

    /// Insert a paragraph with `text` at `para_idx` in the text frame of the shape at
    /// `shape_idx`.
    pub fn insert_paragraph(
        &mut self,
        shape_idx: usize,
        para_idx: usize,
        text: &str,
    ) -> Result<()> {
        edit(self.data.dom.insert_paragraph(shape_idx, para_idx, text))
    }

    /// Delete the paragraph at `para_idx` from the text frame of the shape at `shape_idx`.
    pub fn delete_paragraph(&mut self, shape_idx: usize, para_idx: usize) -> Result<()> {
        edit(self.data.dom.delete_paragraph(shape_idx, para_idx))
    }

    /// Move the paragraph at `from_idx` to `to_idx` within the text frame of the shape at
    /// `shape_idx`.
    pub fn move_paragraph(
        &mut self,
        shape_idx: usize,
        from_idx: usize,
        to_idx: usize,
    ) -> Result<()> {
        edit(self.data.dom.reorder_paragraph(shape_idx, from_idx, to_idx))
    }

    /// Set paragraph alignment: "l", "ctr", "r", "just" or "dist".
    pub fn set_paragraph_alignment(
        &mut self,
        shape_idx: usize,
        para_idx: usize,
        algn: &str,
    ) -> Result<()> {
        edit(
            self.data
                .dom
                .set_paragraph_alignment(shape_idx, para_idx, algn),
        )
    }

    /// Set the indent level (0–8) of a paragraph.
    pub fn set_paragraph_level(
        &mut self,
        shape_idx: usize,
        para_idx: usize,
        level: u8,
    ) -> Result<()> {
        if level > 8 {
            return Err(SlideError::InvalidInput(format!(
                "paragraph level {level} is out of range; use 0 to 8"
            )));
        }
        edit(
            self.data
                .dom
                .set_paragraph_indent_level(shape_idx, para_idx, level),
        )
    }

    /// Set the space before a paragraph.
    pub fn set_paragraph_space_before(
        &mut self,
        shape_idx: usize,
        para_idx: usize,
        value: zavora_slide_oxml::SpacingValue,
    ) -> Result<()> {
        edit(
            self.data
                .dom
                .set_paragraph_space_before(shape_idx, para_idx, value),
        )
    }

    /// Set the space after a paragraph.
    pub fn set_paragraph_space_after(
        &mut self,
        shape_idx: usize,
        para_idx: usize,
        value: zavora_slide_oxml::SpacingValue,
    ) -> Result<()> {
        edit(
            self.data
                .dom
                .set_paragraph_space_after(shape_idx, para_idx, value),
        )
    }

    /// Set the line spacing of a paragraph.
    pub fn set_paragraph_line_spacing(
        &mut self,
        shape_idx: usize,
        para_idx: usize,
        value: zavora_slide_oxml::SpacingValue,
    ) -> Result<()> {
        edit(
            self.data
                .dom
                .set_paragraph_line_spacing(shape_idx, para_idx, value),
        )
    }

    /// Set the bullet of a paragraph.
    pub fn set_paragraph_bullet(
        &mut self,
        shape_idx: usize,
        para_idx: usize,
        bullet: &zavora_slide_oxml::BulletKind,
    ) -> Result<()> {
        edit(
            self.data
                .dom
                .set_paragraph_bullet(shape_idx, para_idx, bullet),
        )
    }

    // ─── Run-level methods ─────────────────────────────────────────────────

    /// Append a run with `text` to the paragraph at `para_idx` in the shape at `shape_idx`.
    pub fn add_run(&mut self, shape_idx: usize, para_idx: usize, text: &str) -> Result<()> {
        edit(self.data.dom.add_run(shape_idx, para_idx, text))
    }

    /// Replace the text of a run, keeping its formatting.
    pub fn edit_run_text(
        &mut self,
        shape_idx: usize,
        para_idx: usize,
        run_idx: usize,
        new_text: &str,
    ) -> Result<()> {
        edit(
            self.data
                .dom
                .edit_run_text(shape_idx, para_idx, run_idx, new_text),
        )
    }

    /// Delete the run (or line break) at `run_idx`.
    pub fn delete_run(&mut self, shape_idx: usize, para_idx: usize, run_idx: usize) -> Result<()> {
        edit(self.data.dom.delete_run(shape_idx, para_idx, run_idx))
    }

    /// Add a line break (`<a:br/>`) to a paragraph: at its end, or before the run at `position`.
    pub fn add_line_break(
        &mut self,
        shape_idx: usize,
        para_idx: usize,
        position: Option<usize>,
    ) -> Result<()> {
        match position {
            Some(pos) => edit(self.data.dom.insert_line_break(shape_idx, para_idx, pos)),
            None => edit(self.data.dom.add_line_break(shape_idx, para_idx)),
        }
    }

    /// Apply character formatting to one run.
    pub fn format_run(
        &mut self,
        shape_idx: usize,
        para_idx: usize,
        run_idx: usize,
        fmt: &zavora_slide_oxml::RunFormat,
    ) -> Result<()> {
        edit(self.data.dom.format_run(shape_idx, para_idx, run_idx, fmt))
    }

    /// Set the auto-fit behavior of a shape's text frame.
    pub fn set_autofit(
        &mut self,
        shape_idx: usize,
        autofit: &zavora_slide_oxml::AutoFit,
    ) -> Result<()> {
        edit(self.data.dom.set_autofit(shape_idx, autofit))
    }

    /// The number of runs and line breaks in a paragraph.
    pub fn run_count(&self, shape_idx: usize, para_idx: usize) -> Result<usize> {
        edit(self.data.dom.runs(shape_idx, para_idx)).map(|runs| runs.len())
    }

    // --- Shape geometry / lifecycle ------------------------------------------

    /// Set the geometry (position/size/rotation) of the shape at `shape_idx`.
    /// All values are in EMU. Rotation is in 60,000ths of a degree.
    pub fn set_shape_geometry(
        &mut self,
        shape_idx: usize,
        x: i64,
        y: i64,
        cx: i64,
        cy: i64,
        rot: Option<i64>,
    ) -> Result<()> {
        edit(
            self.data
                .dom
                .set_shape_geometry(shape_idx, x, y, cx, cy, rot),
        )
    }

    /// Delete the shape at `shape_idx` from the slide.
    pub fn delete_shape(&mut self, shape_idx: usize) -> Result<()> {
        edit(self.data.dom.delete_shape(shape_idx))
    }

    /// Move the shape at `from_idx` to `to_idx` in the z-order.
    pub fn reorder_shape(&mut self, from_idx: usize, to_idx: usize) -> Result<()> {
        edit(self.data.dom.reorder_shape(from_idx, to_idx))
    }

    /// Set the fill of the shape at `shape_idx`.
    pub fn set_shape_fill(
        &mut self,
        shape_idx: usize,
        fill: &zavora_slide_oxml::FillSpec,
    ) -> Result<()> {
        edit(self.data.dom.set_shape_fill(shape_idx, fill))
    }

    /// Set the outline (line) of the shape at `shape_idx`.
    pub fn set_shape_line(
        &mut self,
        shape_idx: usize,
        line: &zavora_slide_oxml::LineSpec,
    ) -> Result<()> {
        edit(self.data.dom.set_shape_line(shape_idx, line))
    }

    // ─── Table operations ─────────────────────────────────────────────────

    pub fn table_add_row(&mut self, shape_idx: usize, height_emu: i64) -> Result<()> {
        edit(self.data.dom.add_table_row(shape_idx, height_emu))
    }

    pub fn table_remove_row(&mut self, shape_idx: usize, row_idx: usize) -> Result<()> {
        edit(self.data.dom.remove_table_row(shape_idx, row_idx))
    }

    pub fn table_add_column(&mut self, shape_idx: usize, width_emu: i64) -> Result<()> {
        edit(self.data.dom.add_table_column(shape_idx, width_emu))
    }

    pub fn table_remove_column(&mut self, shape_idx: usize, col_idx: usize) -> Result<()> {
        edit(self.data.dom.remove_table_column(shape_idx, col_idx))
    }

    pub fn table_merge_cells(
        &mut self,
        shape_idx: usize,
        r1: usize,
        c1: usize,
        r2: usize,
        c2: usize,
    ) -> Result<()> {
        edit(self.data.dom.merge_table_cells(shape_idx, r1, c1, r2, c2))
    }

    pub fn table_split_cell(&mut self, shape_idx: usize, row: usize, col: usize) -> Result<()> {
        edit(self.data.dom.split_table_cell(shape_idx, row, col))
    }

    pub fn table_set_column_width(
        &mut self,
        shape_idx: usize,
        col_idx: usize,
        width_emu: i64,
    ) -> Result<()> {
        edit(
            self.data
                .dom
                .set_column_width(shape_idx, col_idx, width_emu),
        )
    }

    pub fn table_set_row_height(
        &mut self,
        shape_idx: usize,
        row_idx: usize,
        height_emu: i64,
    ) -> Result<()> {
        edit(self.data.dom.set_row_height(shape_idx, row_idx, height_emu))
    }

    pub fn table_set_cell_text(
        &mut self,
        shape_idx: usize,
        row: usize,
        col: usize,
        text: &str,
    ) -> Result<()> {
        edit(self.data.dom.set_cell_text(shape_idx, row, col, text))
    }

    /// Elitea patch (libs/rust/vendor/README.md): set a cell's text as one
    /// paragraph per entry of `lines`, an empty entry staying an empty
    /// paragraph. `table_set_cell_text` writes a single paragraph, so a
    /// multi-paragraph cell lost its structure on any edit.
    pub fn table_set_cell_paragraphs(
        &mut self,
        shape_idx: usize,
        row: usize,
        col: usize,
        lines: &[String],
    ) -> Result<()> {
        let first = lines.first().map_or("", String::as_str);
        self.table_set_cell_text(shape_idx, row, col, first)?;
        if lines.len() <= 1 {
            return Ok(());
        }
        let invalid = |m: &str| SlideError::InvalidInput(m.to_owned());
        let table = edit(self.data.dom.table_element_mut(shape_idx))?;
        let tr = table
            .children_named_mut(b"tr")
            .nth(row)
            .ok_or_else(|| invalid("no such table row"))?;
        let tc = tr
            .children_named_mut(b"tc")
            .nth(col)
            .ok_or_else(|| invalid("no such table column"))?;
        let body = tc
            .children_named_mut(b"txBody")
            .next()
            .ok_or_else(|| invalid("the cell has no text body"))?;
        let template = body
            .children_named(b"p")
            .next()
            .cloned()
            .ok_or_else(|| invalid("the cell has no paragraph"))?;
        for line in &lines[1..] {
            let mut paragraph = template.clone();
            for child in &mut paragraph.children {
                if let zavora_slide_oxml::xml::Node::Element(run) = child {
                    if run.local_name() == b"r" {
                        if let Some(t) = run.children_named_mut(b"t").next() {
                            t.set_text_content(line);
                        }
                    }
                }
            }
            body.children
                .push(zavora_slide_oxml::xml::Node::Element(paragraph));
        }
        Ok(())
    }

    pub fn table_set_cell_fill(
        &mut self,
        shape_idx: usize,
        row: usize,
        col: usize,
        hex: &str,
    ) -> Result<()> {
        let fill = zavora_slide_oxml::FillSpec::Solid {
            color: zavora_slide_oxml::ColorSpec::Rgb(hex.to_string()),
        };
        edit(self.data.dom.set_cell_fill(shape_idx, row, col, &fill))
    }

    /// Crop the picture at `shape_idx`; each side in thousandths of a percent.
    pub fn set_image_crop(
        &mut self,
        shape_idx: usize,
        left: u32,
        top: u32,
        right: u32,
        bottom: u32,
    ) -> Result<()> {
        edit(
            self.data
                .dom
                .set_image_crop(shape_idx, left, top, right, bottom),
        )
    }

    /// Rotate the picture at `shape_idx` by `rotation_deg` degrees clockwise.
    ///
    /// # Errors
    ///
    /// Returns [`SlideError::InvalidInput`] when the shape is not a picture; use
    /// [`Slide::set_shape_geometry`] to rotate other shapes.
    pub fn set_image_rotation(&mut self, shape_idx: usize, rotation_deg: f64) -> Result<()> {
        let kind = self
            .data
            .shapes()
            .into_iter()
            .nth(shape_idx)
            .map(|shape| shape.kind)
            .ok_or_else(|| SlideError::InvalidInput(format!("no shape at index {shape_idx}")))?;
        if kind != "picture" {
            return Err(SlideError::InvalidInput(format!(
                "shape at index {shape_idx} is a {kind}, not a picture; \
                 rotate other shapes with their geometry"
            )));
        }
        let rot = (rotation_deg.rem_euclid(360.0) * 60_000.0).round() as i64;
        edit(self.data.dom.set_shape_rotation(shape_idx, rot))
    }

    // ─── Hyperlink / click action / footer ────────────────────────────────

    /// Make the run at (`shape_idx`, `para_idx`, `run_idx`) a link to `url`.
    ///
    /// The external relationship the link needs is added to the slide's `.rels`
    /// when the deck is saved.
    ///
    /// # Errors
    ///
    /// Returns [`SlideError::InvalidInput`] when the indices name no run.
    pub fn set_run_hyperlink(
        &mut self,
        shape_idx: usize,
        para_idx: usize,
        run_idx: usize,
        url: &str,
    ) -> Result<()> {
        let r_id = self.data.next_rel_id();
        edit(
            self.data
                .dom
                .set_run_hyperlink(shape_idx, para_idx, run_idx, url, &r_id),
        )?;
        self.data.pending_rels.push(PendingRel::Hyperlink {
            r_id,
            url: url.to_string(),
        });
        Ok(())
    }

    /// Make a click on the shape at `shape_idx` open `url`.
    ///
    /// The external relationship the link needs is added to the slide's `.rels`
    /// when the deck is saved.
    ///
    /// ```
    /// use zavora_slide::{Emu, Layout, Presentation};
    ///
    /// let mut deck = Presentation::new();
    /// deck.add_slide(Layout::Blank);
    /// let mut slide = deck.slide_mut(0)?;
    /// let index = slide
    ///     .add_text_box("Visit", Emu::inches(1.0), Emu::inches(1.0), Emu::inches(3.0), Emu::inches(1.0))
    ///     .index();
    /// slide.set_shape_hyperlink(index, "https://example.com")?;
    /// # Ok::<(), zavora_slide::SlideError>(())
    /// ```
    ///
    /// # Errors
    ///
    /// Returns [`SlideError::InvalidInput`] when there is no shape at `shape_idx`.
    pub fn set_shape_hyperlink(&mut self, shape_idx: usize, url: &str) -> Result<()> {
        let r_id = self.data.next_rel_id();
        self.set_shape_click_action(
            shape_idx,
            &zavora_slide_oxml::ClickAction::ExternalUrl { r_id: r_id.clone() },
        )?;
        self.data.pending_rels.push(PendingRel::Hyperlink {
            r_id,
            url: url.to_string(),
        });
        Ok(())
    }

    /// Point a click on the shape at `shape_idx` at the slide with identity `slide_uid`.
    pub(crate) fn set_shape_jump(&mut self, shape_idx: usize, slide_uid: u64) -> Result<()> {
        let r_id = self.data.next_rel_id();
        self.set_shape_click_action(
            shape_idx,
            &zavora_slide_oxml::ClickAction::JumpToSlide {
                r_id: r_id.clone(),
                action: "ppaction://hlinksldjump".into(),
            },
        )?;
        self.data
            .pending_rels
            .push(PendingRel::Slide { r_id, slide_uid });
        Ok(())
    }

    /// Set a raw click action whose relationship the caller adds to the slide's
    /// `.rels` itself; [`Slide::set_shape_hyperlink`] and
    /// [`Presentation::set_shape_jump`](crate::Presentation::set_shape_jump) add theirs.
    pub fn set_shape_click_action(
        &mut self,
        shape_idx: usize,
        action: &zavora_slide_oxml::ClickAction,
    ) -> Result<()> {
        edit(self.data.dom.set_shape_click_action(shape_idx, action))
    }

    /// Set the slide's footer text, adding a footer placeholder where the slide has none.
    ///
    /// A slide shows a footer only when it carries a footer placeholder; slides created here, and
    /// many opened ones, carry none until a footer is set.
    pub fn set_footer_text(&mut self, text: &str) -> Result<()> {
        if self.data.dom.set_footer_text(text).is_err() {
            self.add_footer_placeholder(text)?;
        }
        Ok(())
    }

    /// Show or hide the slide's footer. Showing adds an empty footer placeholder where the slide
    /// has none; hiding a slide that has no footer changes nothing.
    pub fn set_footer_visible(&mut self, visible: bool) -> Result<()> {
        match self.data.dom.set_footer_visible(visible) {
            Ok(()) => Ok(()),
            Err(_) if visible => self.add_footer_placeholder(""),
            Err(_) => Ok(()),
        }
    }

    /// Append a footer placeholder holding `text`, bound to the layout's footer placeholder by
    /// index and placed where the layout puts it.
    fn add_footer_placeholder(&mut self, text: &str) -> Result<()> {
        let index = self
            .data
            .layout_boxes
            .keys()
            .find_map(|key| key.strip_prefix("ftr/").and_then(|i| i.parse::<u32>().ok()))
            .unwrap_or(11);
        let (x, y, cx, cy) = self.layout_box(&["ftr"]).unwrap_or_else(|| {
            // PowerPoint's own footer box: a third of the slide wide, centred along the bottom.
            let w = self.slide_cx / 3;
            let h = Emu::inches(0.4).0;
            (
                (self.slide_cx - w) / 2,
                self.slide_cy - h - Emu::inches(0.3).0,
                w,
                h,
            )
        });
        let id = self.data.dom.next_shape_id();
        let text = escape_text(text);
        let run = if text.is_empty() {
            "<a:endParaRPr lang=\"en-US\"/>".to_string()
        } else {
            format!("<a:r><a:rPr lang=\"en-US\"/><a:t>{text}</a:t></a:r>")
        };
        let xml = format!(
            "<p:sp><p:nvSpPr><p:cNvPr id=\"{id}\" name=\"Footer Placeholder {id}\"/>\
             <p:cNvSpPr><a:spLocks noGrp=\"1\"/></p:cNvSpPr>\
             <p:nvPr><p:ph type=\"ftr\" sz=\"quarter\" idx=\"{index}\"/></p:nvPr></p:nvSpPr>\
             <p:spPr><a:xfrm><a:off x=\"{x}\" y=\"{y}\"/><a:ext cx=\"{cx}\" cy=\"{cy}\"/></a:xfrm></p:spPr>\
             <p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:pPr algn=\"ctr\"/>{run}</a:p></p:txBody></p:sp>"
        );
        edit(self.data.dom.append_shape_xml(&xml)).map(|_| ())
    }

    // ─── Shape vocabulary (connectors, freeform) ──────────────────────────

    /// Add an autoshape by its OOXML preset name (`star5`, `heart`, `cloud`, ...). Returns the
    /// new shape's index.
    ///
    /// # Errors
    ///
    /// Returns [`SlideError::InvalidInput`] for a name that is not an OOXML preset geometry.
    pub fn add_autoshape_preset(
        &mut self,
        preset: &str,
        x: i64,
        y: i64,
        cx: i64,
        cy: i64,
    ) -> Result<usize> {
        if !crate::units::is_preset_geometry(preset) {
            return Err(SlideError::InvalidInput(format!(
                "'{preset}' is not an OOXML preset shape name (for example rect, ellipse, star5, \
                 heart, cloud, rightArrow)"
            )));
        }
        edit(self.data.dom.add_autoshape(preset, x, y, cx, cy))?;
        Ok(self.data.dom.all_shapes().len() - 1)
    }

    /// Add a connector line. Returns the new shape's index.
    pub fn add_connector(
        &mut self,
        conn_type: zavora_slide_oxml::ConnectorType,
        x: i64,
        y: i64,
        cx: i64,
        cy: i64,
    ) -> Result<usize> {
        edit(
            self.data
                .dom
                .add_connector(conn_type, None, None, x, y, cx, cy),
        )?;
        Ok(self.data.dom.all_shapes().len() - 1)
    }

    /// Add a freeform shape. Returns the new shape's index.
    pub fn add_freeform(
        &mut self,
        path: &zavora_slide_oxml::FreeformPath,
        x: i64,
        y: i64,
        cx: i64,
        cy: i64,
    ) -> Result<usize> {
        edit(self.data.dom.add_freeform(path, x, y, cx, cy))?;
        Ok(self.data.dom.all_shapes().len() - 1)
    }

    /// Add a text box holding `text`; each line of `text` becomes a paragraph. The returned
    /// handle formats it and names its index.
    pub fn add_text_box(&mut self, text: &str, x: Emu, y: Emu, w: Emu, h: Emu) -> ShapeMut<'_> {
        let id = self.data.dom.next_shape_id();
        // A line feed inside `a:t` is not a line break in PowerPoint; a paragraph is.
        let body = TextBody {
            paragraphs: text
                .split('\n')
                .map(|line| Paragraph {
                    runs: vec![Run::new(line.trim_end_matches('\r'))],
                    ..Default::default()
                })
                .collect(),
        };
        let shape = Shape::text_box(id, x.0, y.0, w.0, h.0, body);
        self.append_shape(&shape)
    }

    /// Add an auto-shape with the given preset geometry. The returned handle sets its fill and
    /// outline and names its index.
    pub fn add_shape(
        &mut self,
        preset: crate::units::ShapePreset,
        x: Emu,
        y: Emu,
        w: Emu,
        h: Emu,
    ) -> ShapeMut<'_> {
        let id = self.data.dom.next_shape_id();
        let shape = Shape::auto_shape(id, preset.prst(), x.0, y.0, w.0, h.0);
        self.append_shape(&shape)
    }

    fn append_shape(&mut self, shape: &Shape) -> ShapeMut<'_> {
        let index = self
            .data
            .dom
            .append_shape_xml(&shape.to_xml())
            .expect("an authored shape is well-formed XML and the slide has a shape tree");
        ShapeMut {
            dom: &mut self.data.dom,
            index,
        }
    }

    /// Add a `rows`×`cols` table at the given position/size. Returns its id for
    /// addressing cells via [`Slide::set_table_cell`]; its shape index is
    /// [`Slide::table_shape_index`].
    pub fn add_table(
        &mut self,
        rows: usize,
        cols: usize,
        x: Emu,
        y: Emu,
        w: Emu,
        h: Emu,
    ) -> TableId {
        let id = self.data.dom.next_shape_id();
        let col_w = if cols > 0 { w.0 / cols as i64 } else { w.0 };
        let row_h = if rows > 0 { h.0 / rows as i64 } else { h.0 };
        let grid: String = (0..cols)
            .map(|_| format!("<a:gridCol w=\"{col_w}\"/>"))
            .collect();
        let row: String = (0..cols)
            .map(|_| {
                "<a:tc><a:txBody><a:bodyPr/><a:lstStyle/><a:p><a:endParaRPr lang=\"en-US\"/></a:p>\
                 </a:txBody><a:tcPr/></a:tc>"
            })
            .collect();
        let rows_xml: String = (0..rows)
            .map(|_| format!("<a:tr h=\"{row_h}\">{row}</a:tr>"))
            .collect();
        let xml = format!(
            "<p:graphicFrame><p:nvGraphicFramePr><p:cNvPr id=\"{id}\" name=\"Table {id}\"/>\
             <p:cNvGraphicFramePr><a:graphicFrameLocks noGrp=\"1\"/></p:cNvGraphicFramePr><p:nvPr/>\
             </p:nvGraphicFramePr>\
             <p:xfrm><a:off x=\"{x}\" y=\"{y}\"/><a:ext cx=\"{cx}\" cy=\"{cy}\"/></p:xfrm>\
             <a:graphic><a:graphicData uri=\"http://schemas.openxmlformats.org/drawingml/2006/table\">\
             <a:tbl><a:tblPr firstRow=\"1\" bandRow=\"1\">\
             <a:tableStyleId>{{5C22544A-7EE6-4342-B048-85BDC9FD1C3A}}</a:tableStyleId></a:tblPr>\
             <a:tblGrid>{grid}</a:tblGrid>{rows_xml}</a:tbl></a:graphicData></a:graphic></p:graphicFrame>",
            x = x.0,
            y = y.0,
            cx = w.0,
            cy = h.0,
        );
        self.data
            .dom
            .append_shape_xml(&xml)
            .expect("an authored table is well-formed XML and the slide has a shape tree");
        let tables = self
            .data
            .shapes()
            .iter()
            .filter(|shape| shape.kind == "table")
            .count();
        TableId(tables - 1)
    }

    /// The shape index of a table, for the table-editing calls that take one.
    pub fn table_shape_index(&self, table: TableId) -> Result<usize> {
        self.data.table_shape_index(table)
    }

    /// Set the text of a table cell.
    pub fn set_table_cell(
        &mut self,
        table: TableId,
        row: usize,
        col: usize,
        text: &str,
    ) -> Result<()> {
        let index = self.data.table_shape_index(table)?;
        edit(self.data.dom.set_cell_text(index, row, col, text))
    }

    /// Add a chart to the slide at the given EMU position/size. Returns the chart's shape index.
    ///
    /// The chart is written as a chart part (`ppt/charts/chartN.xml`) and an embedded workbook
    /// (`ppt/embeddings/Microsoft_Excel_WorksheetN.xlsx`) when the deck is saved, with its
    /// relationships and content types.
    pub fn add_chart(
        &mut self,
        spec: &crate::chart::ChartSpec,
        x: Emu,
        y: Emu,
        w: Emu,
        h: Emu,
        chart_index: usize,
    ) -> Result<usize> {
        crate::chart::add_chart_to_slide(self.data, spec, x.0, y.0, w.0, h.0, chart_index)
    }

    /// Set (or replace) the slide's speaker notes.
    pub fn set_notes(&mut self, text: &str) {
        if let Some(notes_dom) = self.data.notes_dom.as_mut() {
            // A notes part without a body placeholder still gets the text on save, as a new part.
            if notes_dom.set_notes_text(text).is_err() {
                self.data.notes_dom = None;
                self.data.notes_part = None;
            }
        }
        self.data.notes = Some(text.to_string());
    }

    /// Embed a PNG or JPEG image at the given EMU position/size. Returns the picture's shape
    /// index.
    pub fn add_image(&mut self, src: ImageSrc, x: Emu, y: Emu, w: Emu, h: Emu) -> Result<usize> {
        let (data, ext) = read_image(src)?;
        let r_id = self.add_media(data, &ext);
        let name = format!("Picture {}", self.data.dom.next_shape_id());
        edit(
            self.data
                .dom
                .insert_picture(x.0, y.0, w.0, h.0, &r_id, &name),
        )?;
        Ok(self.data.dom.all_shapes().len() - 1)
    }

    /// Insert an image from raw bytes (PNG, JPEG or GIF, told apart by their first bytes).
    /// Returns the shape id (`p:cNvPr@id`) of the inserted picture.
    ///
    /// The same bytes inserted twice, on one slide or several, are stored once.
    pub fn insert_image_bytes(
        &mut self,
        data: &[u8],
        x: Emu,
        y: Emu,
        w: Emu,
        h: Emu,
    ) -> Result<u32> {
        let format = ImageFormat::detect(data).ok_or_else(|| {
            SlideError::InvalidInput(
                "unsupported image format (expected PNG, JPEG, or GIF magic bytes)".into(),
            )
        })?;
        let r_id = self.add_media(data.to_vec(), format.extension());
        let name = format!("Picture {}", self.data.dom.next_shape_id());
        edit(
            self.data
                .dom
                .insert_picture(x.0, y.0, w.0, h.0, &r_id, &name),
        )
    }

    /// Register image bytes as a media part of this slide and return the relationship id that
    /// names it. Bytes the slide already holds reuse their relationship.
    fn add_media(&mut self, data: Vec<u8>, ext: &str) -> String {
        let hash = content_hash(&data);
        let part = format!("/ppt/media/image-{}.{ext}", &hash[..16]);
        if let Some(existing) = self.data.pending_rels.iter().find_map(|rel| match rel {
            PendingRel::Media { r_id, part: p, .. } if *p == part => Some(r_id.clone()),
            _ => None,
        }) {
            return existing;
        }
        let r_id = self.data.next_rel_id();
        let data: Arc<[u8]> = Arc::from(data);
        self.data.media.insert(r_id.clone(), data.clone());
        self.data.pending_rels.push(PendingRel::Media {
            r_id: r_id.clone(),
            part,
            data,
        });
        r_id
    }

    /// Set the slide background fill.
    pub fn set_background(&mut self, fill: Fill) {
        let xml = match &fill {
            Fill::Solid(hex) => {
                let hex = escape_text(&hex.trim_start_matches('#').to_uppercase());
                format!(
                    "<p:bg><p:bgPr><a:solidFill><a:srgbClr val=\"{hex}\"/></a:solidFill>\
                     <a:effectLst/></p:bgPr></p:bg>"
                )
            }
            Fill::Picture { data, ext } => {
                // The bytes decide the media part's extension, and so its content type.
                let ext = match ImageFormat::detect(data) {
                    Some(format) => format.extension(),
                    None if ext == "png" => "png",
                    None => "jpeg",
                };
                let r_id = self.add_media(data.clone(), ext);
                format!(
                    "<p:bg><p:bgPr><a:blipFill><a:blip r:embed=\"{r_id}\"/>\
                     <a:stretch><a:fillRect/></a:stretch></a:blipFill>\
                     <a:effectLst/></p:bgPr></p:bg>"
                )
            }
        };
        self.data
            .dom
            .set_background_xml(Some(&xml))
            .expect("an authored background is well-formed XML and the slide has a cSld");
    }

    /// Set the slide background to a stretched picture (PNG/JPEG).
    pub fn set_background_image(&mut self, src: ImageSrc) -> Result<()> {
        let (data, ext) = read_image(src)?;
        self.set_background(Fill::Picture { data, ext });
        Ok(())
    }

    /// Speaker notes text, if any.
    pub fn notes(&self) -> Option<&str> {
        self.data.notes.as_deref()
    }

    /// Every shape on the slide, in z-order (see [`ShapeInfo`]).
    pub fn shapes(&self) -> Vec<ShapeInfo> {
        self.data.shapes()
    }

    /// Plain text of every shape, one paragraph per line.
    pub fn text(&self) -> String {
        slide_text(&self.data.shapes())
    }

    /// Build a render-ready [`Scene`](zavora_slide_layout::Scene) of this slide.
    pub fn scene(&self) -> zavora_slide_layout::Scene {
        self.data.scene(self.slide_cx, self.slide_cy)
    }
}

/// A handle to one shape just added to a slide: formats its text, sets its fill and outline, and
/// names the index the editing calls take.
///
/// ```
/// use zavora_slide::{Emu, Layout, Presentation};
///
/// let mut deck = Presentation::new();
/// deck.add_slide(Layout::Blank);
/// let mut slide = deck.slide_mut(0)?;
/// let index = slide
///     .add_text_box("Hello", Emu::inches(1.0), Emu::inches(1.0), Emu::inches(4.0), Emu::inches(1.0))
///     .bold(true)
///     .size(28.0)
///     .index();
/// assert_eq!(slide.shapes()[index].text, "Hello");
/// # Ok::<(), zavora_slide::SlideError>(())
/// ```
pub struct ShapeMut<'a> {
    dom: &'a mut SlideDom,
    index: usize,
}

impl ShapeMut<'_> {
    /// The shape's index on its slide: the `shape_idx` editing calls take.
    pub fn index(&self) -> usize {
        self.index
    }

    fn format(&mut self, fmt: zavora_slide_oxml::RunFormat) -> &mut Self {
        // The shape was just authored with a text frame, so the call cannot miss it.
        let _ = self.dom.format_shape_runs(self.index, &fmt);
        self
    }

    pub fn bold(&mut self, on: bool) -> &mut Self {
        self.format(zavora_slide_oxml::RunFormat {
            bold: Some(on),
            ..Default::default()
        })
    }

    pub fn italic(&mut self, on: bool) -> &mut Self {
        self.format(zavora_slide_oxml::RunFormat {
            italic: Some(on),
            ..Default::default()
        })
    }

    pub fn underline(&mut self, on: bool) -> &mut Self {
        self.format(zavora_slide_oxml::RunFormat {
            underline: Some(on),
            ..Default::default()
        })
    }

    /// Set the text size in points.
    pub fn size(&mut self, pt: f64) -> &mut Self {
        self.format(zavora_slide_oxml::RunFormat {
            size_pt: Some(pt),
            ..Default::default()
        })
    }

    /// Set the text colour (hex, with or without `#`).
    pub fn color(&mut self, hex: &str) -> &mut Self {
        self.format(zavora_slide_oxml::RunFormat {
            color: Some(hex.trim_start_matches('#').to_uppercase()),
            ..Default::default()
        })
    }

    /// Set the typeface.
    pub fn font(&mut self, family: &str) -> &mut Self {
        self.format(zavora_slide_oxml::RunFormat {
            font: Some(family.to_string()),
            ..Default::default()
        })
    }

    /// Align every paragraph of the shape.
    pub fn align(&mut self, align: zavora_slide_oxml::Align) -> &mut Self {
        let paragraphs = self
            .dom
            .paragraphs(self.index)
            .map(|p| p.len())
            .unwrap_or(0);
        for para in 0..paragraphs {
            let _ = self
                .dom
                .set_paragraph_alignment(self.index, para, align.attr());
        }
        self
    }

    /// Set a solid fill (hex, with or without `#`).
    pub fn set_fill(&mut self, hex: &str) -> &mut Self {
        let _ = self.dom.set_shape_fill(
            self.index,
            &zavora_slide_oxml::FillSpec::Solid {
                color: zavora_slide_oxml::ColorSpec::Rgb(
                    hex.trim_start_matches('#').to_uppercase(),
                ),
            },
        );
        self
    }

    /// Set a solid outline (hex) of `width_pt` points.
    pub fn set_outline(&mut self, hex: &str, width_pt: f64) -> &mut Self {
        let _ = self.dom.set_shape_line(
            self.index,
            &zavora_slide_oxml::LineSpec::Styled {
                color: zavora_slide_oxml::ColorSpec::Rgb(
                    hex.trim_start_matches('#').to_uppercase(),
                ),
                width_emu: (width_pt * 12_700.0).round() as i64,
                dash: None,
            },
        );
        self
    }
}

/// One shape of a slide, as reading reports it.
#[derive(Debug, Clone, PartialEq, serde::Serialize)]
pub struct ShapeInfo {
    /// The shape's index on the slide — its position in z-order, counting every drawn element.
    /// This is the `shape_idx` every editing call takes.
    pub index: usize,
    /// What the shape is: a placeholder's type (`title`, `ctrTitle`, `subTitle`, `body`, `ftr`,
    /// ...), or `textbox`, `shape`, `picture`, `table`, `chart`, `connector`, `group`, `graphic`.
    pub kind: String,
    /// The shape's name (`p:cNvPr@name`).
    pub name: String,
    /// The shape's text: paragraphs one per line; a table's cells tab-separated, one row per
    /// line; a chart's title.
    pub text: String,
    /// The paragraphs of the shape's text frame, with the runs `run_idx` counts. Empty for a
    /// shape without a text frame.
    pub paragraphs: Vec<ParagraphInfo>,
    /// Position and size in EMU `(x, y, width, height)`: the shape's own, or its layout
    /// placeholder's when it states none.
    pub bounds: Option<(i64, i64, i64, i64)>,
    /// A table's size as `(rows, columns)`.
    pub table: Option<(usize, usize)>,
    /// The shape's description for screen readers (`p:cNvPr@descr`), if it has one.
    pub alt_text: Option<String>,
}

/// One paragraph of a shape's text frame.
#[derive(Debug, Clone, PartialEq, serde::Serialize)]
pub struct ParagraphInfo {
    pub text: String,
    /// Outline level, 0 = top.
    pub level: u8,
    /// The text of each run, in the order `run_idx` counts them; a line break is `"\n"`.
    pub runs: Vec<String>,
}

fn attr_text(element: &Element, name: &[u8]) -> Option<String> {
    element
        .attr(name)
        .map(|value| zavora_slide_oxml::xml::unescape_public(&String::from_utf8_lossy(value)))
}

/// What reading reports for the element at `index`.
fn shape_info(
    index: usize,
    element: &Element,
    layout_boxes: &HashMap<String, (i64, i64, i64, i64)>,
) -> ShapeInfo {
    let c_nv_pr = element.find_descendant(b"cNvPr");
    let name = c_nv_pr
        .and_then(|c| attr_text(c, b"name"))
        .unwrap_or_default();
    let alt_text = c_nv_pr
        .and_then(|c| attr_text(c, b"descr"))
        .filter(|text| !text.is_empty());
    let placeholder = element.find_descendant(b"ph").map(|ph| {
        let kind = attr_text(ph, b"type").unwrap_or_else(|| "body".into());
        let idx = attr_text(ph, b"idx");
        (kind, idx)
    });
    let kind = match element.local_name() {
        b"sp" => match &placeholder {
            Some((kind, _)) => kind.clone(),
            None if element
                .find_descendant(b"cNvSpPr")
                .and_then(|c| c.attr(b"txBox"))
                .is_some_and(|v| v == b"1") =>
            {
                "textbox".into()
            }
            None => "shape".into(),
        },
        b"pic" => "picture".into(),
        b"graphicFrame" if element.find_descendant(b"tbl").is_some() => "table".into(),
        b"graphicFrame" if element.find_descendant(b"chart").is_some() => "chart".into(),
        b"graphicFrame" => "graphic".into(),
        b"cxnSp" => "connector".into(),
        b"grpSp" => "group".into(),
        other => String::from_utf8_lossy(other).into_owned(),
    };

    let paragraphs: Vec<ParagraphInfo> = if element.local_name() == b"sp" {
        element
            .find_descendant(b"txBody")
            .map(|body| body.children_named(b"p").map(paragraph_info).collect())
            .unwrap_or_default()
    } else {
        Vec::new()
    };

    let mut table = None;
    let text = if let Some(tbl) = element.find_descendant(b"tbl") {
        let rows: Vec<Vec<String>> = tbl
            .children_named(b"tr")
            .map(|row| {
                row.children_named(b"tc")
                    .map(|cell| {
                        cell.find_descendant(b"txBody")
                            .map(|body| {
                                body.children_named(b"p")
                                    .map(|p| paragraph_info(p).text)
                                    .collect::<Vec<_>>()
                                    .join("\n")
                            })
                            .unwrap_or_default()
                    })
                    .collect()
            })
            .collect();
        let cols = tbl
            .find_descendant(b"tblGrid")
            .map(|grid| grid.children_named(b"gridCol").count())
            .unwrap_or_else(|| rows.first().map_or(0, Vec::len));
        table = Some((rows.len(), cols));
        rows.iter()
            .map(|row| row.join("\t"))
            .collect::<Vec<_>>()
            .join("\n")
    } else if element.local_name() == b"sp" {
        paragraphs
            .iter()
            .map(|p| p.text.as_str())
            .collect::<Vec<_>>()
            .join("\n")
    } else {
        String::new()
    };

    let bounds = stated_bounds(element).or_else(|| {
        let (kind, idx) = placeholder.as_ref()?;
        let keys = match idx {
            Some(idx) => vec![format!("{kind}/{idx}"), kind.clone(), format!("/{idx}")],
            None => vec![kind.clone()],
        };
        keys.iter().find_map(|key| layout_boxes.get(key).copied())
    });

    ShapeInfo {
        index,
        kind,
        name,
        text,
        paragraphs,
        bounds,
        table,
        alt_text,
    }
}

fn paragraph_info(p: &Element) -> ParagraphInfo {
    let level = p
        .children_named(b"pPr")
        .next()
        .and_then(|ppr| ppr.attr(b"lvl"))
        .and_then(|v| std::str::from_utf8(v).ok()?.parse::<u8>().ok())
        .unwrap_or(0);
    let mut runs = Vec::new();
    let mut text = String::new();
    for child in p.child_elements() {
        match child.local_name() {
            b"r" => {
                let run: String = child
                    .children_named(b"t")
                    .map(|t| t.text_content())
                    .collect();
                text.push_str(&run);
                runs.push(run);
            }
            b"br" => {
                text.push('\n');
                runs.push("\n".into());
            }
            b"fld" => {
                text.extend(child.children_named(b"t").map(|t| t.text_content()));
            }
            _ => {}
        }
    }
    ParagraphInfo { text, level, runs }
}

/// A shape's own position and size: `p:spPr/a:xfrm` or a frame's `p:xfrm`.
fn stated_bounds(element: &Element) -> Option<(i64, i64, i64, i64)> {
    let xfrm = element
        .child_elements()
        .find(|c| matches!(c.local_name(), b"spPr" | b"grpSpPr"))
        .and_then(|props| props.children_named(b"xfrm").next())
        .or_else(|| element.children_named(b"xfrm").next())?;
    let off = xfrm.children_named(b"off").next()?;
    let ext = xfrm.children_named(b"ext").next()?;
    let number = |el: &Element, name: &[u8]| -> Option<i64> {
        std::str::from_utf8(el.attr(name)?)
            .ok()?
            .trim()
            .parse()
            .ok()
    };
    Some((
        number(off, b"x")?,
        number(off, b"y")?,
        number(ext, b"cx")?,
        number(ext, b"cy")?,
    ))
}

fn slide_text(shapes: &[ShapeInfo]) -> String {
    shapes
        .iter()
        .filter(|shape| !shape.paragraphs.is_empty())
        .flat_map(|shape| shape.paragraphs.iter().map(|p| p.text.clone()))
        .collect::<Vec<_>>()
        .join("\n")
}

fn escape_text(s: &str) -> String {
    s.replace('&', "&amp;")
        .replace('<', "&lt;")
        .replace('>', "&gt;")
        .replace('"', "&quot;")
}

/// A read-only borrow of a slide (does not invalidate a preserved source).
pub struct SlideRef<'a> {
    pub(crate) data: &'a SlideData,
    pub(crate) slide_cx: i64,
    pub(crate) slide_cy: i64,
}

impl SlideRef<'_> {
    /// Speaker notes text, if any.
    pub fn notes(&self) -> Option<&str> {
        self.data.notes.as_deref()
    }

    /// Every shape on the slide, in z-order (see [`ShapeInfo`]).
    pub fn shapes(&self) -> Vec<ShapeInfo> {
        self.data.shapes()
    }

    /// Plain text of every shape, one paragraph per line.
    pub fn text(&self) -> String {
        slide_text(&self.data.shapes())
    }

    /// Build a render-ready scene of this slide.
    pub fn scene(&self) -> zavora_slide_layout::Scene {
        self.data.scene(self.slide_cx, self.slide_cy)
    }

    /// What a render ([`Presentation::render_slide`](crate::Presentation::render_slide),
    /// [`Presentation::to_pdf_bytes`](crate::Presentation::to_pdf_bytes)) of this slide leaves
    /// out, one line per shape naming its index: groups, embedded objects and SmartArt, chart
    /// kinds the preview does not draw (radar, bubble), and pictures without image data. Empty
    /// when the render draws every shape.
    pub fn not_drawn(&self) -> Vec<String> {
        self.data.not_drawn()
    }
}

/// Build a canonical notesSlide part for the given notes text. Mirrors the
/// structure PowerPoint emits: a slide-image placeholder and a body
/// placeholder carrying the notes, one paragraph per line.
pub(crate) fn notes_slide_xml(notes: &str) -> Vec<u8> {
    let paragraphs: String = notes
        .split('\n')
        .map(|line| {
            let line = line.trim_end_matches('\r');
            if line.is_empty() {
                "<a:p><a:endParaRPr lang=\"en-US\"/></a:p>".to_string()
            } else {
                format!(
                    "<a:p><a:r><a:rPr lang=\"en-US\"/><a:t>{}</a:t></a:r></a:p>",
                    escape_text(line)
                )
            }
        })
        .collect();
    format!(
        "<?xml version=\"1.0\" encoding=\"UTF-8\" standalone=\"yes\"?>\n\
         <p:notes xmlns:a=\"http://schemas.openxmlformats.org/drawingml/2006/main\" \
         xmlns:r=\"http://schemas.openxmlformats.org/officeDocument/2006/relationships\" \
         xmlns:p=\"http://schemas.openxmlformats.org/presentationml/2006/main\">\
         <p:cSld><p:spTree>\
         <p:nvGrpSpPr><p:cNvPr id=\"1\" name=\"\"/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr>\
         <p:grpSpPr/>\
         <p:sp><p:nvSpPr><p:cNvPr id=\"2\" name=\"Slide Image Placeholder 1\"/>\
         <p:cNvSpPr><a:spLocks noGrp=\"1\" noRot=\"1\" noChangeAspect=\"1\"/></p:cNvSpPr>\
         <p:nvPr><p:ph type=\"sldImg\"/></p:nvPr></p:nvSpPr><p:spPr/></p:sp>\
         <p:sp><p:nvSpPr><p:cNvPr id=\"3\" name=\"Notes Placeholder 2\"/>\
         <p:cNvSpPr><a:spLocks noGrp=\"1\"/></p:cNvSpPr>\
         <p:nvPr><p:ph type=\"body\" idx=\"1\"/></p:nvPr></p:nvSpPr><p:spPr/>\
         <p:txBody><a:bodyPr/><a:lstStyle/>{paragraphs}</p:txBody></p:sp>\
         </p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:notes>"
    )
    .into_bytes()
}

#[cfg(test)]
mod tests {
    use super::*;

    fn slide(data: &mut SlideData) -> Slide<'_> {
        Slide {
            data,
            slide_cx: 12_192_000,
            slide_cy: 6_858_000,
        }
    }

    const PNG_MAGIC: [u8; 8] = [0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A];

    fn media_parts(d: &SlideData) -> Vec<String> {
        d.pending_rels
            .iter()
            .filter_map(|rel| match rel {
                PendingRel::Media { part, .. } => Some(part.clone()),
                _ => None,
            })
            .collect()
    }

    #[test]
    fn title_and_bullets_become_placeholders() {
        let mut d = SlideData::new();
        {
            let mut s = slide(&mut d);
            s.set_title("Quarterly Review").unwrap();
            s.add_bullets(&[
                Bullet::new("Revenue up 23%"),
                Bullet {
                    text: "EMEA".into(),
                    level: 1,
                    bold: true,
                },
            ])
            .unwrap();
            s.set_title("Again").unwrap();
        }
        let xml = String::from_utf8(d.to_xml()).unwrap();
        assert!(xml.contains("<p:ph type=\"title\"/>"));
        assert!(xml.contains("<a:t>Again</a:t>") && !xml.contains("Quarterly"));
        assert!(xml.contains("<p:ph type=\"body\" idx=\"1\"/>"));
        assert!(xml.contains("lvl=\"1\""));
        assert!(xml.contains("b=\"1\""));
        assert_eq!(d.shapes().len(), 2);
    }

    #[test]
    fn image_extension_follows_content() {
        let mut d = SlideData::new();
        slide(&mut d)
            .add_image(
                ImageSrc::Bytes {
                    data: vec![0xFF, 0xD8, 0xFF, 0xE0],
                    ext: "png".into(),
                },
                Emu(0),
                Emu(0),
                Emu(10),
                Emu(10),
            )
            .unwrap();
        slide(&mut d)
            .add_image(
                ImageSrc::Bytes {
                    data: PNG_MAGIC.to_vec(),
                    ext: "jpg".into(),
                },
                Emu(0),
                Emu(0),
                Emu(10),
                Emu(10),
            )
            .unwrap();
        let parts = media_parts(&d);
        assert!(parts[0].ends_with(".jpeg"), "{parts:?}");
        assert!(parts[1].ends_with(".png"), "{parts:?}");
    }

    #[test]
    fn the_same_picture_is_stored_once() {
        let mut d = SlideData::new();
        for _ in 0..2 {
            slide(&mut d)
                .insert_image_bytes(&PNG_MAGIC, Emu(0), Emu(0), Emu(10), Emu(10))
                .unwrap();
        }
        assert_eq!(media_parts(&d).len(), 1);
        assert_eq!(d.shapes().len(), 2);
    }

    #[test]
    fn content_that_is_not_an_image_is_refused() {
        // A file renamed to .png is not a picture: embedding it would copy whatever it holds
        // into a deck that is then shared.
        let dir = std::env::temp_dir().join(format!("zslide-not-an-image-{}", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        let disguised = dir.join("id_rsa.png");
        std::fs::write(&disguised, b"-----BEGIN OPENSSH PRIVATE KEY-----\n").unwrap();
        let mut d = SlideData::new();
        let from_path =
            slide(&mut d).add_image(ImageSrc::Path(disguised), Emu(0), Emu(0), Emu(1), Emu(1));
        let from_bytes = slide(&mut d).set_background_image(ImageSrc::Bytes {
            data: b"plain text".to_vec(),
            ext: "jpg".into(),
        });
        let gif = slide(&mut d).add_image(
            ImageSrc::Bytes {
                data: Vec::new(),
                ext: "gif".into(),
            },
            Emu(0),
            Emu(0),
            Emu(1),
            Emu(1),
        );
        std::fs::remove_dir_all(&dir).unwrap();
        assert!(
            matches!(&from_path, Err(SlideError::InvalidInput(m)) if m.contains("not a PNG or JPEG")),
            "{from_path:?}"
        );
        assert!(from_bytes.is_err() && gif.is_err());
        assert!(media_parts(&d).is_empty());
        assert!(!String::from_utf8(d.to_xml()).unwrap().contains("<p:bg>"));
    }

    #[cfg(unix)]
    #[test]
    fn image_path_must_be_a_regular_file() {
        let mut d = SlideData::new();
        let dir = std::env::temp_dir().join(format!("zslide-dir-image-{}.png", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        let r =
            slide(&mut d).add_image(ImageSrc::Path(dir.clone()), Emu(0), Emu(0), Emu(1), Emu(1));
        std::fs::remove_dir_all(&dir).unwrap();
        assert!(
            matches!(&r, Err(SlideError::InvalidInput(m)) if m.contains("not a regular file")),
            "{r:?}"
        );
    }

    #[test]
    fn background_precedes_the_shape_tree() {
        let mut d = SlideData::new();
        slide(&mut d).set_background(Fill::Solid("#102030".into()));
        let xml = String::from_utf8(d.to_xml()).unwrap();
        assert!(xml.find("<p:bg>").unwrap() < xml.find("<p:spTree>").unwrap());
        assert!(xml.contains("<a:srgbClr val=\"102030\"/>"));
        assert_eq!(
            d.scene(12_192_000, 6_858_000).background,
            zavora_slide_layout::Color::from_hex("102030")
        );
    }

    #[test]
    fn notes_part_escapes_and_splits_lines() {
        let xml = String::from_utf8(notes_slide_xml("a < b & c\nsecond")).unwrap();
        assert!(xml.contains("a &lt; b &amp; c"));
        assert_eq!(xml.matches("<a:p>").count(), 2);
        assert!(xml.contains("<p:ph type=\"sldImg\"/>"));
    }

    /// Editing one shape does not change which shape another drawn item names, on a new deck
    /// and on a reopened one.
    #[test]
    fn a_shape_index_still_names_the_same_shape_after_another_is_edited() {
        use crate::presentation::Presentation;
        use crate::units::Layout;
        use zavora_slide_layout::{Item, ItemSource, Scene};

        let mut pres = Presentation::new();
        pres.add_slide(Layout::Blank);
        {
            let mut s = pres.slide_mut(0).unwrap();
            for (i, text) in ["Alpha", "Beta", "Gamma"].iter().enumerate() {
                s.add_text_box(
                    text,
                    Emu::inches(1.0),
                    Emu::inches(1.0 + i as f64),
                    Emu::inches(4.0),
                    Emu::inches(1.0),
                );
            }
        }
        let reopened = Presentation::open_from_bytes(&pres.save_to_buffer().unwrap()).unwrap();
        let gamma = |scene: &Scene| {
            let at = scene
                .items
                .iter()
                .position(|item| {
                    matches!(item, Item::Text { lines, .. }
                        if lines.iter().any(|l| l.text.contains("Gamma")))
                })
                .expect("Gamma is drawn");
            scene.source_of(at)
        };
        for mut deck in [pres, reopened] {
            let before = deck.slide(0).unwrap().scene();
            assert!(before.is_attributed(), "every drawn item names its source");
            assert_eq!(gamma(&before), Some(ItemSource::Shape(2)));
            deck.slide_mut(0)
                .unwrap()
                .add_paragraph(0, "Alpha, revised at considerably greater length")
                .unwrap();
            assert_eq!(
                gamma(&deck.slide(0).unwrap().scene()),
                Some(ItemSource::Shape(2))
            );
        }
    }
}
