//! A published wiki page as heading sections, the unit the grounded ask
//! searches and cites (issue #3991).
//!
//! A page is split at its H1–H3 headings; an H4–H6 stays inside its parent
//! section. The text before the first such heading is the page's intro (an
//! empty slug). Fenced code never splits: a `# comment` in a code block is
//! code, as the web document model reads it.
//!
//! # Slugs are the web reader's
//!
//! A citation `<wiki_page: page_key#slug>` must open the heading the reader
//! anchors, so the slug is the web document model's
//! (`apps/elitea-web/src/entities/wiki/lib/headingSlug.ts` over the label
//! `cleanHeading` in `wikiCitations.ts` leaves):
//!
//! * the label: citation markers, line ranges, links, backticks and bold
//!   markers removed, a dangling `in` / `from` before a removed trailing
//!   marker dropped, trailing `:`/dashes trimmed;
//! * the slug: NFKC, lower case, every character that is not a letter, a
//!   digit, whitespace, `_` or `-` removed, runs of whitespace, `_` and `-`
//!   joined into one `-`, `-` trimmed, `section` when nothing is left;
//! * one counter per page over EVERY heading (H4–H6 included): the second
//!   `usage` is `usage-2`, and a taken suffix moves on to the next number.
//!
//! `conformance/provider/fixtures/deepwiki/sections/heading_slugs.json` holds
//! cases both implementations are tested against.
//!
//! Headings are read as `marked` reads them for the common forms: ATX
//! headings (up to three spaces of indent, a space after the `#`s, a closing
//! `#` sequence removed) and setext headings under a paragraph (`===` level
//! 1, `---` level 2); four spaces of indent is code, and a list item, quote
//! or table row is not a paragraph a setext underline can turn into a
//! heading.

use regex::Regex;
use serde_json::{Map, Value};
use std::collections::HashSet;
use std::sync::LazyLock;
use unicode_normalization::UnicodeNormalization as _;

/// The deepest heading level that opens a section.
pub const MAX_SECTION_LEVEL: u8 = 3;
/// The text of a section that is embedded, at most (characters).
pub const EMBED_CHARS: usize = 8_000;

/// One section of one page.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct WikiSection {
    /// The page's object key as the manifest lists it.
    pub page_key: String,
    /// The page's title: its first H1, else its first heading, else the
    /// file name.
    pub page_title: String,
    /// The section's position in the page, from 0.
    pub ordinal: i32,
    /// The heading's anchor; empty for the intro.
    pub slug: String,
    /// The heading's label; empty for the intro.
    pub heading: String,
    /// The labels of the enclosing H1–H3 headings and this one.
    pub heading_path: Vec<String>,
    /// 1–3; 0 for the intro.
    pub level: i16,
    /// The section's markdown, its heading line included.
    pub markdown: String,
}

/// The id of a section, and the body of its citation marker:
/// `page_key#slug`, or the page key alone for the intro.
#[must_use]
pub fn section_id(page_key: &str, slug: &str) -> String {
    if slug.is_empty() {
        page_key.to_owned()
    } else {
        format!("{page_key}#{slug}")
    }
}

/// The citation marker of a section: `<wiki_page: page_key#slug>`.
#[must_use]
pub fn marker(page_key: &str, slug: &str) -> String {
    format!("<wiki_page: {}>", section_id(page_key, slug))
}

impl WikiSection {
    /// See [`section_id`].
    #[must_use]
    pub fn id(&self) -> String {
        section_id(&self.page_key, &self.slug)
    }

    /// The section's text without its heading line(s).
    #[must_use]
    pub fn body(&self) -> &str {
        body_of(&self.markdown, self.level)
    }

    /// What is embedded: the page title, the heading path and the body,
    /// cut to [`EMBED_CHARS`].
    #[must_use]
    pub fn embedding_text(&self) -> String {
        let mut text = self.page_title.clone();
        for heading in &self.heading_path {
            text.push_str(" > ");
            text.push_str(heading);
        }
        text.push_str("\n\n");
        text.push_str(self.body().trim());
        text.chars().take(EMBED_CHARS).collect()
    }
}

/// `markdown` without its heading: the first line for an ATX heading, up to
/// the setext underline for a setext one, nothing for the intro.
#[must_use]
pub fn body_of(markdown: &str, level: i16) -> &str {
    if level == 0 {
        return markdown;
    }
    let mut rest = markdown;
    while let Some((line, tail)) = rest.split_once('\n') {
        rest = tail;
        if ATX.is_match(line) || SETEXT.is_match(line) {
            return rest;
        }
    }
    ""
}

static ATX: LazyLock<Regex> = LazyLock::new(|| re(r"^ {0,3}(#{1,6})(?:[ \t]+(.*?))?[ \t]*$"));
static SETEXT: LazyLock<Regex> = LazyLock::new(|| re(r"^ {0,3}(=+|-+)[ \t]*$"));
static FENCE_OPEN: LazyLock<Regex> = LazyLock::new(|| re(r"^ {0,3}(`{3,}|~{3,})(.*)$"));
/// A line a paragraph cannot hold: a list item, a quote, a table row.
static NOT_PARAGRAPH: LazyLock<Regex> =
    LazyLock::new(|| re(r"^ {0,3}(?:[-*+][ \t]|[-*+]$|\d{1,9}[.)](?:[ \t]|$)|>|\|)"));

const RANGE: &str = r"L(\d+)(?:\s*-\s*L?(\d+))?";
static SYMBOL_IN_SOURCE: LazyLock<Regex> = LazyLock::new(|| {
    re(&format!(
        r"`([^`\n]+)`\s*\(\s*{RANGE}\s*\)\s*in\s*`?<(code|document)_source:\s*([^>\n]+?)\s*>`?"
    ))
});
static SOURCE_MARKER: LazyLock<Regex> =
    LazyLock::new(|| re(r"`?<(code|document)_source:\s*([^>\n]+?)\s*>`?"));
static WIKI_PAGE_MARKER: LazyLock<Regex> =
    LazyLock::new(|| re(r"`?<wiki_page:\s*([^>#\s][^>#\n]*?)(?:#([^>\s]+))?\s*>`?"));
static SYMBOL_WITH_RANGE: LazyLock<Regex> =
    LazyLock::new(|| re(&format!(r"`([^`\n]+)`\s*\(\s*{RANGE}\s*\)")));
static BARE_RANGE: LazyLock<Regex> = LazyLock::new(|| re(&format!(r"\(\s*{RANGE}\s*\)")));
static LINK: LazyLock<Regex> = LazyLock::new(|| re(r"\[([^\]]*)\]\([^)]*\)"));
static BOLD: LazyLock<Regex> = LazyLock::new(|| re(r"\*\*|__"));
static SPACES: LazyLock<Regex> = LazyLock::new(|| re(r"\s+"));
static DANGLING: LazyLock<Regex> = LazyLock::new(|| re(r"(?i)\s+(?:in|from)\s*$"));
static TRAILING: LazyLock<Regex> = LazyLock::new(|| re(r"[\s:\u{2013}\u{2014}-]+$"));
static NOT_SLUG: LazyLock<Regex> = LazyLock::new(|| re(r"[^\p{L}\p{N}\s_-]"));
static SLUG_GAPS: LazyLock<Regex> = LazyLock::new(|| re(r"[\s_-]+"));

/// The patterns are constants of this module (the unit tests compile each).
fn re(pattern: &str) -> Regex {
    Regex::new(pattern).unwrap_or_else(|error| unreachable!("constant pattern: {error}"))
}

/// A heading's text as the reader's table of contents shows it
/// (`cleanHeading`).
#[must_use]
pub fn clean_heading(text: &str) -> String {
    // The marker forms, most specific first; a later form never claims
    // text an earlier one did. `keep` is what stays of the match: the
    // symbol of the two symbol forms.
    let forms: [(&Regex, Option<usize>); 5] = [
        (&SYMBOL_IN_SOURCE, Some(1)),
        (&SOURCE_MARKER, None),
        (&WIKI_PAGE_MARKER, None),
        (&SYMBOL_WITH_RANGE, Some(1)),
        (&BARE_RANGE, None),
    ];
    let mut found: Vec<(usize, usize, String)> = Vec::new();
    for (pattern, keep) in forms {
        for captures in pattern.captures_iter(text) {
            let Some(whole) = captures.get(0) else {
                continue;
            };
            let (start, end) = (whole.start(), whole.end());
            if found.iter().any(|(s, e, _)| start < *e && end > *s) {
                continue;
            }
            let kept = keep
                .and_then(|group| captures.get(group))
                .map(|m| m.as_str().trim().to_owned())
                .unwrap_or_default();
            found.push((start, end, kept));
        }
    }
    found.sort_by_key(|(start, _, _)| *start);
    let mut label = String::new();
    let mut cursor = 0;
    for (start, end, kept) in &found {
        label.push_str(&text[cursor..*start]);
        label.push_str(kept);
        cursor = *end;
    }
    label.push_str(&text[cursor..]);
    let label = LINK.replace_all(&label, "$1");
    let label = label.replace('`', "");
    let label = BOLD.replace_all(&label, "");
    let mut label = SPACES.replace_all(&label, " ").into_owned();
    if let Some((_, end, _)) = found.last()
        && text[*end..].trim().is_empty()
    {
        label = DANGLING.replace(&label, "").into_owned();
    }
    TRAILING.replace(&label, "").trim().to_owned()
}

/// A label as an anchor (`slugify`).
#[must_use]
pub fn slugify(label: &str) -> String {
    let folded: String = label.nfkc().collect::<String>().to_lowercase();
    let kept = NOT_SLUG.replace_all(&folded, "");
    let joined = SLUG_GAPS.replace_all(kept.trim(), "-");
    let slug = joined.trim_matches('-');
    if slug.is_empty() {
        "section".to_owned()
    } else {
        slug.to_owned()
    }
}

/// One page's slugger (`createSlugger`).
#[derive(Debug, Default)]
pub struct Slugger {
    used: HashSet<String>,
}

impl Slugger {
    /// The next heading's slug.
    pub fn slug(&mut self, label: &str) -> String {
        let base = slugify(label);
        let mut slug = base.clone();
        let mut n = 2;
        while self.used.contains(&slug) {
            slug = format!("{base}-{n}");
            n += 1;
        }
        self.used.insert(slug.clone());
        slug
    }
}

/// One heading of a page, in reading order.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Heading {
    pub level: u8,
    pub label: String,
    pub slug: String,
    /// The index of the heading's first line.
    pub line: usize,
    /// The number of lines the heading takes (a setext heading: its
    /// paragraph and the underline).
    pub lines: usize,
}

/// The ATX heading of a line: its level and text (`marked`'s closing-`#`
/// rule).
fn atx(line: &str) -> Option<(u8, String)> {
    let captures = ATX.captures(line)?;
    let level = u8::try_from(captures.get(1)?.as_str().len()).ok()?;
    let text = captures.get(2).map_or("", |m| m.as_str()).trim();
    let text = if text.ends_with('#') {
        let trimmed = text.trim_end_matches('#');
        if trimmed.is_empty() || trimmed.ends_with(' ') || trimmed.ends_with('\t') {
            trimmed.trim()
        } else {
            text
        }
    } else {
        text
    };
    Some((level, text.to_owned()))
}

/// Every heading of a page outside fenced code, slugged with one counter.
#[must_use]
pub fn headings(markdown: &str) -> Vec<Heading> {
    let lines: Vec<&str> = markdown.split('\n').collect();
    let mut slugger = Slugger::default();
    let mut out = Vec::new();
    // The open fence: its character and length.
    let mut fence: Option<(char, usize)> = None;
    // The first line of the paragraph a setext underline would turn into a
    // heading.
    let mut paragraph: Option<usize> = None;
    for (index, raw) in lines.iter().enumerate() {
        let line = raw.trim_end_matches('\r');
        if let Some((mark, length)) = fence {
            let close = line.trim_start_matches(' ');
            let indent = line.len() - close.len();
            let run = close.chars().take_while(|c| *c == mark).count();
            if indent <= 3 && run >= length && close[run * mark.len_utf8()..].trim().is_empty() {
                fence = None;
            }
            continue;
        }
        if let Some(captures) = FENCE_OPEN.captures(line) {
            let opener = captures.get(1).map_or("", |m| m.as_str());
            let info = captures.get(2).map_or("", |m| m.as_str());
            let mark = opener.chars().next().unwrap_or('`');
            if !(mark == '`' && info.contains('`')) {
                fence = Some((mark, opener.chars().count()));
                paragraph = None;
                continue;
            }
        }
        if line.trim().is_empty() {
            paragraph = None;
            continue;
        }
        if let Some((level, text)) = atx(line) {
            let label = clean_heading(&text);
            let slug = slugger.slug(&label);
            out.push(Heading {
                level,
                label,
                slug,
                line: index,
                lines: 1,
            });
            paragraph = None;
            continue;
        }
        if let (Some(start), Some(captures)) = (paragraph, SETEXT.captures(line)) {
            let level = if captures.get(1).is_some_and(|m| m.as_str().starts_with('=')) {
                1
            } else {
                2
            };
            let text = lines[start..index]
                .iter()
                .map(|l| l.trim_end_matches('\r'))
                .collect::<Vec<_>>()
                .join("\n");
            let label = clean_heading(text.trim());
            let slug = slugger.slug(&label);
            out.push(Heading {
                level,
                label,
                slug,
                line: start,
                lines: index - start + 1,
            });
            paragraph = None;
            continue;
        }
        let indented = line.len() - line.trim_start_matches(' ').len() >= 4;
        if NOT_PARAGRAPH.is_match(line) {
            paragraph = None;
        } else if paragraph.is_none() && !indented {
            paragraph = Some(index);
        }
    }
    out
}

/// The title of a page without a heading: its file name, without `.md`.
fn file_title(page_key: &str) -> String {
    let name = page_key.rsplit('/').next().unwrap_or(page_key);
    name.strip_suffix(".md").unwrap_or(name).to_owned()
}

/// Split one page into its sections.
#[must_use]
pub fn split_page(page_key: &str, markdown: &str) -> Vec<WikiSection> {
    let lines: Vec<&str> = markdown.split('\n').collect();
    let all = headings(markdown);
    let title = all
        .iter()
        .find(|h| h.level == 1)
        .or_else(|| all.first())
        .map(|h| h.label.clone())
        .filter(|label| !label.is_empty())
        .unwrap_or_else(|| file_title(page_key));
    let openers: Vec<&Heading> = all
        .iter()
        .filter(|h| h.level <= MAX_SECTION_LEVEL)
        .collect();
    let mut sections = Vec::new();
    let first = openers.first().map_or(lines.len(), |h| h.line);
    let intro = lines[..first].join("\n");
    if !intro.trim().is_empty() {
        sections.push(WikiSection {
            page_key: page_key.to_owned(),
            page_title: title.clone(),
            ordinal: 0,
            slug: String::new(),
            heading: String::new(),
            heading_path: Vec::new(),
            level: 0,
            markdown: intro.trim_end().to_owned(),
        });
    }
    let mut path: Vec<(u8, String)> = Vec::new();
    for (position, heading) in openers.iter().enumerate() {
        let end = openers.get(position + 1).map_or(lines.len(), |h| h.line);
        path.retain(|(level, _)| *level < heading.level);
        path.push((heading.level, heading.label.clone()));
        sections.push(WikiSection {
            page_key: page_key.to_owned(),
            page_title: title.clone(),
            ordinal: i32::try_from(sections.len()).unwrap_or(i32::MAX),
            slug: heading.slug.clone(),
            heading: heading.label.clone(),
            heading_path: path.iter().map(|(_, label)| label.clone()).collect(),
            level: i16::from(heading.level),
            markdown: lines[heading.line..end].join("\n").trim_end().to_owned(),
        });
    }
    sections
}

/// The published pages of a composed `generate_wiki` result: every
/// markdown artifact, under the key it is uploaded at, and the version it
/// belongs to. The section keys are the uploaded ones, so they carry the
/// version: `{wiki_id}/versions/{wiki_version_id}/wiki_pages/…`.
#[must_use]
pub fn sections_of_result(result: &Map<String, Value>) -> (Option<String>, Vec<WikiSection>) {
    let version = result
        .get("wiki_version_id")
        .and_then(Value::as_str)
        .map(str::to_owned);
    let mut sections = Vec::new();
    let artifacts = result.get("artifacts").and_then(Value::as_array);
    for artifact in artifacts.into_iter().flatten() {
        let markdown = artifact.get("type").and_then(Value::as_str) == Some("text/markdown");
        let (Some(name), Some(data)) = (
            artifact.get("name").and_then(Value::as_str),
            artifact.get("data").and_then(Value::as_str),
        ) else {
            continue;
        };
        if markdown
            && std::path::Path::new(name)
                .extension()
                .is_some_and(|e| e == "md")
        {
            sections.extend(split_page(name, data));
        }
    }
    (version, sections)
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    const PAGE: &str = "# Registry service\n\nThe `Registry` (L24-L81) in `<code_source: src/registry.py>` keeps every entry.\n\n## `Registry` (L24-L81)\n\n```python\n# From: <code_source: src/registry.py>\n# Not a heading\n## Nor this\n```\n\n## Usage\n\nPlain text.\n\n#### Detail\n\nDeep.\n\n## Usage\n\n### Использование\n";

    #[test]
    fn fenced_code_never_splits_and_deep_headings_stay_inside() {
        let sections = split_page("w/versions/v1/wiki_pages/registry.md", PAGE);
        let slugs: Vec<&str> = sections.iter().map(|s| s.slug.as_str()).collect();
        assert_eq!(
            slugs,
            [
                "registry-service",
                "registry",
                "usage",
                "usage-2",
                "использование"
            ]
        );
        assert!(sections[1].markdown.contains("# Not a heading"));
        assert!(sections[2].markdown.contains("#### Detail"));
        assert_eq!(sections[0].page_title, "Registry service");
        assert_eq!(
            sections[4].heading_path,
            ["Registry service", "Usage", "Использование"]
        );
        assert_eq!(
            sections[2].body().trim(),
            "Plain text.\n\n#### Detail\n\nDeep."
        );
        assert_eq!(
            sections[1].id(),
            "w/versions/v1/wiki_pages/registry.md#registry",
            "the id is the marker's body"
        );
        // Every heading counts for the slugs, H4 included.
        let all: Vec<String> = headings(PAGE).into_iter().map(|h| h.slug).collect();
        assert_eq!(
            all,
            [
                "registry-service",
                "registry",
                "usage",
                "detail",
                "usage-2",
                "использование"
            ]
        );
    }

    #[test]
    fn an_intro_and_a_page_without_headings() {
        let sections = split_page("k/a-page.md", "Intro text.\n\n## One\n\nx");
        assert_eq!(sections[0].slug, "");
        assert_eq!(sections[0].level, 0);
        assert_eq!(sections[0].page_title, "One");
        assert_eq!(sections[0].id(), "k/a-page.md");
        let plain = split_page("k/a-page.md", "Just text.");
        assert_eq!(plain.len(), 1);
        assert_eq!(plain[0].page_title, "a-page");
        assert_eq!(split_page("k/e.md", "  \n"), [] as [WikiSection; 0]);
    }

    #[test]
    fn setext_headings_and_what_is_not_a_paragraph() {
        let text = "Title\n=====\n\nSub\n---\n\n- item\n---\n\n    # indented code\n";
        let all = headings(text);
        let labels: Vec<(u8, &str)> = all.iter().map(|h| (h.level, h.label.as_str())).collect();
        assert_eq!(labels, [(1, "Title"), (2, "Sub")]);
        let sections = split_page("p.md", text);
        assert_eq!(sections.len(), 2);
        assert_eq!(
            sections[1].body().trim(),
            "- item\n---\n\n    # indented code"
        );
        // A closing sequence goes; a `#` glued to the text stays.
        assert_eq!(atx("## Usage ##").map(|h| h.1), Some("Usage".to_owned()));
        assert_eq!(atx("## C#").map(|h| h.1), Some("C#".to_owned()));
        assert_eq!(atx("#NoSpace"), None);
        assert_eq!(atx("    # code"), None);
    }

    #[test]
    fn labels_and_slugs_follow_the_reader() {
        assert_eq!(clean_heading("`Registry` (L24-L81)"), "Registry");
        assert_eq!(
            clean_heading("Store layer (L5-L6) <code_source: src/store.py>"),
            "Store layer"
        );
        assert_eq!(
            clean_heading("`Router` in <code_source: src/router.ts>"),
            "Router"
        );
        assert_eq!(clean_heading("How to log in"), "How to log in");
        assert_eq!(clean_heading("[Link](http://x) **bold**:"), "Link bold");
        assert_eq!(slugify("API: Überblick & Setup"), "api-überblick-setup");
        assert_eq!(slugify("日本語 見出し"), "日本語-見出し");
        assert_eq!(slugify("***"), "section");
        assert_eq!(slugify("Ｆｕｌｌ ｗｉｄｔｈ"), "full-width");
        let mut slugger = Slugger::default();
        let slugs: Vec<String> = ["Usage", "Usage 2", "Usage", "Usage"]
            .iter()
            .map(|l| slugger.slug(l))
            .collect();
        assert_eq!(slugs, ["usage", "usage-2", "usage-3", "usage-4"]);
    }

    #[test]
    fn the_sections_of_a_result_are_its_markdown_artifacts() {
        let result = json!({
            "wiki_version_id": "20260102T030405-abc",
            "artifacts": [
                {"name": "w/versions/v1/wiki_pages/a.md", "type": "text/markdown", "data": "# A\n\nx"},
                {"name": "w/wiki_manifest_v1.json", "type": "application/json", "data": "{}"},
                {"name": "w/analysis/wiki_structure.json", "type": "application/json", "data": "{}"},
            ]
        });
        let (version, sections) = sections_of_result(result.as_object().unwrap_or(&Map::new()));
        assert_eq!(version.as_deref(), Some("20260102T030405-abc"));
        assert_eq!(sections.len(), 1);
        assert_eq!(sections[0].page_key, "w/versions/v1/wiki_pages/a.md");
        assert_eq!(
            marker(&sections[0].page_key, &sections[0].slug),
            "<wiki_page: w/versions/v1/wiki_pages/a.md#a>"
        );
    }
}
