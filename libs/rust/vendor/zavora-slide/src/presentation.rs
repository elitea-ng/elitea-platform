//! High-level PowerPoint (.pptx) presentation API.

use std::collections::{HashMap, HashSet};
use std::io::{Seek, Write};
use std::path::Path;
use std::sync::Arc;

use zavora_slide_opc::{OpcPackage, PackageLimits, rel_types};
use zavora_slide_oxml::{Document, Element, Node, Presentation as PresXml, RawPart, SlideIdEntry};

use crate::error::{Result, SlideError};
use crate::slide::{PendingRel, Slide, SlideData};
use crate::template;
use crate::units::{Layout, SlideSize};

/// An in-memory presentation.
///
/// Every slide is held as its slide part's XML tree, so a new deck and an opened one take the
/// same edits and read back the same way. A deck opened from a file also keeps the original
/// package: saving it re-emits every part byte for byte except the ones an edit changed.
pub struct Presentation {
    pres: PresXml,
    master: RawPart,
    layout: RawPart,
    theme: RawPart,
    slides: Vec<SlideData>,
    /// Original package when opened from an existing `.pptx`. Re-emitted on save with only the
    /// edited parts replaced (an **overlay save**).
    source: Option<OpcPackage>,
    /// Set when slides of a source-backed deck were added, duplicated, reordered or deleted: the
    /// overlay save rebuilds `sldIdLst`/presentation rels from the surviving slides' identities
    /// and prunes removed parts, keeping master/layouts/theme/other parts byte-identical.
    reordered: bool,
    /// `docProps/core.xml` of a new deck, edited by [`Presentation::set_core_properties`].
    core_xml: Vec<u8>,
    /// The theme colours of a new deck by name, for drawing.
    theme_colours: Arc<HashMap<String, String>>,
}

impl Presentation {
    /// Create a blank 16:9 deck: one master, one layout, one theme, zero slides.
    pub fn new() -> Self {
        let mut pres = PresXml::new();
        pres.master_ids.push(SlideIdEntry {
            id: 2147483648,
            r_id: "rId1".into(),
        });
        Self {
            pres,
            master: RawPart::from_xml(template::SLIDE_MASTER_XML.as_bytes()),
            layout: RawPart::from_xml(template::SLIDE_LAYOUT_XML.as_bytes()),
            theme: RawPart::from_xml(template::THEME_XML.as_bytes()),
            slides: Vec::new(),
            source: None,
            reordered: false,
            core_xml: template::CORE_XML.as_bytes().to_vec(),
            theme_colours: Arc::new(theme_colours(template::THEME_XML.as_bytes())),
        }
    }

    /// Open an existing `.pptx`. The original package is preserved; on
    /// [`save`](Self::save) it is re-emitted with all parts byte-identical except
    /// the ones you actually edited (an **overlay save**). Master, layouts, theme, untouched
    /// slides, and media are preserved verbatim, and an edited slide keeps everything the edit
    /// did not touch.
    ///
    /// The package is read within [`PackageLimits::DEFAULT`]; use
    /// [`Presentation::open_with_limits`] for files from an untrusted source.
    pub fn open<P: AsRef<Path>>(path: P) -> Result<Self> {
        Self::open_from_package(OpcPackage::open(path)?)
    }

    /// Open an existing `.pptx` (see [`Presentation::open`]), refusing a
    /// package that exceeds `limits`.
    ///
    /// ```no_run
    /// use zavora_slide::{PackageLimits, Presentation};
    ///
    /// let limits = PackageLimits {
    ///     max_total_size: 256 * 1024 * 1024,
    ///     ..PackageLimits::default()
    /// };
    /// let deck = Presentation::open_with_limits("upload.pptx", &limits)?;
    /// # Ok::<(), zavora_slide::SlideError>(())
    /// ```
    ///
    /// # Errors
    ///
    /// Returns [`SlideError::Opc`] wrapping `OpcError::LimitExceeded` when the
    /// package is larger than `limits` allows.
    pub fn open_with_limits<P: AsRef<Path>>(path: P, limits: &PackageLimits) -> Result<Self> {
        let file = std::fs::File::open(path)?;
        Self::open_from_package(OpcPackage::from_reader_with_limits(file, limits)?)
    }

    /// Open from in-memory `.pptx` bytes (see [`Presentation::open`]).
    pub fn open_from_bytes(bytes: &[u8]) -> Result<Self> {
        Self::open_from_bytes_with_limits(bytes, &PackageLimits::DEFAULT)
    }

    /// Open from in-memory `.pptx` bytes, refusing a package that exceeds
    /// `limits` (see [`Presentation::open_with_limits`]).
    ///
    /// # Errors
    ///
    /// Returns [`SlideError::Opc`] wrapping `OpcError::LimitExceeded` when the
    /// package is larger than `limits` allows.
    pub fn open_from_bytes_with_limits(bytes: &[u8], limits: &PackageLimits) -> Result<Self> {
        Self::open_from_package(OpcPackage::from_reader_with_limits(
            std::io::Cursor::new(bytes),
            limits,
        )?)
    }

    fn open_from_package(pkg: OpcPackage) -> Result<Self> {
        let pres_xml = pkg
            .get_part("/ppt/presentation.xml")
            .ok_or_else(|| SlideError::NotFound("presentation.xml".into()))?;
        let parsed = PresXml::from_xml(pres_xml)?;

        let mut p = Presentation::new();
        p.pres.slide_size = parsed.slide_size.clone();

        // Slides in id-list order; resolve each rel target to a part.
        let rels = pkg.get_part_rels("/ppt/presentation.xml");
        let mut seen_parts = HashSet::new();
        // What many slides share — a picture, a layout's placeholder boxes, a theme's colours — is
        // read once and shared, so the memory and time an open takes follow the package's size,
        // not its slide count times the size of what the slides point at.
        let mut shared_media: HashMap<String, Arc<[u8]>> = HashMap::new();
        let mut shared_layouts: HashMap<String, SharedLayout> = HashMap::new();
        for entry in &parsed.slide_ids {
            let target = rels
                .and_then(|r| r.get_by_id(&entry.r_id))
                .map(|rel| {
                    normalize_part_path(&OpcPackage::resolve_rel_target(
                        "/ppt/presentation.xml",
                        &rel.target,
                    ))
                })
                .filter(|part| pkg.get_part(part).is_some());
            // A slide id whose relationship names no slide part is not a slide: PowerPoint
            // drops it, and keeping it would add an empty slide that is not in the file. The
            // save rewrites the slide list without it.
            let Some(part_path) = target else {
                p.reordered = true;
                continue;
            };
            // A slide part listed twice would be parsed, and its pictures held, once per
            // listing: a few bytes of presentation.xml could multiply one part without bound.
            if !seen_parts.insert(part_path.clone()) {
                return Err(SlideError::InvalidInput(format!(
                    "presentation.xml lists slide part '{part_path}' more than once; \
                     the package is malformed"
                )));
            }
            let part = pkg.get_part(&part_path).unwrap_or_default();
            let mut data = SlideData::new();
            data.sld_id = Some((entry.id, entry.r_id.clone()));
            data.source_part = Some(part_path.clone());
            data.dom = zavora_slide_oxml::SlideDom::parse(part)?;
            data.rel_ids = HashSet::new();

            if let Some(slide_rels) = pkg.get_part_rels(&part_path) {
                data.rel_ids = slide_rels.items.iter().map(|rel| rel.id.clone()).collect();

                // The pictures and charts this slide points at, taken now because the package
                // is not kept for drawing: a slide whose content is a picture drew as nothing
                // without them.
                for rel in slide_rels
                    .get_all_by_type(rel_types::IMAGE)
                    .into_iter()
                    .chain(slide_rels.get_all_by_type(rel_types::CHART))
                {
                    let media_path = normalize_part_path(&OpcPackage::resolve_rel_target(
                        &part_path,
                        &rel.target,
                    ));
                    if let Some(bytes) = pkg.get_part(&media_path) {
                        let shared = shared_media
                            .entry(media_path)
                            .or_insert_with(|| Arc::from(bytes));
                        data.media.insert(rel.id.clone(), shared.clone());
                    }
                }

                // Where the layout puts each placeholder, and where the master puts the ones the
                // layout leaves alone. A placeholder on a slide states no box of its own, and the
                // file says where it goes.
                if let Some(layout_rel) = slide_rels.get_by_type(rel_types::SLIDE_LAYOUT) {
                    let layout_path = normalize_part_path(&OpcPackage::resolve_rel_target(
                        &part_path,
                        &layout_rel.target,
                    ));
                    let layout = shared_layouts
                        .entry(layout_path)
                        .or_insert_with_key(|layout_path| read_layout(&pkg, layout_path));
                    data.layout_boxes = layout.boxes.clone();
                    data.theme_colours = layout.theme_colours.clone();
                }

                // The notes-slide part, if the slide has one.
                if let Some(notes_rel) = slide_rels.get_by_type(rel_types::NOTES_SLIDE) {
                    let notes_path = normalize_part_path(&OpcPackage::resolve_rel_target(
                        &part_path,
                        &notes_rel.target,
                    ));
                    if let Some(notes_bytes) = pkg.get_part(&notes_path)
                        && let Ok(notes_dom) = zavora_slide_oxml::NotesDom::parse(notes_bytes)
                    {
                        let text = notes_dom.notes_text();
                        if !text.is_empty() {
                            data.notes = Some(text);
                        }
                        data.notes_dom = Some(notes_dom);
                        data.notes_part = Some(notes_path);
                    }
                }
            }
            data.dirty = false;
            p.slides.push(data);
        }
        p.resync_build_ids_only();
        // Preserve the original package for a faithful round-trip on save.
        p.source = Some(pkg);
        Ok(p)
    }

    /// Number of slides in the deck.
    pub fn slide_count(&self) -> usize {
        self.slides.len()
    }

    /// Set the deck slide size. Shapes keep their positions; on an opened deck only
    /// `presentation.xml`'s `p:sldSz` changes.
    pub fn set_slide_size(&mut self, size: SlideSize) {
        let (cx, cy, ty) = size.dims();
        self.pres.slide_size.cx = cx;
        self.pres.slide_size.cy = cy;
        self.pres.slide_size.ty = Some(ty.to_string());
        if let Some(pkg) = &mut self.source
            && let Some(xml) = pkg.get_part("/ppt/presentation.xml")
            && let Ok(mut doc) = Document::parse(xml)
        {
            if let Some(size) = doc
                .root_mut()
                .and_then(|root| find_child_named_mut(root, b"sldSz"))
            {
                size.set_attr(b"cx", cx.to_string().as_bytes());
                size.set_attr(b"cy", cy.to_string().as_bytes());
                size.set_attr(b"type", ty.as_bytes());
            }
            pkg.set_part("/ppt/presentation.xml", doc.to_bytes());
        }
    }

    /// Apply a theme (accent and other scheme colours, heading and body fonts) to the deck.
    ///
    /// On an opened deck the change is made in the deck's own theme parts: the named colours
    /// and the two Latin typefaces are replaced and everything else in the theme is kept.
    ///
    /// # Errors
    ///
    /// Returns [`SlideError::InvalidInput`] when a colour is not a six-digit hex value or a
    /// colour name is not a theme colour.
    pub fn apply_theme(&mut self, theme: &crate::theme::ThemeSpec) -> Result<()> {
        let overrides = theme.colour_overrides()?;
        let recolour = |colours: &HashMap<String, String>| -> Arc<HashMap<String, String>> {
            let mut colours = colours.clone();
            for (name, hex) in &overrides {
                colours.insert(name.clone(), hex.clone());
                if let Some(alias) = match name.as_str() {
                    "lt1" => Some("bg1"),
                    "lt2" => Some("bg2"),
                    "dk1" => Some("tx1"),
                    "dk2" => Some("tx2"),
                    _ => None,
                } {
                    colours.insert(alias.into(), hex.clone());
                }
            }
            Arc::new(colours)
        };
        match &mut self.source {
            Some(pkg) => {
                let themes: Vec<String> = pkg
                    .part_names()
                    .filter(|name| name.starts_with("/ppt/theme/") && name.ends_with(".xml"))
                    .map(str::to_string)
                    .collect();
                for part in themes {
                    let Some(xml) = pkg.get_part(&part) else {
                        continue;
                    };
                    let updated = crate::theme::apply_theme_to_xml(xml, theme, &overrides)?;
                    pkg.set_part(&part, updated);
                }
            }
            None => {
                self.theme = RawPart {
                    xml: theme.build_theme_xml(),
                };
                self.theme_colours = Arc::new(theme_colours(&self.theme.to_xml()));
            }
        }
        for slide in &mut self.slides {
            let base = if self.source.is_some() {
                slide.theme_colours.as_ref().clone()
            } else {
                self.theme_colours.as_ref().clone()
            };
            slide.theme_colours = recolour(&base);
        }
        Ok(())
    }

    /// Read core document properties from `docProps/core.xml`, including any set on this deck
    /// before it was saved.
    pub fn core_properties(&self) -> crate::core_properties::CoreProperties {
        if let Some(pkg) = &self.source
            && let Some(xml) = pkg.get_part("/docProps/core.xml")
        {
            return crate::core_properties::parse_core_properties(xml);
        }
        crate::core_properties::parse_core_properties(&self.core_xml)
    }

    /// Set core document properties. Only fields that are `Some` are written;
    /// `None` fields keep their current values.
    pub fn set_core_properties(&mut self, props: &crate::core_properties::CoreProperties) {
        if let Some(pkg) = &mut self.source {
            let existing = pkg
                .get_part("/docProps/core.xml")
                .unwrap_or(template::CORE_XML.as_bytes())
                .to_vec();
            let updated = crate::core_properties::apply_core_properties(&existing, props);
            pkg.set_part("/docProps/core.xml", updated);
            // A package that had no core properties part gains one.
            pkg.content_types
                .add_override("/docProps/core.xml", template::CT_CORE);
            pkg.package_rels
                .add_if_absent(template::RT_CORE, "docProps/core.xml");
        } else {
            self.core_xml = crate::core_properties::apply_core_properties(&self.core_xml, props);
        }
    }

    /// Rebuild the build-model `sldIdLst` from the current slide order: slide N (0-based) gets
    /// numeric id 256+N and presentation rel id rId(N+2) (rId1 is the master).
    fn resync_build_ids_only(&mut self) {
        self.pres.slide_ids = (0..self.slides.len())
            .map(|i| SlideIdEntry {
                id: 256 + i as u32,
                r_id: format!("rId{}", i + 2),
            })
            .collect();
    }

    /// Append a blank slide. Returns the new slide's 0-based index.
    ///
    /// On an opened deck the slide is bound to one of the deck's layouts of the requested type
    /// (any layout when it has none); a new deck has one structural layout, and `layout` is
    /// accepted for API stability.
    pub fn add_slide(&mut self, layout: Layout) -> usize {
        let mut data = SlideData::new();
        if self.source.is_some() {
            data.source_part = Some(self.fresh_slide_part_path());
            data.sld_id = Some((self.fresh_sld_id(), String::new()));
            data.new_blank_layout_type = Some(layout.layout_type().to_string());
            data.theme_colours = self
                .slides
                .first()
                .map(|s| s.theme_colours.clone())
                .unwrap_or_else(|| self.theme_colours.clone());
            data.layout_boxes = self
                .slides
                .first()
                .map(|s| s.layout_boxes.clone())
                .unwrap_or_default();
            // `rId1` is the layout; nothing else is reserved on a slide added to a file.
            data.rel_ids = ["rId1".to_string()].into_iter().collect();
            self.reordered = true;
        } else {
            data.theme_colours = self.theme_colours.clone();
        }
        self.slides.push(data);
        self.resync_build_ids_only();
        self.slides.len() - 1
    }

    /// Deep-copy the slide at `idx`, inserting the copy immediately after it.
    ///
    /// On a source-backed deck the copy is materialized faithfully: its part is a clone of the
    /// original (relationships included), so it references the same layout/media; master,
    /// layouts, theme and all other slides stay byte-identical. Charts added in this session are
    /// copied as charts of their own.
    pub fn duplicate_slide(&mut self, idx: usize) -> Result<usize> {
        let mut copy = self
            .slides
            .get(idx)
            .ok_or_else(|| SlideError::NotFound(self.slide_not_found(idx)))?
            .clone();
        copy.uid = crate::slide::next_slide_uid();
        for (next_chart, chart) in (self.next_chart_index()..).zip(copy.charts.iter_mut()) {
            chart.part_path = format!("/ppt/charts/chart{next_chart}.xml");
            chart.workbook_path =
                format!("/ppt/embeddings/Microsoft_Excel_Worksheet{next_chart}.xlsx");
        }
        if self.source.is_some() {
            let new_part = self.fresh_slide_part_path();
            let new_id = self.fresh_sld_id();
            copy.clone_rels_from = copy
                .clone_rels_from
                .clone()
                .or_else(|| copy.source_part.clone());
            copy.source_part = Some(new_part);
            copy.sld_id = Some((new_id, String::new()));
            // A copy of a slide that was itself added in this session is a new slide too.
            if copy.new_blank_layout_type.is_some() {
                copy.clone_rels_from = None;
            }
            // The copy's notes are written as a part of its own.
            if copy.notes_part.is_some() {
                copy.notes_dom = None;
                copy.notes_part = None;
            }
            copy.dirty = true;
            self.reordered = true;
        }
        self.slides.insert(idx + 1, copy);
        self.resync_build_ids_only();
        Ok(idx + 1)
    }

    /// A slide part path not already used by any slide or part (e.g. /ppt/slides/slideN.xml).
    fn fresh_slide_part_path(&self) -> String {
        let used: HashSet<&str> = self
            .slides
            .iter()
            .filter_map(|s| s.source_part.as_deref())
            .chain(self.source.iter().flat_map(|pkg| pkg.part_names()))
            .collect();
        (1..)
            .map(|n| format!("/ppt/slides/slide{n}.xml"))
            .find(|p| !used.contains(p.as_str()))
            .expect("an unused slide part name exists")
    }

    /// A numeric sldId greater than any in use (ids must be unique; PowerPoint
    /// uses values >= 256).
    fn fresh_sld_id(&self) -> u32 {
        self.slides
            .iter()
            .filter_map(|s| s.sld_id.as_ref().map(|(id, _)| *id))
            .max()
            .unwrap_or(255)
            + 1
    }

    /// The message for a slide index that does not exist.
    fn slide_not_found(&self, idx: usize) -> String {
        match self.slides.len() {
            0 => format!("slide index {idx}: the deck has no slides; add one first"),
            1 => format!("slide index {idx}: the deck has 1 slide, numbered 0"),
            n => format!(
                "slide index {idx}: the deck has {n} slides, numbered 0 to {}",
                n - 1
            ),
        }
    }

    /// Remove the slide at `idx`. On a source-backed deck this is faithful: the
    /// slide is dropped from `sldIdLst` and its part pruned, while master/
    /// layouts/theme/other slides stay byte-identical. Jumps added in this session that pointed
    /// at the deleted slide are removed with it.
    pub fn delete_slide(&mut self, idx: usize) -> Result<()> {
        if idx >= self.slides.len() {
            return Err(SlideError::NotFound(self.slide_not_found(idx)));
        }
        let removed = self.slides.remove(idx);
        for slide in &mut self.slides {
            let dangling: Vec<String> = slide
                .pending_rels
                .iter()
                .filter_map(|rel| match rel {
                    PendingRel::Slide { r_id, slide_uid } if *slide_uid == removed.uid => {
                        Some(r_id.clone())
                    }
                    _ => None,
                })
                .collect();
            for r_id in &dangling {
                slide.dom.remove_links_to(r_id);
                slide.pending_rels.retain(|rel| rel.r_id() != r_id);
                slide.dirty = true;
            }
        }
        if self.source.is_some() {
            self.reordered = true;
        }
        self.resync_build_ids_only();
        Ok(())
    }

    /// Move the slide at `from` to position `to`. Faithful on a source-backed
    /// deck (only `sldIdLst` order changes).
    pub fn move_slide(&mut self, from: usize, to: usize) -> Result<()> {
        let n = self.slides.len();
        if from >= n || to >= n {
            return Err(SlideError::NotFound(self.slide_not_found(from.max(to))));
        }
        let s = self.slides.remove(from);
        self.slides.insert(to, s);
        if self.source.is_some() {
            self.reordered = true;
        }
        self.resync_build_ids_only();
        Ok(())
    }

    /// Borrow a slide for editing. When the deck was opened from a source package, the edited
    /// slide is marked dirty and rewritten from its tree on save while every other part stays
    /// byte-identical (overlay save).
    pub fn slide_mut(&mut self, idx: usize) -> Result<Slide<'_>> {
        if idx >= self.slides.len() {
            return Err(SlideError::NotFound(self.slide_not_found(idx)));
        }
        let (cx, cy) = (self.pres.slide_size.cx, self.pres.slide_size.cy);
        let data = &mut self.slides[idx];
        data.dirty = true;
        Ok(Slide {
            data,
            slide_cx: cx,
            slide_cy: cy,
        })
    }

    /// The `chart_index` to pass to [`Slide::add_chart`] so the new chart's parts
    /// take names no chart or embedded workbook of this deck uses.
    ///
    /// A chart index names the chart part (`/ppt/charts/chart{n}.xml`) and its
    /// workbook; reusing one replaces another chart's data when the deck is saved.
    ///
    /// ```
    /// use zavora_slide::{ChartKind, ChartSpec, Emu, Layout, Presentation};
    ///
    /// let mut deck = Presentation::new();
    /// deck.add_slide(Layout::Blank);
    /// let spec = ChartSpec {
    ///     kind: ChartKind::ClusteredColumn,
    ///     categories: vec!["Q1".into(), "Q2".into()],
    ///     series: vec![("Revenue".into(), vec![1.0, 2.0])],
    ///     title: None,
    ///     legend_position: None,
    ///     data_labels: false,
    /// };
    /// for _ in 0..2 {
    ///     let index = deck.next_chart_index();
    ///     deck.slide_mut(0)?
    ///         .add_chart(&spec, Emu(0), Emu(0), Emu(914_400), Emu(914_400), index)?;
    /// }
    /// assert_eq!(deck.next_chart_index(), 3);
    /// # Ok::<(), zavora_slide::SlideError>(())
    /// ```
    pub fn next_chart_index(&self) -> usize {
        let number = |part: &str| {
            let part = part.trim_start_matches('/');
            part.strip_prefix("ppt/charts/chart")
                .and_then(|rest| rest.strip_suffix(".xml"))
                .or_else(|| {
                    part.strip_prefix("ppt/embeddings/Microsoft_Excel_Worksheet")
                        .and_then(|rest| rest.strip_suffix(".xlsx"))
                })
                .and_then(|n| n.parse::<usize>().ok())
        };
        let in_source = self
            .source
            .iter()
            .flat_map(|pkg| pkg.part_names())
            .filter_map(number);
        let added = self
            .slides
            .iter()
            .flat_map(|slide| &slide.charts)
            .flat_map(|chart| [number(&chart.part_path), number(&chart.workbook_path)])
            .flatten();
        in_source
            .chain(added)
            .max()
            .map_or(1, |highest| highest + 1)
    }

    /// Make a click on the shape at `shape_idx` of slide `slide` jump to slide
    /// `target` in slide show.
    ///
    /// The relationship to the target slide is added to the slide's `.rels`
    /// when the deck is saved. The jump follows the target slide when slides are moved, and is
    /// removed if the target slide is deleted.
    ///
    /// ```
    /// use zavora_slide::{Emu, Layout, Presentation};
    ///
    /// let mut deck = Presentation::new();
    /// deck.add_slide(Layout::Blank);
    /// deck.add_slide(Layout::Blank);
    /// let button = deck
    ///     .slide_mut(0)?
    ///     .add_text_box("Next", Emu::inches(1.0), Emu::inches(1.0), Emu::inches(2.0), Emu::inches(1.0))
    ///     .index();
    /// deck.set_shape_jump(0, button, 1)?;
    /// # Ok::<(), zavora_slide::SlideError>(())
    /// ```
    ///
    /// # Errors
    ///
    /// Returns [`SlideError::NotFound`] when either slide index is out of range and
    /// [`SlideError::InvalidInput`] when there is no shape at `shape_idx`.
    pub fn set_shape_jump(&mut self, slide: usize, shape_idx: usize, target: usize) -> Result<()> {
        let target_uid = self
            .slides
            .get(target)
            .ok_or_else(|| {
                SlideError::NotFound(format!("target {}", self.slide_not_found(target)))
            })?
            .uid;
        self.slide_mut(slide)?.set_shape_jump(shape_idx, target_uid)
    }

    /// Read-only borrow of a slide (does not invalidate the source package).
    pub fn slide(&self, idx: usize) -> Result<crate::slide::SlideRef<'_>> {
        let (cx, cy) = (self.pres.slide_size.cx, self.pres.slide_size.cy);
        let data = self
            .slides
            .get(idx)
            .ok_or_else(|| SlideError::NotFound(self.slide_not_found(idx)))?;
        Ok(crate::slide::SlideRef {
            data,
            slide_cx: cx,
            slide_cy: cy,
        })
    }

    /// Test/inspection helper: a slide's source part path and current DOM bytes,
    /// if it was opened from an existing deck.
    #[doc(hidden)]
    pub fn slide_dom_debug(&self, idx: usize) -> Option<(String, Vec<u8>)> {
        let s = self.slides.get(idx)?;
        Some((s.source_part.clone()?, s.dom.to_bytes()))
    }

    /// Test helper: return the current theme XML as a string.
    #[doc(hidden)]
    pub fn theme_xml_for_test(&self) -> String {
        if let Some(pkg) = &self.source
            && let Some(xml) = pkg.get_part("/ppt/theme/theme1.xml")
        {
            return String::from_utf8_lossy(xml).into_owned();
        }
        String::from_utf8_lossy(&self.theme.to_xml()).into_owned()
    }

    /// Test helper: return a reference to the internal slide data for assertions.
    #[doc(hidden)]
    pub fn slides_for_test(&self) -> &[SlideData] {
        &self.slides
    }

    /// Render a slide to PNG or SVG bytes at a default width (1280px).
    pub fn render_slide(&self, idx: usize, format: crate::units::RenderFormat) -> Result<Vec<u8>> {
        let data = self
            .slides
            .get(idx)
            .ok_or_else(|| SlideError::NotFound(self.slide_not_found(idx)))?;
        let scene = data.scene(self.pres.slide_size.cx, self.pres.slide_size.cy);
        const WIDTH: u32 = 1280;
        match format {
            crate::units::RenderFormat::Svg => {
                Ok(zavora_slide_render::scene_to_svg(&scene, WIDTH).into_bytes())
            }
            crate::units::RenderFormat::Png => zavora_slide_render::scene_to_png(&scene, WIDTH)
                .map_err(|e| SlideError::Unsupported(format!("render: {e}"))),
        }
    }

    /// Render the whole deck to a PDF (one page per slide) and return the bytes.
    pub fn to_pdf_bytes(&self) -> Result<Vec<u8>> {
        let scenes: Vec<_> = self
            .slides
            .iter()
            .map(|s| s.scene(self.pres.slide_size.cx, self.pres.slide_size.cy))
            .collect();
        zavora_slide_pdf::scenes_to_pdf(&scenes)
            .map_err(|e| SlideError::Unsupported(format!("pdf: {e}")))
    }

    /// Save the whole deck as a PDF (one page per slide).
    pub fn save_pdf<P: AsRef<Path>>(&self, path: P) -> Result<()> {
        std::fs::write(path, self.to_pdf_bytes()?)?;
        Ok(())
    }

    /// A text outline of the deck: per slide, its shape text and any notes.
    ///
    /// Produces a rich Markdown rendering with slide boundaries, tables as
    /// Markdown tables, notes as blockquotes, and shape text with labels.
    pub fn to_markdown(&self) -> String {
        crate::extraction::to_markdown(self)
    }

    /// Replace the categories and series of the `chart_idx`th chart on a slide (0 = the first
    /// chart in z-order). See [`Presentation::set_chart_data`].
    pub fn update_chart_data(
        &mut self,
        slide_idx: usize,
        chart_idx: usize,
        update: &crate::chart::ChartDataUpdate,
    ) -> Result<()> {
        let shape_idx = self
            .slide(slide_idx)?
            .shapes()
            .into_iter()
            .filter(|shape| shape.kind == "chart")
            .nth(chart_idx)
            .map(|shape| shape.index)
            .ok_or_else(|| {
                SlideError::NotFound(format!("chart {chart_idx} on slide {slide_idx}"))
            })?;
        self.set_chart_data(slide_idx, shape_idx, update)
    }

    /// Replace the categories and series of the chart at `shape_idx` on a slide.
    ///
    /// Works for a chart added in this session and for one opened from a file. The chart XML
    /// and its embedded workbook are both updated; an opened chart keeps all its styling.
    ///
    /// ```
    /// use zavora_slide::{ChartDataUpdate, ChartKind, ChartSpec, Emu, Layout, Presentation};
    ///
    /// let mut deck = Presentation::new();
    /// deck.add_slide(Layout::Blank);
    /// let spec = ChartSpec {
    ///     kind: ChartKind::ClusteredColumn,
    ///     categories: vec!["Q1".into(), "Q2".into()],
    ///     series: vec![("Revenue".into(), vec![1.0, 2.0])],
    ///     title: None,
    ///     legend_position: None,
    ///     data_labels: false,
    /// };
    /// let index = deck.next_chart_index();
    /// let chart = deck
    ///     .slide_mut(0)?
    ///     .add_chart(&spec, Emu(0), Emu(0), Emu(914_400), Emu(914_400), index)?;
    /// let update = ChartDataUpdate {
    ///     categories: vec!["Q1".into(), "Q2".into(), "Q3".into()],
    ///     series: vec![("Revenue".into(), vec![1.0, 2.0, 4.0])],
    /// };
    /// deck.set_chart_data(0, chart, &update)?;
    /// # Ok::<(), zavora_slide::SlideError>(())
    /// ```
    ///
    /// # Errors
    ///
    /// Returns [`SlideError::NotFound`] when the slide or chart does not exist,
    /// [`SlideError::InvalidInput`] when the shape is not a chart or the data is incomplete.
    pub fn set_chart_data(
        &mut self,
        slide_idx: usize,
        shape_idx: usize,
        update: &crate::chart::ChartDataUpdate,
    ) -> Result<()> {
        let missing = self.slide_not_found(slide_idx);
        let slide = self
            .slides
            .get_mut(slide_idx)
            .ok_or(SlideError::NotFound(missing))?;
        let shapes = slide.shapes();
        let shape = shapes.get(shape_idx).ok_or_else(|| {
            SlideError::NotFound(format!(
                "no shape at index {shape_idx} on slide {slide_idx} (it has {} shapes)",
                shapes.len()
            ))
        })?;
        if shape.kind != "chart" {
            return Err(SlideError::InvalidInput(format!(
                "shape at index {shape_idx} is a {}, not a chart",
                shape.kind
            )));
        }
        let r_id = slide
            .dom
            .all_shapes()
            .get(shape_idx)
            .and_then(|frame| frame.find_descendant(b"chart"))
            .and_then(|chart| chart.attr(b"r:id"))
            .map(|id| String::from_utf8_lossy(id).into_owned())
            .ok_or_else(|| {
                SlideError::InvalidInput(format!(
                    "the chart at index {shape_idx} names no chart part"
                ))
            })?;
        if let Some(entry) = slide.charts.iter_mut().find(|c| c.slide_r_id == r_id) {
            crate::chart::update_pending_chart(entry, update)?;
            let xml: Arc<[u8]> = Arc::from(entry.chart_xml.as_slice());
            slide.media.insert(r_id, xml);
            slide.dirty = true;
            return Ok(());
        }
        let part = slide.source_part.clone().ok_or_else(|| {
            SlideError::NotFound(format!("chart relationship {r_id} on slide {slide_idx}"))
        })?;
        let pkg = self.source.as_mut().ok_or_else(|| {
            SlideError::NotFound(format!("chart relationship {r_id} on slide {slide_idx}"))
        })?;
        // A duplicated slide's relationships are its original's until it is saved.
        let rels_part = slide.clone_rels_from.clone().unwrap_or(part);
        let xml = crate::chart::update_chart_data(pkg, &rels_part, &r_id, update)?;
        slide.media.insert(r_id, Arc::from(xml));
        Ok(())
    }

    /// Save to a file path.
    pub fn save<P: AsRef<Path>>(&self, path: P) -> Result<()> {
        if let Some(pkg) = self.overlay_package()? {
            pkg.save(path)?;
            return Ok(());
        }
        self.build_package()?.save(path)?;
        Ok(())
    }

    /// Serialize the package to bytes.
    pub fn save_to_buffer(&self) -> Result<Vec<u8>> {
        let mut buf = std::io::Cursor::new(Vec::new());
        self.write_to(&mut buf)?;
        Ok(buf.into_inner())
    }

    fn write_to<W: Write + Seek>(&self, w: W) -> Result<()> {
        if let Some(pkg) = self.overlay_package()? {
            pkg.write_to(w)?;
            return Ok(());
        }
        self.build_package()?.write_to(w)?;
        Ok(())
    }

    /// When the deck was opened from a source package, return a faithful package:
    /// the original parts byte-for-byte, with only the edited slides, their new media, charts,
    /// links and notes, and the slide list changed.
    fn overlay_package(&self) -> Result<Option<OpcPackage>> {
        let Some(src) = &self.source else {
            return Ok(None);
        };
        let mut pkg = src.clone();
        if self.reordered {
            self.apply_reorder(&mut pkg)?;
        }
        let parts_by_uid: HashMap<u64, String> = self
            .slides
            .iter()
            .filter_map(|s| Some((s.uid, s.source_part.clone()?)))
            .collect();
        for slide in &self.slides {
            let Some(part) = &slide.source_part else {
                continue;
            };
            if slide.dirty {
                pkg.set_part(part, slide.dom.to_bytes());
            }
            write_slide_additions(&mut pkg, part, slide, &|uid| {
                parts_by_uid.get(&uid).cloned()
            });
            if let (Some(notes_dom), Some(notes_part)) = (&slide.notes_dom, &slide.notes_part) {
                if slide.dirty {
                    pkg.set_part(notes_part, notes_dom.to_bytes());
                }
            } else if let Some(notes) = &slide.notes {
                add_notes_part(&mut pkg, part, notes)?;
            }
        }
        Ok(Some(pkg))
    }

    /// Rewrite the source `presentation.xml`'s `<p:sldIdLst>` to the current
    /// slides (in order), materialize added and duplicated slides, prune deleted slide
    /// parts/rels, and keep everything else byte-identical.
    fn apply_reorder(&self, pkg: &mut OpcPackage) -> Result<()> {
        // Highest presentation rel id in use → base for allocating new slide rels.
        let mut next_rid = pkg
            .get_part_rels("/ppt/presentation.xml")
            .map(|r| {
                r.items
                    .iter()
                    .filter_map(|x| x.id.strip_prefix("rId").and_then(|s| s.parse::<u32>().ok()))
                    .max()
                    .unwrap_or(1)
            })
            .unwrap_or(1)
            + 1;

        // Effective presentation rel id per slide (new/cloned slides get a fresh one).
        let mut eff_rids: Vec<String> = Vec::with_capacity(self.slides.len());
        for s in &self.slides {
            let new_part = s
                .source_part
                .as_ref()
                .expect("an opened deck's slide has a part");
            if let Some(orig_part) = &s.clone_rels_from {
                let rid = format!("rId{next_rid}");
                next_rid += 1;
                pkg.set_part(new_part, s.dom.to_bytes());
                pkg.content_types.add_override(new_part, template::CT_SLIDE);
                // The copy's relationships are its original's, without the original's notes:
                // two slides cannot share a notes part.
                if let Some(mut orig_rels) = pkg.get_part_rels(orig_part).cloned() {
                    orig_rels
                        .items
                        .retain(|rel| rel.rel_type != rel_types::NOTES_SLIDE);
                    orig_rels.touch();
                    pkg.part_rels.insert(new_part.clone(), orig_rels);
                }
                let target = new_part.strip_prefix("/ppt/").unwrap_or(new_part);
                pkg.get_or_create_part_rels("/ppt/presentation.xml")
                    .add_with_id(&rid, rel_types::SLIDE, target);
                eff_rids.push(rid);
            } else if let Some(lt) = &s.new_blank_layout_type {
                let rid = format!("rId{next_rid}");
                next_rid += 1;
                // Bind to an existing layout of the requested type (fallback: any).
                let layout = find_layout_by_type(pkg, lt)
                    .or_else(|| find_layout_by_type(pkg, ""))
                    .ok_or_else(|| {
                        SlideError::Unsupported("deck has no slide layout to bind".into())
                    })?;
                pkg.set_part(new_part, s.dom.to_bytes());
                pkg.content_types.add_override(new_part, template::CT_SLIDE);
                let layout_target = relative_part_target(new_part, &layout);
                let mut srels = zavora_slide_opc::Relationships::new();
                srels.add_with_id("rId1", rel_types::SLIDE_LAYOUT, &layout_target);
                pkg.part_rels.insert(new_part.clone(), srels);
                let target = new_part.strip_prefix("/ppt/").unwrap_or(new_part);
                pkg.get_or_create_part_rels("/ppt/presentation.xml")
                    .add_with_id(&rid, rel_types::SLIDE, target);
                eff_rids.push(rid);
            } else {
                eff_rids.push(
                    s.sld_id
                        .as_ref()
                        .expect("reorder requires sld_id")
                        .1
                        .clone(),
                );
            }
        }

        let pres_xml = pkg
            .get_part("/ppt/presentation.xml")
            .ok_or_else(|| SlideError::NotFound("presentation.xml".into()))?;
        let mut doc =
            Document::parse(pres_xml).map_err(|e| SlideError::Unsupported(e.to_string()))?;

        // Build the new <p:sldId> children from current slides, in order.
        let mut new_ids: Vec<Node> = Vec::new();
        let mut kept_rids: HashSet<String> = HashSet::new();
        for (s, rid) in self.slides.iter().zip(&eff_rids) {
            let id = s.sld_id.as_ref().expect("reorder requires sld_id").0;
            kept_rids.insert(rid.clone());
            let xml = format!("<p:sldId id=\"{id}\" r:id=\"{rid}\"/>");
            let frag = Document::parse(xml.as_bytes())
                .map_err(|e| SlideError::Unsupported(e.to_string()))?;
            new_ids.extend(
                frag.nodes
                    .into_iter()
                    .filter(|n| matches!(n, Node::Element(_))),
            );
        }

        // Replace the sldIdLst's children in place (preserving the list element), or add the
        // list after the master and notes-master lists when the deck had no slides.
        if let Some(root) = doc.root_mut() {
            if let Some(lst) = find_child_named_mut(root, b"sldIdLst") {
                lst.children = new_ids;
                if lst.self_closing {
                    lst.self_closing = false;
                    lst.dirty = true;
                }
            } else if !new_ids.is_empty() {
                let mut lst = Document::parse(b"<p:sldIdLst></p:sldIdLst>")
                    .map_err(|e| SlideError::Unsupported(e.to_string()))?
                    .nodes
                    .into_iter()
                    .find_map(|n| match n {
                        Node::Element(e) => Some(e),
                        Node::Raw(_) => None,
                    })
                    .expect("literal list element");
                lst.children = new_ids;
                let at = root
                    .children
                    .iter()
                    .rposition(|n| {
                        matches!(n, Node::Element(e) if matches!(
                            e.local_name(),
                            b"sldMasterIdLst" | b"notesMasterIdLst" | b"handoutMasterIdLst"
                        ))
                    })
                    .map_or(0, |i| i + 1);
                root.children.insert(at, Node::Element(lst));
            }
        }
        pkg.set_part("/ppt/presentation.xml", doc.to_bytes());

        // Drop presentation→slide rels not referenced by the new sldIdLst.
        if let Some(rels) = pkg.part_rels.get_mut("/ppt/presentation.xml") {
            let before = rels.items.len();
            rels.items
                .retain(|r| r.rel_type != rel_types::SLIDE || kept_rids.contains(&r.id));
            if rels.items.len() != before {
                rels.touch();
            }
        }

        // Prune slide parts (and rels/content-type/notes) no longer referenced.
        let kept: HashSet<&str> = self
            .slides
            .iter()
            .filter_map(|s| s.source_part.as_deref())
            .collect();
        let all_slide_parts: Vec<String> = pkg
            .part_names()
            .filter(|n| n.starts_with("/ppt/slides/slide") && n.ends_with(".xml"))
            .map(|s| s.to_string())
            .collect();
        for part in all_slide_parts {
            if !kept.contains(part.as_str()) {
                // The deleted slide's notes go with it: a notes part pointing at a missing slide
                // is a broken relationship.
                if let Some(notes) = pkg
                    .get_part_rels(&part)
                    .and_then(|rels| rels.get_by_type(rel_types::NOTES_SLIDE))
                    .map(|rel| {
                        normalize_part_path(&OpcPackage::resolve_rel_target(&part, &rel.target))
                    })
                {
                    pkg.remove_part(&notes);
                    pkg.part_rels.remove(&notes);
                    pkg.content_types.remove_override(&notes);
                }
                pkg.remove_part(&part);
                pkg.part_rels.remove(&part);
                pkg.content_types.remove_override(&part);
            }
        }
        // A slide that jumped to a deleted slide keeps its link but loses the target: point
        // nothing at a missing part.
        let remaining: Vec<String> = pkg
            .part_rels
            .keys()
            .filter(|n| n.starts_with("/ppt/slides/slide"))
            .cloned()
            .collect();
        for part in remaining {
            let dead: Vec<String> = pkg
                .get_part_rels(&part)
                .map(|rels| {
                    rels.items
                        .iter()
                        .filter(|rel| rel.rel_type == rel_types::SLIDE)
                        .filter(|rel| {
                            let target = normalize_part_path(&OpcPackage::resolve_rel_target(
                                &part,
                                &rel.target,
                            ));
                            pkg.get_part(&target).is_none()
                        })
                        .map(|rel| rel.id.clone())
                        .collect()
                })
                .unwrap_or_default();
            if dead.is_empty() {
                continue;
            }
            if let Some(rels) = pkg.part_rels.get_mut(&part) {
                rels.items.retain(|rel| !dead.contains(&rel.id));
                rels.touch();
            }
            if let Some(bytes) = pkg.get_part(&part)
                && let Ok(mut dom) = zavora_slide_oxml::SlideDom::parse(bytes)
            {
                for r_id in &dead {
                    dom.remove_links_to(r_id);
                }
                pkg.set_part(&part, dom.to_bytes());
            }
        }
        Ok(())
    }

    /// Assemble the full OPC package of a new deck: parts, content types, and relationships.
    fn build_package(&self) -> Result<OpcPackage> {
        let mut pkg = OpcPackage::new_pptx();
        let ct = &mut pkg.content_types;
        ct.add_override(
            "/ppt/slideMasters/slideMaster1.xml",
            template::CT_SLIDE_MASTER,
        );
        ct.add_override(
            "/ppt/slideLayouts/slideLayout1.xml",
            template::CT_SLIDE_LAYOUT,
        );
        ct.add_override("/ppt/theme/theme1.xml", template::CT_THEME);
        ct.add_override("/ppt/presProps.xml", template::CT_PRES_PROPS);
        ct.add_override("/ppt/viewProps.xml", template::CT_VIEW_PROPS);
        ct.add_override("/ppt/tableStyles.xml", template::CT_TABLE_STYLES);
        ct.add_override("/docProps/core.xml", template::CT_CORE);
        ct.add_override("/docProps/app.xml", template::CT_APP);

        let has_notes = self.slides.iter().any(|s| s.notes.is_some());
        let aux = self.slides.len() + 2;
        let notes_master_rid = format!("rId{}", aux + 4);
        let mut pres = self.pres.clone();
        if has_notes {
            pres.notes_master_r_ids = vec![notes_master_rid.clone()];
        }

        // Core + standard auxiliary parts (every real .pptx ships these).
        pkg.set_part("/ppt/presentation.xml", pres.to_xml()?);
        pkg.set_part("/ppt/slideMasters/slideMaster1.xml", self.master.to_xml());
        pkg.set_part("/ppt/slideLayouts/slideLayout1.xml", self.layout.to_xml());
        pkg.set_part("/ppt/theme/theme1.xml", self.theme.to_xml());
        pkg.set_part(
            "/ppt/presProps.xml",
            template::PRES_PROPS_XML.as_bytes().to_vec(),
        );
        pkg.set_part(
            "/ppt/viewProps.xml",
            template::VIEW_PROPS_XML.as_bytes().to_vec(),
        );
        pkg.set_part(
            "/ppt/tableStyles.xml",
            template::TABLE_STYLES_XML.as_bytes().to_vec(),
        );
        pkg.set_part("/docProps/core.xml", self.core_xml.clone());
        pkg.set_part("/docProps/app.xml", template::APP_XML.as_bytes().to_vec());

        // Package-level rels add docProps (presentation is already rId1 here).
        pkg.package_rels
            .add_if_absent(template::RT_CORE, "docProps/core.xml");
        pkg.package_rels
            .add_if_absent(template::RT_EXTENDED, "docProps/app.xml");

        // presentation.xml rels: master (rId1), slides (rId2..), then aux parts.
        {
            let rels = pkg.get_or_create_part_rels("/ppt/presentation.xml");
            rels.add_with_id(
                "rId1",
                rel_types::SLIDE_MASTER,
                "slideMasters/slideMaster1.xml",
            );
            for idx in 0..self.slides.len() {
                rels.add_with_id(
                    &format!("rId{}", idx + 2),
                    rel_types::SLIDE,
                    &format!("slides/slide{}.xml", idx + 1),
                );
            }
            rels.add_with_id(
                &format!("rId{aux}"),
                template::RT_PRES_PROPS,
                "presProps.xml",
            );
            rels.add_with_id(
                &format!("rId{}", aux + 1),
                template::RT_VIEW_PROPS,
                "viewProps.xml",
            );
            rels.add_with_id(
                &format!("rId{}", aux + 2),
                rel_types::THEME,
                "theme/theme1.xml",
            );
            rels.add_with_id(
                &format!("rId{}", aux + 3),
                template::RT_TABLE_STYLES,
                "tableStyles.xml",
            );
            if has_notes {
                rels.add_with_id(
                    &notes_master_rid,
                    template::RT_NOTES_MASTER,
                    "notesMasters/notesMaster1.xml",
                );
            }
        }

        // Master → layout (rId1) + theme (rId2).
        {
            let rels = pkg.get_or_create_part_rels("/ppt/slideMasters/slideMaster1.xml");
            rels.add_with_id(
                "rId1",
                rel_types::SLIDE_LAYOUT,
                "../slideLayouts/slideLayout1.xml",
            );
            rels.add_with_id("rId2", rel_types::THEME, "../theme/theme1.xml");
        }

        // Layout → master (rId1).
        {
            let rels = pkg.get_or_create_part_rels("/ppt/slideLayouts/slideLayout1.xml");
            rels.add_with_id(
                "rId1",
                rel_types::SLIDE_MASTER,
                "../slideMasters/slideMaster1.xml",
            );
        }

        let parts_by_uid: HashMap<u64, String> = self
            .slides
            .iter()
            .enumerate()
            .map(|(idx, s)| (s.uid, format!("/ppt/slides/slide{}.xml", idx + 1)))
            .collect();

        // Each slide part + its layout rel (+ notes rel when present).
        for (idx, slide) in self.slides.iter().enumerate() {
            let part = format!("/ppt/slides/slide{}.xml", idx + 1);
            pkg.content_types.add_override(&part, template::CT_SLIDE);
            pkg.set_part(&part, slide.dom.to_bytes());
            {
                let rels = pkg.get_or_create_part_rels(&part);
                rels.add_with_id(
                    "rId1",
                    rel_types::SLIDE_LAYOUT,
                    "../slideLayouts/slideLayout1.xml",
                );
                if slide.notes.is_some() {
                    rels.add_with_id(
                        "rId2",
                        template::RT_NOTES_SLIDE,
                        &format!("../notesSlides/notesSlide{}.xml", idx + 1),
                    );
                }
            }
            write_slide_additions(&mut pkg, &part, slide, &|uid| {
                parts_by_uid.get(&uid).cloned()
            });

            // notesSlide part: links to the notes master and back to its slide.
            if let Some(notes) = &slide.notes {
                let np = format!("/ppt/notesSlides/notesSlide{}.xml", idx + 1);
                pkg.content_types
                    .add_override(&np, template::CT_NOTES_SLIDE);
                pkg.set_part(&np, crate::slide::notes_slide_xml(notes));
                let nrels = pkg.get_or_create_part_rels(&np);
                nrels.add_with_id(
                    "rId1",
                    template::RT_NOTES_MASTER,
                    "../notesMasters/notesMaster1.xml",
                );
                nrels.add_with_id(
                    "rId2",
                    template::RT_SLIDE,
                    &format!("../slides/slide{}.xml", idx + 1),
                );
            }
        }

        // The notes master and the theme of its own that PowerPoint gives it, named from
        // presentation.xml's notesMasterIdLst.
        if has_notes {
            pkg.content_types.add_override(
                "/ppt/notesMasters/notesMaster1.xml",
                template::CT_NOTES_MASTER,
            );
            pkg.set_part(
                "/ppt/notesMasters/notesMaster1.xml",
                template::NOTES_MASTER_XML.as_bytes().to_vec(),
            );
            pkg.content_types
                .add_override("/ppt/theme/theme2.xml", template::CT_THEME);
            pkg.set_part(
                "/ppt/theme/theme2.xml",
                template::THEME_XML.as_bytes().to_vec(),
            );
            pkg.get_or_create_part_rels("/ppt/notesMasters/notesMaster1.xml")
                .add_with_id("rId1", rel_types::THEME, "../theme/theme2.xml");
        }

        Ok(pkg)
    }
}

impl Default for Presentation {
    fn default() -> Self {
        Self::new()
    }
}

/// Write what a slide's edits added: chart parts, media parts, and the relationships its
/// links, pictures and jumps name. `part_of` resolves a slide identity to its part name.
fn write_slide_additions(
    pkg: &mut OpcPackage,
    part: &str,
    slide: &SlideData,
    part_of: &dyn Fn(u64) -> Option<String>,
) {
    if !slide.charts.is_empty() {
        crate::chart::write_chart_parts(pkg, part, &slide.charts);
    }
    for pending in &slide.pending_rels {
        if let PendingRel::Media {
            part: media, data, ..
        } = pending
        {
            pkg.set_part(media, data.to_vec());
            let ext = media.rsplit('.').next().unwrap_or_default();
            if let Some(content_type) = crate::slide::media_content_type(ext) {
                pkg.content_types
                    .add_default(&ext.to_ascii_lowercase(), content_type);
            }
        }
    }
    if slide.pending_rels.is_empty() {
        return;
    }
    let rels = pkg.get_or_create_part_rels(part);
    for pending in &slide.pending_rels {
        if rels.get_by_id(pending.r_id()).is_some() {
            continue;
        }
        match pending {
            PendingRel::Hyperlink { r_id, url } => {
                rels.add_with_id(r_id, rel_types::HYPERLINK, url);
                if let Some(rel) = rels.items.iter_mut().find(|rel| &rel.id == r_id) {
                    rel.target_mode = Some("External".to_string());
                }
            }
            PendingRel::Slide { r_id, slide_uid } => {
                if let Some(target) = part_of(*slide_uid) {
                    rels.add_with_id(r_id, rel_types::SLIDE, &relative_part_target(part, &target));
                }
            }
            PendingRel::Media {
                r_id, part: media, ..
            } => {
                rels.add_with_id(r_id, rel_types::IMAGE, &relative_part_target(part, media));
            }
        }
    }
}

/// Give a slide of an opened deck a notes part holding `notes`, adding the notes master (and
/// its theme, and its entry in `presentation.xml`) when the deck has none.
fn add_notes_part(pkg: &mut OpcPackage, slide_part: &str, notes: &str) -> Result<()> {
    let master = match pkg
        .get_part_rels("/ppt/presentation.xml")
        .and_then(|rels| rels.get_by_type(rel_types::NOTES_MASTER))
        .map(|rel| {
            normalize_part_path(&OpcPackage::resolve_rel_target(
                "/ppt/presentation.xml",
                &rel.target,
            ))
        })
        .filter(|part| pkg.get_part(part).is_some())
    {
        Some(master) => master,
        None => add_notes_master(pkg)?,
    };
    let notes_part = (1..)
        .map(|n| format!("/ppt/notesSlides/notesSlide{n}.xml"))
        .find(|name| pkg.get_part(name).is_none())
        .expect("an unused notes part name exists");
    pkg.set_part(&notes_part, crate::slide::notes_slide_xml(notes));
    pkg.content_types
        .add_override(&notes_part, template::CT_NOTES_SLIDE);
    let nrels = pkg.get_or_create_part_rels(&notes_part);
    nrels.add_with_id(
        "rId1",
        rel_types::NOTES_MASTER,
        &relative_part_target(&notes_part, &master),
    );
    nrels.add_with_id(
        "rId2",
        rel_types::SLIDE,
        &relative_part_target(&notes_part, slide_part),
    );
    let srels = pkg.get_or_create_part_rels(slide_part);
    let id = fresh_rel_id(srels);
    srels.add_with_id(
        &id,
        rel_types::NOTES_SLIDE,
        &relative_part_target(slide_part, &notes_part),
    );
    Ok(())
}

/// Add the template notes master and a theme of its own to an opened deck that has neither,
/// and name it in `presentation.xml`. Returns the notes master's part name.
fn add_notes_master(pkg: &mut OpcPackage) -> Result<String> {
    let master = (1..)
        .map(|n| format!("/ppt/notesMasters/notesMaster{n}.xml"))
        .find(|name| pkg.get_part(name).is_none())
        .expect("an unused notes master name exists");
    let theme = (1..)
        .map(|n| format!("/ppt/theme/theme{n}.xml"))
        .find(|name| pkg.get_part(name).is_none())
        .expect("an unused theme name exists");
    pkg.set_part(&master, template::NOTES_MASTER_XML.as_bytes().to_vec());
    pkg.content_types
        .add_override(&master, template::CT_NOTES_MASTER);
    pkg.set_part(&theme, template::THEME_XML.as_bytes().to_vec());
    pkg.content_types.add_override(&theme, template::CT_THEME);
    pkg.get_or_create_part_rels(&master).add_with_id(
        "rId1",
        rel_types::THEME,
        &relative_part_target(&master, &theme),
    );
    let prels = pkg.get_or_create_part_rels("/ppt/presentation.xml");
    let r_id = fresh_rel_id(prels);
    prels.add_with_id(
        &r_id,
        rel_types::NOTES_MASTER,
        &relative_part_target("/ppt/presentation.xml", &master),
    );

    let xml = pkg
        .get_part("/ppt/presentation.xml")
        .ok_or_else(|| SlideError::NotFound("presentation.xml".into()))?;
    let mut doc = Document::parse(xml).map_err(|e| SlideError::Unsupported(e.to_string()))?;
    let list = Document::parse(
        format!("<p:notesMasterIdLst><p:notesMasterId r:id=\"{r_id}\"/></p:notesMasterIdLst>")
            .as_bytes(),
    )
    .map_err(|e| SlideError::Unsupported(e.to_string()))?
    .nodes
    .into_iter()
    .find(|n| matches!(n, Node::Element(_)))
    .expect("literal list element");
    if let Some(root) = doc.root_mut() {
        root.children
            .retain(|n| !matches!(n, Node::Element(e) if e.local_name() == b"notesMasterIdLst"));
        // CT_Presentation: sldMasterIdLst, notesMasterIdLst, handoutMasterIdLst, sldIdLst, ...
        let at = root
            .children
            .iter()
            .position(|n| matches!(n, Node::Element(e) if e.local_name() == b"sldMasterIdLst"))
            .map_or(0, |i| i + 1);
        root.children.insert(at, list);
    }
    pkg.set_part("/ppt/presentation.xml", doc.to_bytes());
    Ok(master)
}

/// A relationship id the relationships do not use.
fn fresh_rel_id(rels: &zavora_slide_opc::Relationships) -> String {
    let highest = rels
        .items
        .iter()
        .filter_map(|rel| rel.id.strip_prefix("rId")?.parse::<u32>().ok())
        .max()
        .unwrap_or(0);
    format!("rId{}", highest + 1)
}

/// First direct child element of `el` with the given local name (mutable).
fn find_child_named_mut<'a>(el: &'a mut Element, local: &[u8]) -> Option<&'a mut Element> {
    el.children.iter_mut().find_map(|n| match n {
        Node::Element(e) if e.local_name() == local => Some(e),
        _ => None,
    })
}

/// Find a slideLayout part whose `sldLayout@type` equals `ty` (or any layout
/// when `ty` is empty). Returns the part path.
fn find_layout_by_type(pkg: &OpcPackage, ty: &str) -> Option<String> {
    let mut parts: Vec<&str> = pkg
        .part_names()
        .filter(|n| n.starts_with("/ppt/slideLayouts/slideLayout") && n.ends_with(".xml"))
        .collect();
    parts.sort();
    for part in parts {
        let bytes = pkg.get_part(part)?;
        let head = &bytes[..bytes.len().min(400)];
        let s = String::from_utf8_lossy(head);
        if ty.is_empty() {
            return Some(part.to_string());
        }
        if let Some(i) = s.find("<p:sldLayout")
            && s[i..]
                .split('>')
                .next()
                .is_some_and(|tag| tag.contains(&format!("type=\"{ty}\"")))
        {
            return Some(part.to_string());
        }
    }
    None
}

/// The target of a relationship from part `from` to part `to`, relative to `from`'s folder:
/// "/ppt/slides/slide3.xml" to "/ppt/slides/slide1.xml" is "slide1.xml".
fn relative_part_target(from: &str, to: &str) -> String {
    let from_dirs: Vec<&str> = from.trim_start_matches('/').split('/').collect();
    let from_dirs = &from_dirs[..from_dirs.len().saturating_sub(1)];
    let to_segments: Vec<&str> = to.trim_start_matches('/').split('/').collect();
    let common = from_dirs
        .iter()
        .zip(&to_segments)
        .take_while(|(a, b)| a == b)
        .count()
        .min(to_segments.len().saturating_sub(1));
    let mut target: Vec<&str> = vec![".."; from_dirs.len() - common];
    target.extend(&to_segments[common..]);
    target.join("/")
}

/// Normalize a part path by resolving `..` segments.
/// E.g. `/ppt/slides/../notesSlides/notesSlide1.xml` → `/ppt/notesSlides/notesSlide1.xml`.
fn normalize_part_path(path: &str) -> String {
    let mut segments: Vec<&str> = Vec::new();
    for seg in path.split('/') {
        if seg == ".." {
            segments.pop();
        } else if seg != "." {
            segments.push(seg);
        }
    }
    segments.join("/")
}

#[cfg(test)]
#[allow(clippy::items_after_test_module)]
mod tests {
    use super::*;

    #[test]
    fn relationship_targets_are_relative_to_the_source_folder() {
        assert_eq!(
            relative_part_target("/ppt/slides/slide3.xml", "/ppt/slides/slide1.xml"),
            "slide1.xml"
        );
        assert_eq!(
            relative_part_target("/ppt/slides/slide1.xml", "/ppt/media/image1.png"),
            "../media/image1.png"
        );
        assert_eq!(
            relative_part_target("/ppt/presentation.xml", "/ppt/slides/slide1.xml"),
            "slides/slide1.xml"
        );
    }

    #[test]
    fn new_is_blank() {
        let p = Presentation::new();
        assert_eq!(p.slide_count(), 0);
    }

    #[test]
    fn add_slides_increments() {
        let mut p = Presentation::new();
        assert_eq!(p.add_slide(Layout::TitleContent), 0);
        assert_eq!(p.add_slide(Layout::Blank), 1);
        assert_eq!(p.slide_count(), 2);
        assert_eq!(p.pres.slide_ids.len(), 2);
    }

    #[test]
    fn duplicate_delete_move_keep_ids_consistent() {
        let mut p = Presentation::new();
        p.add_slide(Layout::Blank); // 0
        p.add_slide(Layout::Blank); // 1
        p.slide_mut(0).unwrap().set_title("A").unwrap();
        p.slide_mut(1).unwrap().set_title("B").unwrap();

        // Duplicate slide 0 → copy at index 1 (content deep-copied).
        assert_eq!(p.duplicate_slide(0).unwrap(), 1);
        assert_eq!(p.slide_count(), 3);
        assert_eq!(p.slide_mut(1).unwrap().text(), "A");

        // Move the copy (1) to the end (2).
        p.move_slide(1, 2).unwrap();
        assert_eq!(p.slide_mut(2).unwrap().text(), "A");

        // Delete first slide.
        p.delete_slide(0).unwrap();
        assert_eq!(p.slide_count(), 2);

        // Slide ids are contiguous and rel-ids match index.
        assert_eq!(p.pres.slide_ids.len(), 2);
        assert_eq!(p.pres.slide_ids[0].r_id, "rId2");
        assert_eq!(p.pres.slide_ids[1].r_id, "rId3");

        // Out-of-range ops error.
        assert!(p.delete_slide(9).is_err());
        assert!(p.duplicate_slide(9).is_err());
        assert!(p.move_slide(0, 9).is_err());
    }

    #[test]
    fn buffer_is_valid_zip_with_parts() {
        let mut p = Presentation::new();
        p.add_slide(Layout::TitleContent);
        let bytes = p.save_to_buffer().unwrap();
        // Re-open via the OPC layer and assert required parts exist.
        let pkg = OpcPackage::from_reader(std::io::Cursor::new(bytes)).unwrap();
        assert_eq!(
            pkg.main_presentation_part().as_deref(),
            Some("/ppt/presentation.xml")
        );
        assert!(pkg.get_part("/ppt/slideMasters/slideMaster1.xml").is_some());
        assert!(pkg.get_part("/ppt/slideLayouts/slideLayout1.xml").is_some());
        assert!(pkg.get_part("/ppt/theme/theme1.xml").is_some());
        assert!(pkg.get_part("/ppt/slides/slide1.xml").is_some());
    }
}

/// Every placeholder a layout or master states a box for, keyed the way a slide refers to it.
///
/// The key is the placeholder's type and, where it has one, its index — "body/1" and "body/2" are
/// two different boxes on a comparison layout and putting both in the same place would draw one over
/// the other.
/// What every slide on one layout shares: where its placeholders go and its theme's colours.
struct SharedLayout {
    boxes: std::sync::Arc<std::collections::HashMap<String, (i64, i64, i64, i64)>>,
    theme_colours: std::sync::Arc<std::collections::HashMap<String, String>>,
}

/// Read a layout's placeholder boxes — the master's first, so anything the layout states of its
/// own wins — and the colours of the theme its master points at.
fn read_layout(pkg: &OpcPackage, layout_path: &str) -> SharedLayout {
    let mut boxes = std::collections::HashMap::new();
    let mut colours = std::collections::HashMap::new();
    let master_path = pkg
        .get_part_rels(layout_path)
        .and_then(|rels| rels.get_by_type(rel_types::SLIDE_MASTER))
        .map(|rel| normalize_part_path(&OpcPackage::resolve_rel_target(layout_path, &rel.target)));
    if let Some(master_path) = &master_path {
        if let Some(bytes) = pkg.get_part(master_path) {
            boxes.extend(placeholder_boxes(bytes));
        }
        if let Some(theme_rel) = pkg
            .get_part_rels(master_path)
            .and_then(|rels| rels.get_by_type(rel_types::THEME))
        {
            let theme_path = normalize_part_path(&OpcPackage::resolve_rel_target(
                master_path,
                &theme_rel.target,
            ));
            if let Some(bytes) = pkg.get_part(&theme_path) {
                colours = theme_colours(bytes);
            }
        }
    }
    if let Some(bytes) = pkg.get_part(layout_path) {
        boxes.extend(placeholder_boxes(bytes));
    }
    SharedLayout {
        boxes: std::sync::Arc::new(boxes),
        theme_colours: std::sync::Arc::new(colours),
    }
}

fn placeholder_boxes(xml: &[u8]) -> std::collections::HashMap<String, (i64, i64, i64, i64)> {
    let mut boxes = std::collections::HashMap::new();
    let Ok(dom) = zavora_slide_oxml::Document::parse(xml) else {
        return boxes;
    };
    let Some(root) = dom.root() else {
        return boxes;
    };

    let mut shapes = Vec::new();
    collect_named(root, b"sp", &mut shapes);
    for shape in shapes {
        let Some(ph) = shape.find_descendant(b"ph") else {
            continue;
        };
        let kind = ph
            .attr(b"type")
            .and_then(|value| std::str::from_utf8(value).ok())
            .unwrap_or("body")
            .to_string();
        let index = ph
            .attr(b"idx")
            .and_then(|value| std::str::from_utf8(value).ok())
            .map(str::to_string);

        let Some(xfrm) = shape.find_descendant(b"xfrm") else {
            continue;
        };
        let number = |value: Option<&[u8]>| -> Option<i64> {
            std::str::from_utf8(value?).ok()?.trim().parse::<i64>().ok()
        };
        let (Some(off), Some(ext)) = (
            xfrm.children_named(b"off").next(),
            xfrm.children_named(b"ext").next(),
        ) else {
            continue;
        };
        let (Some(x), Some(y), Some(w), Some(h)) = (
            number(off.attr(b"x")),
            number(off.attr(b"y")),
            number(ext.attr(b"cx")),
            number(ext.attr(b"cy")),
        ) else {
            continue;
        };

        // Under both keys: a slide may name the placeholder by type, by index, or by both.
        boxes.insert(kind.clone(), (x, y, w, h));
        if let Some(index) = index {
            boxes.insert(format!("{kind}/{index}"), (x, y, w, h));
            boxes.entry(format!("/{index}")).or_insert((x, y, w, h));
        }
    }
    boxes
}

/// Every element under this one with the given name.
fn collect_named<'a>(
    element: &'a zavora_slide_oxml::Element,
    local: &[u8],
    found: &mut Vec<&'a zavora_slide_oxml::Element>,
) {
    for child in element.child_elements() {
        if child.local_name() == local {
            found.push(child);
        }
        collect_named(child, local, found);
    }
}

/// The theme's colour scheme, by the names a slide uses for them.
///
/// A slide says `schemeClr val="accent1"` far more often than it says a hex value, and it also uses
/// the older pair of names — `bg1` and `tx1` mean the first light and dark colours — so both are
/// recorded. A name that cannot be resolved leaves the drawing to fall back rather than guess.
fn theme_colours(xml: &[u8]) -> std::collections::HashMap<String, String> {
    let mut colours = std::collections::HashMap::new();
    let Ok(dom) = zavora_slide_oxml::Document::parse(xml) else {
        return colours;
    };
    let Some(root) = dom.root() else {
        return colours;
    };
    let Some(scheme) = root.find_descendant(b"clrScheme") else {
        return colours;
    };

    for entry in scheme.child_elements() {
        let name = String::from_utf8_lossy(entry.local_name()).to_string();
        // Stated either outright or as one of the window colours; both carry a hex value.
        let hex = entry
            .children_named(b"srgbClr")
            .next()
            .and_then(|colour| colour.attr(b"val"))
            .or_else(|| {
                entry
                    .children_named(b"sysClr")
                    .next()
                    .and_then(|colour| colour.attr(b"lastClr"))
            })
            .and_then(|value| std::str::from_utf8(value).ok())
            .map(str::to_string);
        if let Some(hex) = hex {
            colours.insert(name.clone(), hex.clone());
            // The older names for the same four: background and text, light and dark.
            match name.as_str() {
                "lt1" => {
                    colours.insert("bg1".into(), hex.clone());
                }
                "lt2" => {
                    colours.insert("bg2".into(), hex.clone());
                }
                "dk1" => {
                    colours.insert("tx1".into(), hex.clone());
                }
                "dk2" => {
                    colours.insert("tx2".into(), hex);
                }
                _ => {}
            }
        }
    }
    colours
}
