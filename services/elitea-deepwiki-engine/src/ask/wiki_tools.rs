//! The wiki tools of the grounded ask (issue #3991): `search_wiki` and
//! `read_wiki_page`, over the section index a generation publishes
//! ([`crate::storage::sections`]).
//!
//! Both answer text the model reads, inside the tool-result envelope every
//! tool result is sent in (ADR-0058): wiki text is untrusted content like
//! code. Every section is named by the marker an answer cites it with,
//! `<wiki_page: page_key#slug>`, so the model copies a marker it was given
//! rather than composing one.
//!
//! Ranges a model could abuse are clamped: `k` to 1..=[`MAX_K`]; a page is
//! cut at [`MAX_PAGE_CHARS`] characters with a visible marker that says how
//! to read the rest.

use super::args::Args;
use super::embed::Embedder;
use super::store::{IndexStore, SectionHit, SectionRecord};
use crate::errors::EngineError;
use crate::runner::StopSignal;
use crate::wiki::sections::{marker, section_id};
use serde_json::{Value, json};

/// `search_wiki`'s largest `k`.
pub const MAX_K: usize = 20;
/// The characters `read_wiki_page` returns at most.
pub const MAX_PAGE_CHARS: usize = 24_000;
/// The characters of a search hit's snippet.
pub const SNIPPET_CHARS: usize = 300;
/// The page keys a "not found" answer lists at most.
const LISTED_PAGES: usize = 30;

/// The wiki tools' names.
pub const WIKI_TOOLS: [&str; 2] = ["search_wiki", "read_wiki_page"];

fn clamp_k(k: i64) -> usize {
    usize::try_from(k.clamp(1, i64::try_from(MAX_K).unwrap_or(i64::MAX))).unwrap_or(1)
}

/// A section's text on one line, cut to [`SNIPPET_CHARS`].
#[must_use]
pub fn snippet(section: &SectionRecord) -> String {
    let flat = section
        .body()
        .split_whitespace()
        .collect::<Vec<_>>()
        .join(" ");
    if flat.chars().count() > SNIPPET_CHARS {
        let cut: String = flat.chars().take(SNIPPET_CHARS).collect();
        format!("{cut}\u{2026}")
    } else {
        flat
    }
}

/// One hit as data (`[{page_key, slug, title, heading_path, snippet,
/// score}]`, the structured result of the toolkit tool).
#[must_use]
pub fn hit_json(hit: &SectionHit) -> Value {
    json!({
        "page_key": hit.section.page_key,
        "slug": hit.section.slug,
        "title": hit.section.page_title,
        "heading_path": hit.section.heading_path,
        "snippet": snippet(&hit.section),
        "score": hit.score,
        "marker": marker(&hit.section.page_key, &hit.section.slug),
    })
}

/// The text of a search.
#[must_use]
pub fn search_text(query: &str, hits: &[SectionHit]) -> String {
    if hits.is_empty() {
        return format!(
            "No wiki sections found for: {query}\nThe wiki may not be indexed yet (sections are indexed when a wiki is generated); use the code tools."
        );
    }
    let mut lines = vec![format!("Found {} wiki sections for: {query}\n", hits.len())];
    for (index, hit) in hits.iter().enumerate() {
        let section = &hit.section;
        let mut place = section.page_title.clone();
        for heading in &section.heading_path {
            if *heading != section.page_title {
                place.push_str(" \u{203a} ");
                place.push_str(heading);
            }
        }
        lines.push(format!(
            "{}. {} \u{2014} {place} (score {:.4})\n   {}",
            index + 1,
            marker(&section.page_key, &section.slug),
            hit.score,
            snippet(section)
        ));
    }
    lines.push(
        "\nRead a whole page or one section with read_wiki_page; cite a section with its marker."
            .to_owned(),
    );
    lines.join("\n")
}

/// `text` cut to [`MAX_PAGE_CHARS`], with a visible marker.
fn bounded(text: &str, hint: &str) -> String {
    let total = text.chars().count();
    if total <= MAX_PAGE_CHARS {
        return text.to_owned();
    }
    let cut: String = text.chars().take(MAX_PAGE_CHARS).collect();
    format!(
        "{cut}\n\n[truncated: {} more characters. {hint}]",
        total - MAX_PAGE_CHARS
    )
}

/// The text of one page, or of one section of it.
#[must_use]
pub fn page_text(page_key: &str, sections: &[SectionRecord], section: Option<&str>) -> String {
    let slugs: Vec<&str> = sections
        .iter()
        .filter(|s| !s.slug.is_empty())
        .map(|s| s.slug.as_str())
        .collect();
    if let Some(slug) = section {
        let Some(found) = sections.iter().find(|s| s.slug == slug) else {
            return format!(
                "Section '{slug}' not found on wiki page '{page_key}'. Its sections: {}",
                slugs.join(", ")
            );
        };
        return format!(
            "## Wiki section {}\n\n{}",
            marker(page_key, &found.slug),
            bounded(&found.markdown, "The section is longer than one read.")
        );
    }
    let title = sections.first().map_or("", |s| s.page_title.as_str());
    let markdown = sections
        .iter()
        .map(|s| s.markdown.as_str())
        .collect::<Vec<_>>()
        .join("\n\n");
    format!(
        "## Wiki page {} \u{2014} {title}\nSections (cite as <wiki_page: {page_key}#slug>): {}\n\n{}",
        marker(page_key, ""),
        slugs.join(", "),
        bounded(
            &markdown,
            "Read one section with read_wiki_page(page_key, section=<slug>)."
        )
    )
}

/// The wiki tools over one index.
pub struct WikiTools<'a, S: IndexStore> {
    pub store: &'a S,
    pub embedder: &'a Embedder,
    pub stop: &'a StopSignal,
}

impl<S: IndexStore> WikiTools<'_, S> {
    /// The hits of a search: the question embedded (lexical only when the
    /// embedding fails), `k` clamped.
    ///
    /// # Errors
    ///
    /// A storage failure, or the stop line.
    pub async fn search(&self, query: &str, k: i64) -> Result<Vec<SectionHit>, EngineError> {
        if query.trim().is_empty() {
            return Ok(Vec::new());
        }
        let embedding = self.embedder.query(query, self.stop).await?;
        self.store
            .search_sections(query, embedding.as_deref(), clamp_k(k))
            .await
    }

    /// The page (or section) text of `read_wiki_page`. A page key that is
    /// not a page but a marker body (`page_key#slug`) reads that section.
    ///
    /// # Errors
    ///
    /// A storage failure.
    pub async fn read(&self, page_key: &str, section: Option<&str>) -> Result<String, EngineError> {
        let page_key = page_key.trim();
        let section = section.map(str::trim).filter(|s| !s.is_empty());
        // The key as given first: a page key may hold a `#` itself. Then a
        // marker body, `page_key#slug`, split at its last `#`.
        let mut found = (page_key, self.store.page_sections(page_key).await?, section);
        if found.1.is_empty()
            && let Some((page, slug)) = page_key.rsplit_once('#')
        {
            let sections = self.store.page_sections(page).await?;
            if !sections.is_empty() {
                let slug = Some(slug).filter(|s| !s.is_empty());
                found = (page, sections, section.or(slug));
            }
        }
        let (page_key, sections, section) = found;
        if sections.is_empty() {
            let pages = self.store.wiki_pages(LISTED_PAGES).await?;
            if pages.is_empty() {
                return Ok(format!(
                    "Wiki page '{page_key}' not found: this wiki has no indexed pages (they are indexed when it is generated)."
                ));
            }
            let listed: Vec<String> = pages
                .iter()
                .map(|(key, title)| format!("- {} \u{2014} {title}", section_id(key, "")))
                .collect();
            return Ok(format!(
                "Wiki page '{page_key}' not found. Use search_wiki, or one of these pages:\n{}",
                listed.join("\n")
            ));
        }
        Ok(page_text(page_key, &sections, section))
    }

    /// Run one wiki tool with validated arguments; `None` for another tool.
    ///
    /// # Errors
    ///
    /// A storage failure, or the stop line.
    pub async fn run(&self, tool: &str, args: &Args) -> Result<Option<String>, EngineError> {
        Ok(Some(match tool {
            "search_wiki" => {
                let query = args.str("query");
                search_text(query, &self.search(query, args.int("k")).await?)
            }
            "read_wiki_page" => {
                self.read(args.str("page_key"), args.opt_str("section"))
                    .await?
            }
            _ => return Ok(None),
        }))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn record(slug: &str, markdown: &str) -> SectionRecord {
        SectionRecord {
            section_id: section_id("w/p.md", slug),
            wiki_version_id: "v".into(),
            page_key: "w/p.md".into(),
            page_title: "Page".into(),
            ordinal: 0,
            slug: slug.into(),
            heading: slug.into(),
            heading_path: vec!["Page".into(), slug.into()],
            level: if slug.is_empty() { 0 } else { 2 },
            markdown: markdown.into(),
        }
    }

    #[test]
    fn k_is_clamped_and_text_is_bounded() {
        assert_eq!(clamp_k(-3), 1);
        assert_eq!(clamp_k(1_000), MAX_K);
        let long = "x".repeat(MAX_PAGE_CHARS + 5);
        let text = bounded(&long, "hint");
        assert!(text.ends_with("[truncated: 5 more characters. hint]"));
        assert_eq!(bounded("short", "hint"), "short");
    }

    #[test]
    fn a_page_names_its_markers_and_a_missing_section_lists_the_others() {
        let sections = [record("", "Intro."), record("usage", "## Usage\n\nRun it.")];
        let page = page_text("w/p.md", &sections, None);
        assert!(page.starts_with("## Wiki page <wiki_page: w/p.md> \u{2014} Page"));
        assert!(page.contains("Intro.\n\n## Usage\n\nRun it."));
        let one = page_text("w/p.md", &sections, Some("usage"));
        assert!(one.starts_with("## Wiki section <wiki_page: w/p.md#usage>"));
        let missing = page_text("w/p.md", &sections, Some("nope"));
        assert!(missing.contains("Its sections: usage"));
    }

    #[test]
    fn a_hit_carries_its_marker_and_a_flat_snippet() {
        let hit = SectionHit {
            section: record("usage", "## Usage\n\nRun\n  it."),
            score: 0.5,
        };
        let text = search_text("run", std::slice::from_ref(&hit));
        assert!(text.contains("1. <wiki_page: w/p.md#usage> \u{2014} Page \u{203a} usage"));
        assert!(text.contains("   Run it."));
        assert_eq!(hit_json(&hit)["snippet"], "Run it.");
        assert!(search_text("q", &[]).starts_with("No wiki sections found for: q"));
    }
}
