//! The scene a slide actually describes.
//!
//! This reads the slide's own shape tree: each shape where it sits, with its preset geometry,
//! fill, outline and the text it holds; each picture, cropped and rotated as the file says; each
//! table; each chart, drawn from the values its part caches; and the slide background. Anything it
//! cannot make sense of is left out rather than guessed at, which is the difference between a
//! slide that is missing something and a slide that is wrong.
//!
//! Formatting a shape does not state comes from the default text styles PowerPoint's own masters
//! use (a 44 pt centred title, 32/28/24/20 pt bulleted body levels, 18 pt text boxes), which is
//! what the decks this library creates inherit.

use zavora_slide_layout::{
    Alignment, Color, GradientFill, GradientStop, ImageCrop, Item, ItemSource, Outline, Rect,
    Scene, ShapeFill, TextFrameProps, TextLine, VerticalAnchor,
};
use zavora_slide_oxml::xml::Element;

/// Where a placeholder sits when neither the slide nor its layout says.
fn placeholder_rect(kind: &str, index: Option<u32>, width: i64, height: i64) -> Rect {
    // A sixteenth of the slide, which is the margin PowerPoint's layouts use.
    let margin = width / 16;
    match kind {
        "ctrTitle" => Rect {
            x: margin,
            y: height * 30 / 100,
            w: width - margin * 2,
            h: height * 22 / 100,
        },
        "title" => Rect {
            x: margin,
            y: height * 6 / 100,
            w: width - margin * 2,
            h: height * 18 / 100,
        },
        "subTitle" => Rect {
            x: margin,
            y: height * 55 / 100,
            w: width - margin * 2,
            h: height * 20 / 100,
        },
        "ftr" => Rect {
            x: width / 3,
            y: height * 92 / 100,
            w: width / 3,
            h: height * 6 / 100,
        },
        "sldNum" | "dt" => Rect {
            x: margin,
            y: height * 92 / 100,
            w: width - margin * 2,
            h: height * 6 / 100,
        },
        // A body, and anything else with a place in the layout. Two of them side by side when the
        // deck numbers them, which is how a comparison slide is built.
        _ => match index {
            Some(1) => Rect {
                x: margin,
                y: height * 28 / 100,
                w: (width - margin * 3) / 2,
                h: height * 60 / 100,
            },
            Some(2) => Rect {
                x: margin * 2 + (width - margin * 3) / 2,
                y: height * 28 / 100,
                w: (width - margin * 3) / 2,
                h: height * 60 / 100,
            },
            _ => Rect {
                x: margin,
                y: height * 28 / 100,
                w: width - margin * 2,
                h: height * 62 / 100,
            },
        },
    }
}

fn number<T: std::str::FromStr>(value: Option<&[u8]>) -> Option<T> {
    std::str::from_utf8(value?).ok()?.trim().parse::<T>().ok()
}

/// A shape's own transform: `p:spPr/a:xfrm`, `p:grpSpPr/a:xfrm`, or a frame's `p:xfrm`.
fn own_xfrm(shape: &Element) -> Option<&Element> {
    shape
        .child_elements()
        .find(|c| matches!(c.local_name(), b"spPr" | b"grpSpPr"))
        .and_then(|props| props.children_named(b"xfrm").next())
        .or_else(|| shape.children_named(b"xfrm").next())
}

/// A shape's own geometry, if it states one.
fn stated_rect(shape: &Element) -> Option<Rect> {
    let xfrm = own_xfrm(shape)?;
    let off = xfrm.children_named(b"off").next()?;
    let ext = xfrm.children_named(b"ext").next()?;
    Some(Rect {
        x: number(off.attr(b"x"))?,
        y: number(off.attr(b"y"))?,
        w: number(ext.attr(b"cx"))?,
        h: number(ext.attr(b"cy"))?,
    })
}

/// Clockwise rotation in degrees, as `a:xfrm@rot` states it in 60,000ths.
fn rotation_of(shape: &Element) -> f64 {
    own_xfrm(shape)
        .and_then(|xfrm| number::<f64>(xfrm.attr(b"rot")))
        .map_or(0.0, |rot| rot / 60_000.0)
}

/// What kind of placeholder this shape is, if it is one.
fn placeholder_of(shape: &Element) -> Option<(String, Option<u32>)> {
    let ph = shape
        .child_elements()
        .find(|c| c.local_name().starts_with(b"nv"))?
        .find_descendant(b"ph")?;
    let kind = ph
        .attr(b"type")
        .and_then(|value| std::str::from_utf8(value).ok())
        .unwrap_or("body")
        .to_string();
    Some((kind, number(ph.attr(b"idx"))))
}

/// Darken (`shade`, `lumMod`) or lighten (`tint`, `lumOff`) a colour the way its modifiers say,
/// closely enough to tell a shaded outline from its fill.
fn modified(colour: Color, holder: &Element) -> Color {
    let mut c = colour;
    let scale = |v: u8, f: f64| (v as f64 * f).round().clamp(0.0, 255.0) as u8;
    for m in holder.child_elements() {
        let Some(v) = number::<f64>(m.attr(b"val")).map(|v| v / 100_000.0) else {
            continue;
        };
        match m.local_name() {
            b"shade" | b"lumMod" => {
                c = Color {
                    r: scale(c.r, v),
                    g: scale(c.g, v),
                    b: scale(c.b, v),
                }
            }
            b"tint" => {
                let t = |x: u8| (x as f64 + (255.0 - x as f64) * (1.0 - v)).round() as u8;
                c = Color {
                    r: t(c.r),
                    g: t(c.g),
                    b: t(c.b),
                }
            }
            b"lumOff" => {
                let t = |x: u8| (x as f64 + 255.0 * v).round().clamp(0.0, 255.0) as u8;
                c = Color {
                    r: t(c.r),
                    g: t(c.g),
                    b: t(c.b),
                }
            }
            _ => {}
        }
    }
    c
}

/// The colour an element holding a colour choice states: a hex value, a theme name, or a
/// system colour.
fn colour_in(fill: &Element, theme: &dyn Fn(&str) -> Option<Color>) -> Option<Color> {
    for choice in fill.child_elements() {
        let base = match choice.local_name() {
            b"srgbClr" => choice
                .attr(b"val")
                .and_then(|v| Color::from_hex(std::str::from_utf8(v).ok()?)),
            b"schemeClr" => choice
                .attr(b"val")
                .and_then(|v| std::str::from_utf8(v).ok())
                .and_then(|name| match name {
                    // A placeholder colour stands for the shape's own text colour: dark.
                    "phClr" => theme("tx1"),
                    other => theme(other),
                }),
            b"sysClr" => choice
                .attr(b"lastClr")
                .and_then(|v| Color::from_hex(std::str::from_utf8(v).ok()?)),
            b"prstClr" => match choice.attr(b"val") {
                Some(b"white") => Some(Color::WHITE),
                Some(b"black") => Some(Color::BLACK),
                _ => None,
            },
            _ => None,
        };
        if let Some(base) = base {
            return Some(modified(base, choice));
        }
    }
    None
}

/// The colour a style reference (`a:fillRef`, `a:lnRef`, `a:fontRef`) of the shape's `p:style`
/// names, when its index says the theme style is used.
fn style_colour(
    shape: &Element,
    which: &[u8],
    theme: &dyn Fn(&str) -> Option<Color>,
) -> Option<Color> {
    let reference = shape
        .children_named(b"style")
        .next()?
        .children_named(which)
        .next()?;
    if which != b"fontRef" && number::<u32>(reference.attr(b"idx")).unwrap_or(0) == 0 {
        return None;
    }
    colour_in(reference, theme)
}

/// The shape's fill: from its own `spPr`, or from its style when `spPr` states none.
fn shape_fill(shape: &Element, theme: &dyn Fn(&str) -> Option<Color>) -> ShapeFill {
    if let Some(props) = shape.children_named(b"spPr").next() {
        for fill in props.child_elements() {
            match fill.local_name() {
                b"noFill" => return ShapeFill::None,
                b"solidFill" => {
                    return colour_in(fill, theme).map_or(ShapeFill::None, ShapeFill::Solid);
                }
                b"gradFill" => {
                    let stops: Vec<GradientStop> = fill
                        .find_descendant(b"gsLst")
                        .map(|list| {
                            list.children_named(b"gs")
                                .filter_map(|gs| {
                                    Some(GradientStop {
                                        position: number::<f64>(gs.attr(b"pos"))? / 100_000.0,
                                        color: colour_in(gs, theme)?,
                                    })
                                })
                                .collect()
                        })
                        .unwrap_or_default();
                    if stops.len() >= 2 {
                        let angle_deg = fill
                            .children_named(b"lin")
                            .next()
                            .and_then(|lin| number::<f64>(lin.attr(b"ang")))
                            .map_or(0.0, |a| a / 60_000.0);
                        return ShapeFill::Gradient(GradientFill {
                            stops,
                            angle_deg,
                            is_radial: fill.children_named(b"path").next().is_some(),
                        });
                    }
                    return stops
                        .first()
                        .map_or(ShapeFill::None, |s| ShapeFill::Solid(s.color));
                }
                b"pattFill" => {
                    return fill
                        .children_named(b"fgClr")
                        .next()
                        .and_then(|fg| colour_in(fg, theme))
                        .map_or(ShapeFill::None, ShapeFill::Solid);
                }
                _ => {}
            }
        }
    }
    style_colour(shape, b"fillRef", theme).map_or(ShapeFill::None, ShapeFill::Solid)
}

/// The shape's outline: from its own `a:ln`, or from its style when `a:ln` states no fill.
fn shape_outline(shape: &Element, theme: &dyn Fn(&str) -> Option<Color>) -> Option<Outline> {
    let line = shape
        .children_named(b"spPr")
        .next()
        .and_then(|props| props.children_named(b"ln").next());
    if line.is_some_and(|ln| ln.children_named(b"noFill").next().is_some()) {
        return None;
    }
    // Stated in EMU; a point is 12,700 of them.
    let width_pt = line
        .and_then(|ln| number::<f64>(ln.attr(b"w")))
        .map(|emu| emu / 12_700.0);
    let colour = line
        .and_then(|ln| ln.children_named(b"solidFill").next())
        .and_then(|fill| colour_in(fill, theme))
        .or_else(|| style_colour(shape, b"lnRef", theme))?;
    let dash = line
        .and_then(|ln| ln.children_named(b"prstDash").next())
        .and_then(|d| d.attr(b"val"))
        .and_then(|v| std::str::from_utf8(v).ok())
        .map_or(zavora_slide_layout::DashStyle::Solid, |v| {
            zavora_slide_layout::DashStyle::from_prstml(v)
        });
    Some(Outline {
        color: colour,
        width_pt: width_pt.unwrap_or(1.0).max(0.25),
        dash,
    })
}

/// How a shape's text is set when it states nothing: by what the shape is.
struct TextDefaults {
    /// Size in points by outline level.
    sizes: [f64; 5],
    bullets: bool,
    alignment: Alignment,
    anchor: VerticalAnchor,
    colour: Color,
}

fn text_defaults(
    placeholder: Option<&str>,
    shape: &Element,
    theme: &dyn Fn(&str) -> Option<Color>,
) -> TextDefaults {
    let dark = theme("tx1").unwrap_or(Color::BLACK);
    match placeholder {
        Some("title" | "ctrTitle") => TextDefaults {
            sizes: [44.0; 5],
            bullets: false,
            alignment: Alignment::Center,
            anchor: VerticalAnchor::Middle,
            colour: dark,
        },
        Some("subTitle") => TextDefaults {
            sizes: [32.0, 28.0, 24.0, 20.0, 20.0],
            bullets: false,
            alignment: Alignment::Center,
            anchor: VerticalAnchor::Top,
            colour: dark,
        },
        Some("ftr" | "sldNum" | "dt") => TextDefaults {
            sizes: [12.0; 5],
            bullets: false,
            alignment: Alignment::Center,
            anchor: VerticalAnchor::Middle,
            colour: Color {
                r: 137,
                g: 137,
                b: 137,
            },
        },
        Some(_) => TextDefaults {
            sizes: [32.0, 28.0, 24.0, 20.0, 20.0],
            bullets: true,
            alignment: Alignment::Left,
            anchor: VerticalAnchor::Top,
            colour: dark,
        },
        None => {
            // An autoshape with a style sets its text in the style's font colour (white on the
            // accent fill), centred, as PowerPoint draws a new shape's text.
            let styled = shape.children_named(b"style").next().is_some();
            TextDefaults {
                sizes: [18.0; 5],
                bullets: false,
                alignment: if styled {
                    Alignment::Center
                } else {
                    Alignment::Left
                },
                anchor: if styled {
                    VerticalAnchor::Middle
                } else {
                    VerticalAnchor::Top
                },
                colour: style_colour(shape, b"fontRef", theme).unwrap_or(dark),
            }
        }
    }
}

/// The lines of text in a shape's text body, each with the size, weight, colour, level and
/// alignment it is set in. A paragraph is drawn in its first run's formatting; a line break
/// (`a:br`) starts a new line of the same paragraph.
fn lines_of(
    body: &Element,
    defaults: &TextDefaults,
    theme: &dyn Fn(&str) -> Option<Color>,
) -> Vec<TextLine> {
    body.children_named(b"p")
        .flat_map(|paragraph| {
            let mut segments = vec![String::new()];
            // The first run's properties, which may be absent: a later run's formatting is not
            // the paragraph's.
            let mut first_props: Option<Option<&Element>> = None;
            for child in paragraph.child_elements() {
                match child.local_name() {
                    b"r" | b"fld" => {
                        if first_props.is_none() {
                            first_props = Some(child.children_named(b"rPr").next());
                        }
                        if let Some(segment) = segments.last_mut() {
                            segment.extend(child.children_named(b"t").map(|t| t.text_content()));
                        }
                    }
                    b"br" => segments.push(String::new()),
                    _ => {}
                }
            }
            if segments.iter().all(|s| s.trim().is_empty()) {
                return Vec::new();
            }
            let ppr = paragraph.children_named(b"pPr").next();
            let level = ppr
                .and_then(|p| number::<u8>(p.attr(b"lvl")))
                .unwrap_or(0)
                .min(8);
            let alignment = match ppr.and_then(|p| p.attr(b"algn")) {
                Some(b"ctr") => Alignment::Center,
                Some(b"r") => Alignment::Right,
                Some(b"just" | b"dist") => Alignment::Justify,
                Some(b"l") => Alignment::Left,
                _ => defaults.alignment,
            };
            let has_bullet = match ppr {
                Some(p) if p.children_named(b"buNone").next().is_some() => false,
                Some(p)
                    if p.children_named(b"buChar").next().is_some()
                        || p.children_named(b"buAutoNum").next().is_some() =>
                {
                    true
                }
                _ => defaults.bullets,
            };
            let rpr = first_props.flatten();
            let flag = |name: &[u8]| -> Option<bool> {
                rpr.and_then(|r| r.attr(name))
                    .map(|v| v == b"1" || v == b"true")
            };
            let size_pt = rpr
                .and_then(|r| number::<f64>(r.attr(b"sz")))
                .map(|v| v / 100.0)
                .unwrap_or(defaults.sizes[usize::from(level).min(4)]);
            let colour = rpr
                .and_then(|r| r.children_named(b"solidFill").next())
                .and_then(|fill| colour_in(fill, theme))
                .unwrap_or(defaults.colour);
            let font_family = rpr
                .and_then(|r| r.children_named(b"latin").next())
                .and_then(|l| l.attr(b"typeface"))
                .map(|v| String::from_utf8_lossy(v).into_owned())
                .filter(|f| !f.starts_with('+'))
                .unwrap_or_default();
            let underline = rpr.and_then(|r| r.attr(b"u")).is_some_and(|u| u != b"none");
            // Spacing in hundredths of a point (spcPts) or thousandths of a percent (spcPct).
            let spacing = |name: &[u8], unit: &[u8], scale: f64| {
                ppr.and_then(|p| p.children_named(name).next())
                    .and_then(|s| s.children_named(unit).next())
                    .and_then(|v| number::<f64>(v.attr(b"val")))
                    .map(|v| v / scale)
            };
            let line_spacing = spacing(b"lnSpc", b"spcPct", 100_000.0).unwrap_or(1.0);
            let space_before_pt = spacing(b"spcBef", b"spcPts", 100.0).unwrap_or(0.0);
            let space_after_pt = spacing(b"spcAft", b"spcPts", 100.0).unwrap_or(0.0);
            let bold = flag(b"b").unwrap_or(false);
            let italic = flag(b"i").unwrap_or(false);
            segments
                .into_iter()
                .enumerate()
                .map(|(n, text)| TextLine {
                    text,
                    size_pt,
                    bold,
                    italic,
                    underline,
                    color: colour,
                    level,
                    font_family: font_family.clone(),
                    alignment,
                    line_spacing,
                    space_before_pt: if n == 0 { space_before_pt } else { 0.0 },
                    space_after_pt,
                    has_bullet: has_bullet && n == 0,
                    is_paragraph_start: n == 0,
                })
                .collect()
        })
        .collect()
}

/// The text frame properties an `a:bodyPr` states, over the shape's defaults.
fn frame_props(body: &Element, defaults: &TextDefaults) -> TextFrameProps {
    let body_pr = body.children_named(b"bodyPr").next();
    let anchor = match body_pr.and_then(|b| b.attr(b"anchor")) {
        Some(b"ctr") => VerticalAnchor::Middle,
        Some(b"b") => VerticalAnchor::Bottom,
        Some(b"t") => VerticalAnchor::Top,
        _ => defaults.anchor,
    };
    let font_scale = body_pr
        .and_then(|b| b.children_named(b"normAutofit").next())
        .and_then(|n| number::<f64>(n.attr(b"fontScale")))
        .map_or(1.0, |s| s / 100_000.0);
    TextFrameProps { anchor, font_scale }
}

/// A table's column widths and row heights, in the units the slide states them in.
fn table_grid(table: &Element) -> (Vec<i64>, Vec<i64>) {
    let columns = table
        .find_descendant(b"tblGrid")
        .map(|grid| {
            grid.children_named(b"gridCol")
                .filter_map(|column| number(column.attr(b"w")))
                .collect()
        })
        .unwrap_or_default();
    let rows = table
        .children_named(b"tr")
        .map(|row| number(row.attr(b"h")).unwrap_or(0))
        .collect();
    (columns, rows)
}

/// Draw a table: its cells, the lines between them, and what each one says.
///
/// A table with a table style and `firstRow`/`bandRow` set (as tables created here are) has a
/// filled header row and banded rows; a cell that states its own fill uses that.
fn push_table(
    scene: &mut Scene,
    table: &Element,
    frame: Rect,
    source: Option<ItemSource>,
    theme: &dyn Fn(&str) -> Option<Color>,
) -> bool {
    let (columns, rows) = table_grid(table);
    if columns.is_empty() {
        return false;
    }
    let styled = table.find_descendant(b"tableStyleId").is_some();
    let tbl_pr = table.children_named(b"tblPr").next();
    let first_row = tbl_pr.is_some_and(|p| p.attr(b"firstRow") == Some(b"1"));
    let band_row = tbl_pr.is_some_and(|p| p.attr(b"bandRow") == Some(b"1"));
    let accent = theme("accent1").unwrap_or(Color {
        r: 79,
        g: 129,
        b: 189,
    });
    let band = |odd: bool| {
        let f = if odd { 0.80 } else { 0.90 };
        let t = |x: u8| (x as f64 + (255.0 - x as f64) * f).round() as u8;
        Color {
            r: t(accent.r),
            g: t(accent.g),
            b: t(accent.b),
        }
    };

    // Elitea patch (libs/rust/vendor/README.md): widths, heights and offsets come
    // from the file, so the sums and products saturate. A file that states
    // values near `i64::MAX` panicked here in a build with overflow checks and
    // drew a wrapped geometry in one without.
    let stated: i64 = columns.iter().fold(0, |sum, w| sum.saturating_add(*w));
    let scale = |value: i64| -> i64 {
        if stated > 0 {
            value.saturating_mul(frame.w) / stated
        } else {
            frame.w / columns.len() as i64
        }
    };
    let stated_height: i64 = rows.iter().fold(0, |sum, h| sum.saturating_add(*h));
    let mut y = frame.y;
    for (row_index, row) in table.children_named(b"tr").enumerate() {
        let height = if stated_height > 0 {
            rows.get(row_index)
                .copied()
                .unwrap_or(0)
                .saturating_mul(frame.h)
                / stated_height
        } else {
            frame.h / rows.len().max(1) as i64
        };
        let header = styled && first_row && row_index == 0;
        let mut x = frame.x;
        let mut column_index = 0;
        for cell in row.children_named(b"tc") {
            let span = number::<usize>(cell.attr(b"gridSpan")).unwrap_or(1).max(1);
            let width: i64 = (column_index..column_index + span)
                .map(|c| scale(columns.get(c).copied().unwrap_or(0)))
                .fold(0, i64::saturating_add);
            column_index += span;
            let rect = Rect {
                x,
                y,
                w: width,
                h: height,
            };
            x = x.saturating_add(width);
            // A cell merged into the one before it is drawn by that cell.
            if cell.attr(b"hMerge") == Some(b"1") || cell.attr(b"vMerge") == Some(b"1") {
                continue;
            }
            let own_fill = cell
                .children_named(b"tcPr")
                .next()
                .and_then(|properties| properties.children_named(b"solidFill").next())
                .and_then(|fill| colour_in(fill, theme));
            let fill = own_fill.or(if header {
                Some(accent)
            } else if styled && band_row {
                Some(band(row_index % 2 == 1))
            } else {
                None
            });
            scene.push(
                Item::Rect {
                    rect,
                    fill,
                    outline: Some((
                        if styled {
                            Color::WHITE
                        } else {
                            Color::from_hex("D0CFCB").unwrap_or(Color::BLACK)
                        },
                        0.75,
                    )),
                },
                source,
            );
            if let Some(body) = cell.children_named(b"txBody").next() {
                let defaults = TextDefaults {
                    sizes: [18.0; 5],
                    bullets: false,
                    alignment: Alignment::Left,
                    anchor: VerticalAnchor::Top,
                    colour: if header {
                        Color::WHITE
                    } else {
                        theme("tx1").unwrap_or(Color::BLACK)
                    },
                };
                let mut lines = lines_of(body, &defaults, theme);
                if header {
                    for line in &mut lines {
                        line.bold = true;
                    }
                }
                if !lines.is_empty() {
                    scene.push(
                        Item::Text {
                            rect: Rect {
                                // Inset, because text against a cell's edge reads as text against
                                // the cell beside it.
                                x: rect.x.saturating_add(91_440),
                                y: rect.y.saturating_add(45_720),
                                w: rect.w.saturating_sub(182_880).max(0),
                                h: rect.h.saturating_sub(91_440).max(0),
                            },
                            lines,
                            props: TextFrameProps {
                                anchor: VerticalAnchor::Top,
                                font_scale: 1.0,
                            },
                        },
                        source,
                    );
                }
            }
        }
        y = y.saturating_add(height);
    }
    true
}

/// Every element under this one with the given name, in document order.
fn all_under<'a>(element: &'a Element, local: &[u8], found: &mut Vec<&'a Element>) {
    for child in element.child_elements() {
        if child.local_name() == local {
            found.push(child);
        }
        all_under(child, local, found);
    }
}

/// What a chart part says, as far as drawing and reading need.
pub(crate) struct ChartSummary {
    /// The plot's chart-type element: "barChart", "lineChart", "pieChart", ...
    pub kind: String,
    pub title: Option<String>,
    pub categories: Vec<String>,
    pub series: Vec<(String, Vec<f64>)>,
    /// For a bar chart: horizontal bars (`barDir="bar"`) rather than columns.
    pub horizontal: bool,
    /// "clustered", "stacked", "percentStacked" or "standard".
    pub grouping: String,
    /// Each series' own colour, where it states one.
    pub colours: Vec<Option<Color>>,
    /// The first series' per-point colours (`c:dPt`), where stated: how a pie colours slices.
    pub point_colours: Vec<Option<Color>>,
    /// Scatter charts: each series' x values.
    pub x_values: Vec<Vec<f64>>,
    /// The legend's position, when the chart has a legend.
    pub legend: Option<String>,
}

/// Read a chart part far enough to report its data.
pub(crate) fn chart_summary(xml: &[u8]) -> Option<ChartSummary> {
    chart_summary_with(xml, &|_| None)
}

fn chart_summary_with(xml: &[u8], theme: &dyn Fn(&str) -> Option<Color>) -> Option<ChartSummary> {
    let dom = zavora_slide_oxml::Document::parse(xml).ok()?;
    let chart = dom.root()?.find_descendant(b"chart")?;
    let plot = chart.find_descendant(b"plotArea")?;
    const KINDS: &[&[u8]] = &[
        b"barChart",
        b"bar3DChart",
        b"lineChart",
        b"line3DChart",
        b"pieChart",
        b"pie3DChart",
        b"doughnutChart",
        b"areaChart",
        b"area3DChart",
        b"scatterChart",
        b"radarChart",
        b"bubbleChart",
    ];
    let holder = plot
        .child_elements()
        .find(|c| KINDS.contains(&c.local_name()))?;
    let kind = String::from_utf8_lossy(holder.local_name()).into_owned();
    let xy = matches!(kind.as_str(), "scatterChart" | "bubbleChart");

    let texts = |element: &Element, tag: &[u8]| -> Vec<String> {
        let Some(holder) = element.children_named(tag).next() else {
            return Vec::new();
        };
        let mut points = Vec::new();
        all_under(holder, b"pt", &mut points);
        // A cache states its points by index; a missing point is a gap.
        let count = holder
            .find_descendant(b"ptCount")
            .and_then(|c| number::<usize>(c.attr(b"val")))
            .unwrap_or(points.len());
        let mut out = vec![String::new(); count.max(points.len()).min(10_000)];
        for (at, point) in points.iter().enumerate() {
            let index = number::<usize>(point.attr(b"idx")).unwrap_or(at);
            if let (Some(slot), Some(v)) = (out.get_mut(index), point.children_named(b"v").next()) {
                *slot = v.text_content();
            }
        }
        out
    };
    let fill_of = |element: &Element| -> Option<Color> {
        element
            .children_named(b"spPr")
            .next()
            .and_then(|sp| sp.children_named(b"solidFill").next())
            .and_then(|fill| colour_in(fill, theme))
    };

    let title = chart.children_named(b"title").next().and_then(|t| {
        let mut runs = Vec::new();
        all_under(t, b"t", &mut runs);
        let text: String = runs.iter().map(|r| r.text_content()).collect();
        (!text.is_empty()).then_some(text)
    });

    let mut categories = Vec::new();
    let mut series = Vec::new();
    let mut colours = Vec::new();
    let mut point_colours = Vec::new();
    let mut x_values = Vec::new();
    for ser in holder.children_named(b"ser") {
        let name = ser
            .children_named(b"tx")
            .next()
            .and_then(|tx| {
                let mut values = Vec::new();
                all_under(tx, b"v", &mut values);
                values.first().map(|value| value.text_content())
            })
            .unwrap_or_default();
        let value_tag: &[u8] = if xy { b"yVal" } else { b"val" };
        let values: Vec<f64> = texts(ser, value_tag)
            .iter()
            .map(|v| v.trim().parse::<f64>().unwrap_or(0.0))
            .collect();
        if xy {
            x_values.push(
                texts(ser, b"xVal")
                    .iter()
                    .enumerate()
                    .map(|(i, v)| v.trim().parse::<f64>().unwrap_or(i as f64 + 1.0))
                    .collect(),
            );
        } else if categories.is_empty() {
            categories = texts(ser, b"cat");
        }
        if series.is_empty() {
            for point in ser.children_named(b"dPt") {
                let Some(idx) = point
                    .children_named(b"idx")
                    .next()
                    .and_then(|i| number::<usize>(i.attr(b"val")))
                    .filter(|i| *i < 10_000)
                else {
                    continue;
                };
                if point_colours.len() <= idx {
                    point_colours.resize(idx + 1, None);
                }
                point_colours[idx] = fill_of(point);
            }
        }
        colours.push(fill_of(ser));
        series.push((name, values));
    }
    if series.is_empty() {
        return None;
    }
    let value_of = |tag: &[u8]| -> Option<String> {
        holder
            .children_named(tag)
            .next()
            .and_then(|e| e.attr(b"val"))
            .map(|v| String::from_utf8_lossy(v).into_owned())
    };
    let legend = chart.children_named(b"legend").next().map(|l| {
        l.children_named(b"legendPos")
            .next()
            .and_then(|p| p.attr(b"val"))
            .map_or_else(
                || "r".to_string(),
                |v| String::from_utf8_lossy(v).into_owned(),
            )
    });
    Some(ChartSummary {
        horizontal: value_of(b"barDir").as_deref() == Some("bar"),
        grouping: value_of(b"grouping").unwrap_or_else(|| "clustered".into()),
        kind,
        title,
        categories,
        series,
        colours,
        point_colours,
        x_values,
        legend,
    })
}

fn label(text: &str, rect: Rect, size_pt: f64, colour: Color, alignment: Alignment) -> Item {
    Item::Text {
        rect,
        lines: vec![TextLine {
            text: text.to_string(),
            size_pt,
            color: colour,
            alignment,
            ..TextLine::default()
        }],
        props: TextFrameProps {
            anchor: VerticalAnchor::Middle,
            font_scale: 1.0,
        },
    }
}

/// A rounded, readable axis step for values spanning `span`.
fn nice_step(span: f64) -> f64 {
    if span <= 0.0 || !span.is_finite() {
        return 1.0;
    }
    let raw = span / 5.0;
    let magnitude = 10f64.powf(raw.log10().floor());
    let residual = raw / magnitude;
    let nice = if residual <= 1.0 {
        1.0
    } else if residual <= 2.0 {
        2.0
    } else if residual <= 2.5 {
        2.5
    } else if residual <= 5.0 {
        5.0
    } else {
        10.0
    };
    nice * magnitude
}

fn format_value(v: f64) -> String {
    if v.fract().abs() < 1e-9 {
        format!("{v:.0}")
    } else {
        let s = format!("{v:.2}");
        s.trim_end_matches('0').trim_end_matches('.').to_string()
    }
}

const TEXT_GREY: Color = Color {
    r: 89,
    g: 89,
    b: 89,
};

/// Draw a chart in its frame: title, gridlines and axis labels, bars, lines, areas, pie or
/// doughnut slices or scatter markers, and the legend — from the values the chart part caches.
/// 3-D charts are drawn as their flat equivalent. Returns `false` for a chart kind it does not
/// draw (radar, bubble) or a part it cannot read; the caller then draws a labelled placeholder.
fn push_chart(
    scene: &mut Scene,
    chart: &[u8],
    frame: Rect,
    source: Option<ItemSource>,
    theme: &dyn Fn(&str) -> Option<Color>,
) -> bool {
    let Some(summary) = chart_summary_with(chart, theme) else {
        return false;
    };
    let kind = summary.kind.replace("3D", "");
    if matches!(kind.as_str(), "radarChart" | "bubbleChart") {
        return false;
    }
    let grid = Color {
        r: 217,
        g: 217,
        b: 217,
    };
    const OFFICE: [&str; 6] = ["4F81BD", "C0504D", "9BBB59", "8064A2", "4BACC6", "F79646"];
    let accents: Vec<Color> = (0..6)
        .map(|i| {
            theme(&format!("accent{}", i + 1))
                .or_else(|| Color::from_hex(OFFICE[i]))
                .unwrap_or(Color::BLACK)
        })
        .collect();
    let colour = |at: usize| -> Color {
        summary
            .colours
            .get(at)
            .copied()
            .flatten()
            .unwrap_or(accents[at % accents.len()])
    };
    let point_colour = |at: usize| -> Color {
        summary
            .point_colours
            .get(at)
            .copied()
            .flatten()
            .unwrap_or(accents[at % accents.len()])
    };
    let pie = matches!(kind.as_str(), "pieChart" | "doughnutChart");
    let font = (frame.h as f64 / 12_700.0 / 22.0).clamp(7.0, 14.0);
    let line_h = (font * 12_700.0 * 1.8) as i64;

    let mut area = frame;
    if let Some(title) = &summary.title {
        scene.push(
            label(
                title,
                Rect {
                    x: frame.x,
                    y: frame.y,
                    w: frame.w,
                    h: line_h * 3 / 2,
                },
                font * 1.3,
                TEXT_GREY,
                Alignment::Center,
            ),
            source,
        );
        area.y += line_h * 3 / 2;
        area.h -= line_h * 3 / 2;
    }

    // The legend names the series, or a pie's categories.
    let legend_entries: Vec<(String, Color)> = if pie {
        summary
            .categories
            .iter()
            .enumerate()
            .map(|(i, c)| (c.clone(), point_colour(i)))
            .collect()
    } else {
        summary
            .series
            .iter()
            .enumerate()
            .map(|(i, (name, _))| (name.clone(), colour(i)))
            .collect()
    };
    if summary.legend.is_some() && !legend_entries.is_empty() {
        let n = legend_entries.len() as i64;
        let swatch = line_h / 2;
        let slot = (area.w / n).min(area.w / 2);
        let start = area.x + (area.w - slot * n) / 2;
        let y = area.y + area.h - line_h;
        for (i, (name, c)) in legend_entries.iter().enumerate() {
            let x = start + slot * i as i64;
            scene.push(
                Item::Rect {
                    rect: Rect {
                        x,
                        y: y + (line_h - swatch) / 2,
                        w: swatch,
                        h: swatch,
                    },
                    fill: Some(*c),
                    outline: None,
                },
                source,
            );
            scene.push(
                label(
                    name,
                    Rect {
                        x: x + swatch * 3 / 2,
                        y,
                        w: (slot - swatch * 2).max(swatch),
                        h: line_h,
                    },
                    font,
                    TEXT_GREY,
                    Alignment::Left,
                ),
                source,
            );
        }
        area.h -= line_h * 3 / 2;
    }
    area.x += frame.w / 40;
    area.w -= frame.w / 20;
    if area.w <= 0 || area.h <= 0 {
        return true;
    }

    if pie {
        let values: Vec<f64> = summary.series[0].1.iter().map(|v| v.max(0.0)).collect();
        let total: f64 = values.iter().sum();
        if total <= 0.0 {
            return true;
        }
        let radius = (area.w.min(area.h) / 2) as f64 * 0.92;
        let (cx, cy) = ((area.x + area.w / 2) as f64, (area.y + area.h / 2) as f64);
        let inner = if kind == "doughnutChart" {
            radius * 0.5
        } else {
            0.0
        };
        // PowerPoint starts at twelve o'clock and goes clockwise.
        let mut start = -std::f64::consts::FRAC_PI_2;
        for (i, value) in values.iter().enumerate() {
            let sweep = value / total * std::f64::consts::TAU;
            let steps = ((sweep / std::f64::consts::TAU) * 96.0).ceil().max(2.0) as usize;
            let arc = |r: f64, a: f64| ((cx + r * a.cos()) as i64, (cy + r * a.sin()) as i64);
            let mut points: Vec<(i64, i64)> = (0..=steps)
                .map(|s| arc(radius, start + sweep * s as f64 / steps as f64))
                .collect();
            if inner > 0.0 {
                points.extend(
                    (0..=steps)
                        .rev()
                        .map(|s| arc(inner, start + sweep * s as f64 / steps as f64)),
                );
            } else {
                points.push((cx as i64, cy as i64));
            }
            scene.push(
                Item::Path {
                    points,
                    closed: true,
                    fill: Some(point_colour(i)),
                    outline: Some((Color::WHITE, 1.0)),
                },
                source,
            );
            start += sweep;
        }
        return true;
    }

    let scatter = kind == "scatterChart";
    let stacked = matches!(summary.grouping.as_str(), "stacked" | "percentStacked");
    let percent = summary.grouping == "percentStacked";
    let points = summary
        .series
        .iter()
        .map(|(_, v)| v.len())
        .max()
        .unwrap_or(0)
        .max(summary.categories.len());
    if points == 0 {
        return true;
    }
    // Per point: the sum of the negative and of the positive values, which a stack reaches.
    let column_totals: Vec<(f64, f64)> = (0..points)
        .map(|p| {
            summary
                .series
                .iter()
                .fold((0.0, 0.0), |(neg, pos), (_, v)| {
                    let x = v.get(p).copied().unwrap_or(0.0);
                    if x < 0.0 {
                        (neg + x, pos)
                    } else {
                        (neg, pos + x)
                    }
                })
        })
        .collect();
    let (mut lo, mut hi) = if percent {
        (0.0, 1.0)
    } else if stacked {
        column_totals
            .iter()
            .fold((0.0_f64, 0.0_f64), |(l, h), (n, p)| (l.min(*n), h.max(*p)))
    } else {
        summary
            .series
            .iter()
            .flat_map(|(_, v)| v.iter())
            .fold((0.0_f64, 0.0_f64), |(l, h), x| (l.min(*x), h.max(*x)))
    };
    if hi <= lo {
        hi = lo + 1.0;
    }
    let step = nice_step(hi - lo);
    hi = (hi / step).ceil() * step;
    lo = (lo / step).floor() * step;

    // Room for value labels along the value axis and category labels along the other.
    let value_label_w = (font * 12_700.0 * 4.0) as i64;
    let horizontal = summary.horizontal && kind == "barChart";
    let side_label_w = if horizontal {
        (font * 12_700.0 * 7.0) as i64
    } else {
        value_label_w
    };
    let plot = Rect {
        x: area.x + side_label_w,
        y: area.y + line_h / 2,
        w: (area.w - side_label_w - line_h / 2).max(1),
        h: (area.h - line_h * 3 / 2).max(1),
    };
    // Where a value falls along the value axis.
    let value_pos = |v: f64| -> i64 {
        let t = ((v - lo) / (hi - lo)).clamp(0.0, 1.0);
        if horizontal {
            plot.x + (t * plot.w as f64) as i64
        } else {
            plot.y + plot.h - (t * plot.h as f64) as i64
        }
    };

    // Gridlines and value labels.
    let ticks = ((hi - lo) / step).round() as usize;
    for i in 0..=ticks.min(50) {
        let tick = lo + step * i as f64;
        let at = value_pos(tick);
        let (from, to) = if horizontal {
            ((at, plot.y), (at, plot.y + plot.h))
        } else {
            ((plot.x, at), (plot.x + plot.w, at))
        };
        scene.push(
            Item::Path {
                points: vec![from, to],
                closed: false,
                fill: None,
                outline: Some((grid, 0.75)),
            },
            source,
        );
        let shown = if percent {
            format!("{:.0}%", tick * 100.0)
        } else {
            format_value(tick)
        };
        let (rect, align) = if horizontal {
            (
                Rect {
                    x: at - value_label_w / 2,
                    y: plot.y + plot.h,
                    w: value_label_w,
                    h: line_h,
                },
                Alignment::Center,
            )
        } else {
            (
                Rect {
                    x: area.x,
                    y: at - line_h / 2,
                    w: side_label_w - line_h / 4,
                    h: line_h,
                },
                Alignment::Right,
            )
        };
        scene.push(label(&shown, rect, font, TEXT_GREY, align), source);
    }

    if scatter {
        let xs: Vec<f64> = summary.x_values.iter().flatten().copied().collect();
        let (x_lo, x_hi) = xs
            .iter()
            .fold((f64::MAX, f64::MIN), |(l, h), x| (l.min(*x), h.max(*x)));
        let span = if x_hi > x_lo { x_hi - x_lo } else { 1.0 };
        let marker = (line_h / 3).max(12_700);
        for (s, (_, values)) in summary.series.iter().enumerate() {
            let x_of = summary.x_values.get(s);
            for (i, v) in values.iter().enumerate() {
                let x = x_of.and_then(|xv| xv.get(i)).copied().unwrap_or(i as f64);
                let px = plot.x + (((x - x_lo) / span) * plot.w as f64) as i64;
                let py = value_pos(*v);
                scene.push(
                    Item::Rect {
                        rect: Rect {
                            x: px - marker / 2,
                            y: py - marker / 2,
                            w: marker,
                            h: marker,
                        },
                        fill: Some(colour(s)),
                        outline: None,
                    },
                    source,
                );
            }
        }
        return true;
    }

    // Category slots along the category axis, and their labels.
    let slot_len = if horizontal { plot.h } else { plot.w } / points as i64;
    for (p, category) in summary.categories.iter().enumerate().take(points) {
        let (rect, align) = if horizontal {
            (
                Rect {
                    x: area.x,
                    // PowerPoint puts a bar chart's first category at the bottom.
                    y: plot.y + plot.h - slot_len * (p as i64 + 1),
                    w: side_label_w - line_h / 4,
                    h: slot_len,
                },
                Alignment::Right,
            )
        } else {
            (
                Rect {
                    x: plot.x + slot_len * p as i64,
                    y: plot.y + plot.h,
                    w: slot_len,
                    h: line_h,
                },
                Alignment::Center,
            )
        };
        scene.push(label(category, rect, font, TEXT_GREY, align), source);
    }

    let zero = value_pos(0.0_f64.clamp(lo, hi));
    match kind.as_str() {
        "barChart" => {
            let series_count = summary.series.len().max(1) as i64;
            let gap = slot_len / 5;
            let mut running: Vec<(f64, f64)> = vec![(0.0, 0.0); points];
            for (s, (_, values)) in summary.series.iter().enumerate() {
                for (p, raw) in values.iter().enumerate().take(points) {
                    let v = if percent {
                        let total = column_totals[p].1 - column_totals[p].0;
                        if total == 0.0 { 0.0 } else { raw / total }
                    } else {
                        *raw
                    };
                    let (base, top) = if stacked {
                        let slot = &mut running[p];
                        let base = if v < 0.0 { slot.0 } else { slot.1 };
                        if v < 0.0 {
                            slot.0 += v;
                        } else {
                            slot.1 += v;
                        }
                        (base, base + v)
                    } else {
                        (0.0, v)
                    };
                    let (a, b) = (value_pos(base), value_pos(top));
                    let (from, len) = (a.min(b), (a - b).abs().max(1));
                    let (offset, thickness) = if stacked {
                        (gap, slot_len - gap * 2)
                    } else {
                        let each = (slot_len - gap * 2) / series_count;
                        (gap + each * s as i64, each)
                    };
                    let rect = if horizontal {
                        Rect {
                            x: from,
                            y: plot.y + plot.h - slot_len * (p as i64 + 1) + offset,
                            w: len,
                            h: thickness.max(1),
                        }
                    } else {
                        Rect {
                            x: plot.x + slot_len * p as i64 + offset,
                            y: from,
                            w: thickness.max(1),
                            h: len,
                        }
                    };
                    scene.push(
                        Item::Rect {
                            rect,
                            fill: Some(colour(s)),
                            outline: None,
                        },
                        source,
                    );
                }
            }
        }
        "lineChart" | "areaChart" => {
            let mut running = vec![0.0; points];
            for (s, (_, values)) in summary.series.iter().enumerate() {
                let line: Vec<(i64, i64)> = values
                    .iter()
                    .enumerate()
                    .take(points)
                    .map(|(p, v)| {
                        let v = if stacked {
                            running[p] += v;
                            running[p]
                        } else {
                            *v
                        };
                        (plot.x + slot_len * p as i64 + slot_len / 2, value_pos(v))
                    })
                    .collect();
                if kind == "areaChart" {
                    let mut polygon = line.clone();
                    if let (Some(first), Some(last)) = (line.first(), line.last()) {
                        polygon.push((last.0, zero));
                        polygon.push((first.0, zero));
                    }
                    scene.push(
                        Item::Path {
                            points: polygon,
                            closed: true,
                            fill: Some(colour(s)),
                            outline: None,
                        },
                        source,
                    );
                } else {
                    scene.push(
                        Item::Path {
                            points: line.clone(),
                            closed: false,
                            fill: None,
                            outline: Some((colour(s), 2.25)),
                        },
                        source,
                    );
                    let marker = (line_h / 4).max(12_700);
                    for (x, y) in line {
                        scene.push(
                            Item::Rect {
                                rect: Rect {
                                    x: x - marker / 2,
                                    y: y - marker / 2,
                                    w: marker,
                                    h: marker,
                                },
                                fill: Some(colour(s)),
                                outline: None,
                            },
                            source,
                        );
                    }
                }
            }
        }
        _ => {}
    }
    // The value axis' zero line, drawn over the bars.
    let (from, to) = if horizontal {
        ((zero, plot.y), (zero, plot.y + plot.h))
    } else {
        ((plot.x, zero), (plot.x + plot.w, zero))
    };
    scene.push(
        Item::Path {
            points: vec![from, to],
            closed: false,
            fill: None,
            outline: Some((
                Color {
                    r: 166,
                    g: 166,
                    b: 166,
                },
                0.75,
            )),
        },
        source,
    );
    true
}

/// A chart the scene cannot draw is drawn as a labelled box, so a render never shows a blank
/// where the file has a chart.
fn push_chart_placeholder(scene: &mut Scene, rect: Rect, source: Option<ItemSource>) {
    scene.push(
        Item::Rect {
            rect,
            fill: Some(Color {
                r: 242,
                g: 242,
                b: 242,
            }),
            outline: Some((
                Color {
                    r: 191,
                    g: 191,
                    b: 191,
                },
                1.0,
            )),
        },
        source,
    );
    scene.push(
        label(
            "Chart not drawn in this preview (unsupported chart type)",
            rect,
            12.0,
            TEXT_GREY,
            Alignment::Center,
        ),
        source,
    );
}

/// The slide's own background (`p:cSld/p:bg`): a colour, or a picture by relationship id.
fn push_background(
    scene: &mut Scene,
    dom: &zavora_slide_oxml::SlideDom,
    images: &dyn Fn(&str) -> Option<Vec<u8>>,
    theme: &dyn Fn(&str) -> Option<Color>,
) {
    let Some(bg) = dom
        .root()
        .and_then(|root| root.children_named(b"cSld").next())
        .and_then(|c| c.children_named(b"bg").next())
    else {
        return;
    };
    if let Some(props) = bg.children_named(b"bgPr").next() {
        if let Some(fill) = props.children_named(b"solidFill").next() {
            scene.background = colour_in(fill, theme);
        } else if let Some(blip) = props.find_descendant(b"blip")
            && let Some(embed) = blip
                .attr(b"r:embed")
                .and_then(|v| std::str::from_utf8(v).ok())
            && let Some(data) = images(embed)
        {
            scene.rich_background = Some(zavora_slide_layout::Background::Picture(data));
        } else if let Some(grad) = props.children_named(b"gradFill").next()
            && let Some(first) = grad.find_descendant(b"gs")
        {
            scene.background = colour_in(first, theme);
        }
    } else if let Some(reference) = bg.children_named(b"bgRef").next() {
        scene.background = colour_in(reference, theme);
    }
}

/// What a preview of the slide leaves out, one line per shape, naming its shape index: groups,
/// graphic frames that are neither tables nor charts (SmartArt, embedded objects), charts of a
/// kind the preview does not draw, and pictures whose image data is missing. Empty when the
/// preview draws everything.
pub(crate) fn preview_gaps(
    dom: &zavora_slide_oxml::SlideDom,
    images: &dyn Fn(&str) -> Option<Vec<u8>>,
) -> Vec<String> {
    let mut gaps = Vec::new();
    for (index, shape) in dom.drawables().enumerate() {
        match shape.local_name() {
            b"grpSp" => gaps.push(format!("shape {index}: a group (its shapes are not drawn)")),
            b"graphicFrame" if shape.find_descendant(b"tbl").is_some() => {}
            b"graphicFrame" => {
                let chart = shape
                    .find_descendant(b"chart")
                    .and_then(|c| c.attr(b"r:id"))
                    .and_then(|v| std::str::from_utf8(v).ok());
                match chart {
                    Some(id) => {
                        let kind = images(id)
                            .as_deref()
                            .and_then(chart_summary)
                            .map(|summary| summary.kind);
                        match kind.as_deref() {
                            Some("radarChart" | "bubbleChart") | None => gaps.push(format!(
                                "shape {index}: a {} chart (drawn as a labelled box)",
                                kind.as_deref().unwrap_or("unreadable")
                            )),
                            Some(_) => {}
                        }
                    }
                    None => gaps.push(format!(
                        "shape {index}: an embedded object or SmartArt (not drawn)"
                    )),
                }
            }
            b"pic" => {
                let embed = shape
                    .find_descendant(b"blip")
                    .and_then(|b| b.attr(b"r:embed"))
                    .and_then(|v| std::str::from_utf8(v).ok());
                if embed.and_then(images).is_none() {
                    gaps.push(format!(
                        "shape {index}: a picture whose image is linked or missing (not drawn)"
                    ));
                }
            }
            _ => {}
        }
    }
    gaps
}

/// Build the scene a slide describes, from its own shape tree.
pub fn scene_from_dom(
    dom: &zavora_slide_oxml::SlideDom,
    width: i64,
    height: i64,
    images: &dyn Fn(&str) -> Option<Vec<u8>>,
    layout_box: &dyn Fn(&str, Option<u32>) -> Option<Rect>,
    theme: &dyn Fn(&str) -> Option<Color>,
) -> Scene {
    let mut scene = Scene::new(width, height);
    push_background(&mut scene, dom, images, theme);

    // Everything on the slide, in drawing order — pictures and tables included.
    for (index, shape) in dom.drawables().enumerate() {
        let source = Some(ItemSource::Shape(index));
        // A shape the file hides is not drawn.
        if shape
            .find_descendant(b"cNvPr")
            .is_some_and(|c| c.attr(b"hidden") == Some(b"1"))
        {
            continue;
        }

        // What the slide says, then what the layout says, and only then a guess.
        let placeholder = placeholder_of(shape);
        let rect = stated_rect(shape).or_else(|| {
            placeholder.as_ref().map(|(kind, idx)| {
                layout_box(kind, *idx)
                    .unwrap_or_else(|| placeholder_rect(kind, *idx, width, height))
            })
        });
        let Some(rect) = rect else { continue };
        let rotation_deg = rotation_of(shape);

        match shape.local_name() {
            b"cxnSp" => {
                let preset = shape
                    .find_descendant(b"prstGeom")
                    .and_then(|geometry| geometry.attr(b"prst"))
                    .and_then(|value| std::str::from_utf8(value).ok())
                    .unwrap_or("line")
                    .to_string();
                // A connector that states no line is still drawn, in the dark grey a connector
                // is drawn in when nothing says otherwise.
                let outline = shape_outline(shape, theme).unwrap_or(Outline {
                    color: Color::from_hex("595959").unwrap_or(Color::BLACK),
                    width_pt: 1.0,
                    dash: zavora_slide_layout::DashStyle::Solid,
                });
                scene.push(
                    Item::Shape {
                        rect,
                        preset: Some(preset),
                        fill: ShapeFill::None,
                        outline: Some(outline),
                        rotation_deg,
                    },
                    source,
                );
            }
            b"graphicFrame" => {
                if let Some(table) = shape.find_descendant(b"tbl") {
                    push_table(&mut scene, table, rect, source, theme);
                } else if let Some(reference) = shape
                    .find_descendant(b"chart")
                    .and_then(|chart| chart.attr(b"r:id").or_else(|| chart.attr(b"id")))
                    .and_then(|value| std::str::from_utf8(value).ok())
                {
                    let drawn = images(reference)
                        .is_some_and(|part| push_chart(&mut scene, &part, rect, source, theme));
                    if !drawn {
                        push_chart_placeholder(&mut scene, rect, source);
                    }
                }
            }
            b"pic" => {
                let blip_fill = shape.children_named(b"blipFill").next();
                let embed = blip_fill
                    .and_then(|b| b.find_descendant(b"blip"))
                    .and_then(|blip| blip.attr(b"r:embed").or_else(|| blip.attr(b"embed")))
                    .and_then(|value| std::str::from_utf8(value).ok().map(str::to_string));
                let crop = blip_fill
                    .and_then(|b| b.children_named(b"srcRect").next())
                    .map(|src| {
                        let side =
                            |n: &[u8]| number::<f64>(src.attr(n)).map_or(0.0, |v| v / 100_000.0);
                        ImageCrop {
                            left: side(b"l"),
                            top: side(b"t"),
                            right: side(b"r"),
                            bottom: side(b"b"),
                        }
                    })
                    .filter(|c| c.is_cropped() && c.left + c.right < 1.0 && c.top + c.bottom < 1.0);
                if let Some(embed) = embed
                    && let Some(data) = images(&embed)
                {
                    scene.push(
                        Item::Image {
                            rect,
                            data,
                            crop,
                            rotation_deg,
                        },
                        Some(ItemSource::Image(index)),
                    );
                }
            }
            b"grpSp" => {
                // A group's children state positions in the group's own child space; drawing
                // them needs that mapping, which this does not do. Nothing is invented for it.
            }
            _ => {
                let props = shape.children_named(b"spPr").next();
                let preset = props
                    .and_then(|props| props.children_named(b"prstGeom").next())
                    .and_then(|geometry| geometry.attr(b"prst"))
                    .and_then(|value| std::str::from_utf8(value).ok())
                    .map(str::to_string);
                let custom =
                    props.is_some_and(|props| props.children_named(b"custGeom").next().is_some());
                let fill = shape_fill(shape, theme);
                let outline = shape_outline(shape, theme);
                if !matches!(fill, ShapeFill::None) || outline.is_some() {
                    scene.push(
                        Item::Shape {
                            rect,
                            preset: if custom { None } else { preset },
                            fill,
                            outline,
                            rotation_deg,
                        },
                        source,
                    );
                }
                if let Some(body) = shape.children_named(b"txBody").next() {
                    let defaults =
                        text_defaults(placeholder.as_ref().map(|(k, _)| k.as_str()), shape, theme);
                    let lines = lines_of(body, &defaults, theme);
                    if !lines.is_empty() {
                        // Text sits inside the frame's default insets (0.1" by 0.05").
                        let inset = Rect {
                            x: rect.x + 91_440,
                            y: rect.y + 45_720,
                            w: (rect.w - 182_880).max(0),
                            h: (rect.h - 91_440).max(0),
                        };
                        scene.push(
                            Item::Text {
                                rect: inset,
                                lines,
                                props: frame_props(body, &defaults),
                            },
                            source,
                        );
                    }
                }
            }
        }
    }

    scene
}
