//! Suggested questions per page (#3994 L5): written by the engine from what
//! the planner asked the page to cover, carried in the version-3 manifest
//! (`pages[].suggested_questions`), and offered by the wiki chat in place of
//! questions guessed from the page's H2 headings.
//!
//! No model call: the planner already said what the page is for. Its
//! `retrieval_query` is often a question as written ("how are notes
//! stored"); its `content_focus` names the topic; its first target symbol is
//! the thing a reader most often asks about. Each becomes at most one
//! question, in that order, deduplicated, at most [`MAX_QUESTIONS`], each cut
//! to [`MAX_CHARS`] at a word boundary. A planner field that says nothing (a
//! cluster planner's "Symbols in cluster 3/2", an empty string) is skipped,
//! so a page may have fewer questions, or none.

use super::spec::PageSpec;

/// The most questions one page carries.
pub const MAX_QUESTIONS: usize = 3;
/// The longest question, in characters.
pub const MAX_CHARS: usize = 140;

/// The words that open a question as the planner may have written one.
const INTERROGATIVES: [&str; 14] = [
    "how", "what", "why", "where", "when", "which", "who", "does", "do", "is", "are", "can",
    "should", "will",
];

/// `text` on one line, its whitespace runs single spaces, without a trailing
/// `.`, `?`, `!` or `:`.
fn flat(text: &str) -> String {
    let joined = text.split_whitespace().collect::<Vec<_>>().join(" ");
    joined
        .trim_end_matches(['.', '?', '!', ':', ';', ','])
        .trim()
        .to_owned()
}

/// `text` cut to `max` characters at a word boundary, with an ellipsis when
/// cut.
fn bounded(text: &str, max: usize) -> String {
    if text.chars().count() <= max {
        return text.to_owned();
    }
    let head: String = text.chars().take(max.saturating_sub(1)).collect();
    let cut = head.rfind(' ').map_or(head.as_str(), |at| &head[..at]);
    format!("{}\u{2026}", cut.trim_end_matches([',', ';', ':']))
}

fn capitalised(text: &str) -> String {
    let mut chars = text.chars();
    chars.next().map_or_else(String::new, |first| {
        first.to_uppercase().chain(chars).collect()
    })
}

fn is_question(text: &str) -> bool {
    text.split_whitespace()
        .next()
        .is_some_and(|word| INTERROGATIVES.contains(&word.to_lowercase().as_str()))
}

/// A planner field that names nothing a reader would ask about.
fn says_nothing(text: &str) -> bool {
    let lowered = text.to_lowercase();
    text.is_empty() || lowered.starts_with("symbols in cluster")
}

/// A question as the reader sees it: capitalised, bounded, ending in `end`.
fn finished(text: &str, end: char) -> String {
    let body = bounded(text, MAX_CHARS.saturating_sub(1));
    if body.ends_with('\u{2026}') {
        return capitalised(&body);
    }
    format!("{}{end}", capitalised(&body))
}

/// The questions a reader of the page `spec` describes may want to ask.
#[must_use]
pub fn suggested_questions(spec: &PageSpec) -> Vec<String> {
    let mut questions: Vec<String> = Vec::new();
    let mut push = |question: String| {
        let key = question.to_lowercase();
        if !question.is_empty()
            && questions.len() < MAX_QUESTIONS
            && !questions.iter().any(|q| q.to_lowercase() == key)
        {
            questions.push(question);
        }
    };
    let query = flat(&spec.retrieval_query);
    let query_is_question = is_question(&query);
    if query_is_question {
        push(finished(&query, '?'));
    }
    let focus = flat(&spec.content_focus);
    if is_question(&focus) {
        push(finished(&focus, '?'));
    } else if !says_nothing(&focus) && !focus.eq_ignore_ascii_case(&flat(&spec.page_name)) {
        push(finished(&format!("Explain {}", lowered_head(&focus)), '.'));
    }
    if let Some(symbol) = spec
        .target_symbols
        .iter()
        .map(|s| s.trim())
        .find(|s| !s.is_empty() && !s.contains('`'))
    {
        push(finished(
            &format!("What does `{symbol}` do, and where is it used"),
            '?',
        ));
    }
    if !query_is_question && !says_nothing(&query) && !query.eq_ignore_ascii_case(&spec.page_name) {
        push(finished(
            &format!("Where in the code is {query} handled"),
            '?',
        ));
    }
    questions
}

/// `text` with its first letter lower-cased unless the first word is an
/// identifier or an acronym (`NoteStore`, `SQL`), which keep their case.
fn lowered_head(text: &str) -> String {
    let first = text.split_whitespace().next().unwrap_or_default();
    let keeps_case =
        first.chars().skip(1).any(char::is_uppercase) || first.contains(['_', '.', '/', '`']);
    if keeps_case {
        return text.to_owned();
    }
    let mut chars = text.chars();
    chars.next().map_or_else(String::new, |head| {
        head.to_lowercase().chain(chars).collect()
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::Map;

    fn spec(focus: &str, query: &str, symbols: &[&str]) -> PageSpec {
        PageSpec {
            page_name: "Notes storage".into(),
            page_order: 1,
            description: String::new(),
            content_focus: focus.into(),
            rationale: String::new(),
            target_symbols: symbols.iter().map(|s| (*s).to_owned()).collect(),
            target_docs: Vec::new(),
            target_folders: Vec::new(),
            key_files: Vec::new(),
            retrieval_query: query.into(),
            metadata: Map::new(),
        }
    }

    #[test]
    fn a_question_query_a_focus_and_a_symbol_make_three_questions() {
        let questions = suggested_questions(&spec(
            "NoteStore and the SQLite schema.",
            "how are notes stored",
            &["NoteStore", "open_db"],
        ));
        assert_eq!(
            questions,
            [
                "How are notes stored?",
                "Explain NoteStore and the SQLite schema.",
                "What does `NoteStore` do, and where is it used?",
            ]
        );
    }

    #[test]
    fn a_search_phrase_becomes_a_where_question() {
        let questions =
            suggested_questions(&spec("Purpose and entry points", "token signature", &[]));
        assert_eq!(
            questions,
            [
                "Explain purpose and entry points.",
                "Where in the code is token signature handled?",
            ]
        );
    }

    #[test]
    fn fields_that_say_nothing_give_no_question() {
        let none: [String; 0] = [];
        assert_eq!(
            suggested_questions(&spec("Symbols in cluster 3/2", "", &[])),
            none
        );
        assert_eq!(
            suggested_questions(&spec("Notes storage", "Notes storage", &["`x`"])),
            none
        );
    }

    #[test]
    fn questions_are_bounded_and_unique() {
        let long = "what ".repeat(80);
        let questions = suggested_questions(&spec(&long, &long, &[]));
        assert_eq!(questions.len(), 1);
        assert!(questions[0].chars().count() <= MAX_CHARS, "{questions:?}");
        assert!(questions[0].ends_with('\u{2026}'));
        let same = suggested_questions(&spec("how are notes stored", "How are notes stored?", &[]));
        assert_eq!(same, ["How are notes stored?"]);
    }
}
