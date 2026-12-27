//! The prompts of the answer, of the question split and of the judge, and the
//! passages an answer is given.
//!
//! The answer prompt is the same for every variant. A variant differs only in
//! which chunks it returns, in which order; the passages are taken from the
//! top until the next one would pass the token budget, so no variant gets
//! more text than another. A variant's facts (graph search) are not shown to
//! the model: only chunks are, as in the design of the search.

use std::collections::HashMap;
use std::fmt::Write as _;

use serde_json::Value;

use super::questions::Question;
use super::tokens;
use crate::search::ChunkHit;

/// The passages of an answer prompt.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Context {
    /// The numbered passages as they are put in the prompt.
    pub text: String,
    /// The point ids and documents of the chunks used, in order.
    pub used: Vec<(String, String)>,
    /// Tokens of `text` (cl100k).
    pub tokens: usize,
}

/// Passages from the top of `chunks` until the next would pass `budget`
/// tokens. The first is always taken.
#[must_use]
pub fn context<S: std::hash::BuildHasher>(
    chunks: &[ChunkHit],
    titles: &HashMap<String, String, S>,
    budget: usize,
) -> Context {
    let mut text = String::new();
    let mut used = Vec::new();
    let mut total = 0;
    for (index, chunk) in chunks.iter().enumerate() {
        let title = titles
            .get(&chunk.document)
            .map_or(chunk.document.as_str(), String::as_str);
        let entry = format!("[{}] {}\n{}\n\n", index + 1, title, chunk.text.trim());
        let size = tokens::count(&entry);
        if !used.is_empty() && total + size > budget {
            break;
        }
        text.push_str(&entry);
        total += size;
        used.push((chunk.id.clone(), chunk.document.clone()));
    }
    Context {
        text,
        used,
        tokens: total,
    }
}

/// The prompt of an answer.
#[must_use]
pub fn answer_prompt(question: &str, passages: &str, words: usize) -> String {
    format!(
        "You answer a question using only the numbered passages below.\n\
         - Use only what the passages say. If they do not hold the answer, say what is missing; do not guess.\n\
         - Answer in at most {words} words.\n\n\
         Passages:\n{passages}\n\
         Question: {question}\n\nAnswer:"
    )
}

/// The prompt that splits a question (variant B).
#[must_use]
pub fn split_prompt(question: &str, max_parts: usize) -> String {
    format!(
        "Split the question into the smaller questions whose answers together answer it. \
         Each part must make sense on its own: repeat names, never write \"it\" or \"that\". \
         Give at most {max_parts} parts. A question that asks for one fact is one part: the question itself.\n\n\
         Question: {question}\n\n\
         Answer with ONLY one JSON object: {{\"parts\": [\"...\", \"...\"]}}"
    )
}

/// The prompt of the judge: the question, the reference answer, the facts the
/// answer needs and one answer. It does not say which variant gave it.
#[must_use]
pub fn judge_prompt(question: &Question, answer: &str) -> String {
    let mut facts = String::new();
    for fact in question.facts() {
        let _ = writeln!(facts, "- {fact}");
    }
    format!(
        "You grade one answer to a question. You are given the reference answer and the facts the answer needs. \
         Use only those; do not use what you know from elsewhere.\n\n\
         Question: {}\n\n\
         Reference answer: {}\n\n\
         Facts the answer needs:\n{facts}\n\
         Answer to grade:\n<<<ANSWER\n{}\nANSWER>>>\n\n\
         Verdicts:\n\
         - \"correct\": the answer says what the reference answer says (the words may differ) and nothing in it contradicts the reference.\n\
         - \"partly\": the answer holds some of what the reference answer says or some of the needed facts, but misses one or adds a wrong detail.\n\
         - \"wrong\": the answer contradicts the reference, says the information is not available, or does not answer the question.\n\n\
         Answer with ONLY one JSON object: {{\"reason\": \"<one sentence>\", \"verdict\": \"correct\" | \"partly\" | \"wrong\"}}",
        question.question,
        question.answer,
        answer.trim()
    )
}

/// The parts of a split, from the model's JSON. The question itself when
/// there are none; the second value tells which happened.
#[must_use]
pub fn read_parts(values: &[Value], question: &str, max_parts: usize) -> (Vec<String>, bool) {
    let parts: Vec<String> = values
        .iter()
        .filter_map(|v| v.get("parts").and_then(Value::as_array))
        .flatten()
        .filter_map(Value::as_str)
        .map(|s| s.trim().to_owned())
        .filter(|s| !s.is_empty())
        .fold(Vec::new(), |mut out, part| {
            if !out.contains(&part) {
                out.push(part);
            }
            out
        })
        .into_iter()
        .take(max_parts)
        .collect();
    if parts.is_empty() {
        (vec![question.to_owned()], false)
    } else {
        (parts, true)
    }
}

/// The verdict and the reason, from the judge's JSON.
#[must_use]
pub fn read_verdict(values: &[Value]) -> Option<(String, String)> {
    for value in values {
        let Some(raw) = value.get("verdict").and_then(Value::as_str) else {
            continue;
        };
        let verdict = match raw.trim().to_lowercase().as_str() {
            "correct" => "correct",
            "partly" | "partially" | "partly correct" => "partly",
            "wrong" | "incorrect" => "wrong",
            _ => continue,
        };
        let reason = value
            .get("reason")
            .and_then(Value::as_str)
            .unwrap_or("")
            .trim()
            .to_owned();
        return Some((verdict.to_owned(), reason));
    }
    None
}

/// The passages an agent has read so far (variant F): the chunks of all its
/// searches, in the order they came, numbered once, under one token budget.
#[derive(Clone, Debug, Default)]
pub struct Passages {
    /// The numbered passages as they are put in the prompt.
    pub text: String,
    /// The chunks in the prompt, in order.
    pub used: Vec<ChunkHit>,
    /// Every chunk any search returned, once, in the order it came.
    pub returned: Vec<ChunkHit>,
    /// Tokens of `text` (cl100k).
    pub tokens: usize,
    /// Whether a passage did not fit: nothing more is added.
    pub full: bool,
}

impl Passages {
    /// Adds the chunks of one search. Every chunk not seen before counts as
    /// returned; it is put in the prompt from the top until the next would
    /// pass `budget` tokens in all (the very first is always taken), then
    /// the prompt is full.
    pub fn add<S: std::hash::BuildHasher>(
        &mut self,
        chunks: &[ChunkHit],
        titles: &HashMap<String, String, S>,
        budget: usize,
    ) {
        for chunk in chunks {
            if self.returned.iter().any(|c| c.id == chunk.id) {
                continue;
            }
            self.returned.push(chunk.clone());
            if self.full {
                continue;
            }
            let title = titles
                .get(&chunk.document)
                .map_or(chunk.document.as_str(), String::as_str);
            let entry = format!(
                "[{}] {}\n{}\n\n",
                self.used.len() + 1,
                title,
                chunk.text.trim()
            );
            let size = tokens::count(&entry);
            if !self.used.is_empty() && self.tokens + size > budget {
                self.full = true;
                continue;
            }
            self.text.push_str(&entry);
            self.tokens += size;
            self.used.push(chunk.clone());
        }
    }
}

/// What the agent does in one turn.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Step {
    /// Search for this.
    Search(String),
    /// The final answer.
    Answer(String),
}

/// The prompt of one turn of the agent (variant F). `left` is how many
/// searches it may still make; at 0 it can only answer.
#[must_use]
pub fn agent_prompt(
    question: &str,
    passages: &str,
    queries: &[String],
    left: usize,
    words: usize,
) -> String {
    let mut done = String::new();
    for (i, query) in queries.iter().enumerate() {
        let _ = writeln!(done, "{}. {query}", i + 1);
    }
    if done.is_empty() {
        done.push_str("(none yet)\n");
    }
    let tool = if left == 0 {
        "You cannot search any more. Answer now.".to_owned()
    } else {
        format!(
            "You may search at most {left} more time(s). To search, answer with ONLY this JSON: \
             {{\"action\": \"search\", \"query\": \"<what to look for>\"}}"
        )
    };
    let shown = if passages.is_empty() {
        "(none yet)\n"
    } else {
        passages
    };
    format!(
        "You answer a question about a set of documents. You can search the documents (one search \
         returns the best passages for a query, by keywords and by meaning) and read the numbered passages.\n\
         - Use only what the passages say. If they do not hold the answer, say what is missing; do not guess.\n\
         - {tool}\n\
         - To give the final answer, answer with ONLY this JSON: \
         {{\"action\": \"answer\", \"answer\": \"<your answer in at most {words} words>\"}}\n\n\
         Searches so far:\n{done}\n\
         Passages so far:\n{shown}\n\
         Question: {question}"
    )
}

/// The step in one JSON value. The prompt asks for
/// `{"action": "search", "query": "..."}` or `{"action": "answer", "answer": "..."}`.
/// This model, which is trained to call tools, writes the same step as
/// `{"name": "search", "query": "..."}` or `{"name": "search", "args": {"query": "..."}}`;
/// the name of the step is read from `action` or `name`, its text from the key
/// itself or from `args` or `arguments`. The same for every question.
fn step_of(value: &Value) -> Option<Step> {
    let kind = value
        .get("action")
        .or_else(|| value.get("name"))
        .and_then(Value::as_str)?;
    let text = |key: &str| {
        let direct = value.get(key);
        let nested = ["args", "arguments"]
            .iter()
            .find_map(|holder| value.get(*holder).and_then(|h| h.get(key)));
        direct
            .or(nested)
            .and_then(Value::as_str)
            .map(|s| s.trim().to_owned())
            .filter(|s| !s.is_empty())
    };
    match kind {
        "search" => text("query").map(Step::Search),
        "answer" => text("answer").map(Step::Answer),
        _ => None,
    }
}

/// The agent's step, from the model's JSON values.
#[must_use]
pub fn read_step(values: &[Value]) -> Option<Step> {
    values.iter().find_map(step_of)
}

/// The agent's step from the text of a reply: the first JSON object in it,
/// whatever follows it (an extra closing brace, a second object, prose) is
/// ignored: one step per turn.
#[must_use]
pub fn read_step_text(text: &str) -> Option<Step> {
    let start = text.find('{')?;
    let first = serde_json::Deserializer::from_str(&text[start..])
        .into_iter::<Value>()
        .next()?
        .ok()?;
    step_of(&first)
}

fn words_of(text: &str) -> Vec<String> {
    text.split(|c: char| !c.is_alphanumeric())
        .filter(|w| !w.is_empty())
        .map(str::to_lowercase)
        .collect()
}

/// Whether a chunk holds a supporting quote: the quote's words in order in
/// the chunk, or at least nine in ten of its distinct words in the chunk
/// (a quote may be cut across a chunk border or lightly edited).
#[must_use]
pub fn quote_in(quote: &str, chunk: &str) -> bool {
    let wanted = words_of(quote);
    if wanted.is_empty() {
        return false;
    }
    let have = words_of(chunk);
    if have.windows(wanted.len()).any(|w| w == wanted.as_slice()) {
        return true;
    }
    let set: std::collections::HashSet<&str> = have.iter().map(String::as_str).collect();
    let distinct: std::collections::BTreeSet<&str> = wanted.iter().map(String::as_str).collect();
    let found = distinct.iter().filter(|w| set.contains(**w)).count();
    found * 10 >= distinct.len() * 9
}

/// What the chunks of a prompt hold of a question's supporting quotes.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct SupportCheck {
    /// Supports whose quote some chunk of their document holds: only those
    /// can be judged.
    pub judgeable: usize,
    /// Of those, the ones a chunk of the prompt holds.
    pub in_context: usize,
    /// Of those, the ones a returned chunk holds.
    pub in_returned: usize,
    /// For each judgeable support, the 1-based rank of the first returned
    /// chunk that holds it.
    pub ranks: Vec<Option<usize>>,
}

/// Checks the supports of a question against the chunks a variant returned
/// and the ids of those that went in the prompt. `corpus` maps a document
/// to the texts of its chunks.
#[must_use]
pub fn check_supports<S: std::hash::BuildHasher>(
    question: &Question,
    corpus: &HashMap<String, Vec<String>, S>,
    returned: &[ChunkHit],
    used_ids: &[String],
) -> SupportCheck {
    let mut check = SupportCheck::default();
    for support in &question.supporting {
        let exists = corpus
            .get(&support.doc)
            .is_some_and(|texts| texts.iter().any(|t| quote_in(&support.quote, t)));
        if !exists {
            continue;
        }
        check.judgeable += 1;
        let mut first = None;
        let mut in_context = false;
        for (i, chunk) in returned.iter().enumerate() {
            if chunk.document == support.doc && quote_in(&support.quote, &chunk.text) {
                if first.is_none() {
                    first = Some(i + 1);
                }
                in_context |= used_ids.contains(&chunk.id);
            }
        }
        check.in_returned += usize::from(first.is_some());
        check.in_context += usize::from(in_context);
        check.ranks.push(first);
    }
    check
}

#[cfg(test)]
mod tests {
    use serde_json::json;

    use super::*;
    use crate::quality::questions::Support;

    fn hit(id: &str, document: &str, text: &str) -> ChunkHit {
        ChunkHit {
            id: id.to_owned(),
            document: document.to_owned(),
            text: text.to_owned(),
            score: 1.0,
        }
    }

    fn question() -> Question {
        Question {
            id: "q".to_owned(),
            kind: "multi".to_owned(),
            split: "tune".to_owned(),
            source: "platform-docs".to_owned(),
            question: "How many?".to_owned(),
            answer: "Three.".to_owned(),
            supporting: vec![Support {
                doc: "d.md".to_owned(),
                quote: "There are three.".to_owned(),
            }],
            needs: Vec::new(),
        }
    }

    #[test]
    fn passages_stop_before_the_budget_and_keep_the_order() {
        let long = "word ".repeat(200);
        let chunks = vec![
            hit("1", "a", &long),
            hit("2", "b", &long),
            hit("3", "c", &long),
        ];
        let titles = HashMap::new();
        let small = context(&chunks, &titles, 450);
        assert_eq!(small.used.len(), 2);
        assert_eq!(small.used[0].1, "a");
        assert!(small.tokens <= 450);
        let big = context(&chunks, &titles, 10_000);
        assert_eq!(big.used.len(), 3);
    }

    #[test]
    fn the_first_passage_is_taken_even_when_it_is_over_the_budget() {
        let long = "word ".repeat(400);
        let c = context(&[hit("1", "a", &long)], &HashMap::new(), 10);
        assert_eq!(c.used.len(), 1);
    }

    #[test]
    fn a_passage_carries_the_title_of_its_document() {
        let mut titles = HashMap::new();
        titles.insert("a".to_owned(), "The Title".to_owned());
        let c = context(&[hit("1", "a", "body")], &titles, 100);
        assert!(c.text.starts_with("[1] The Title\nbody"));
    }

    #[test]
    fn the_answer_prompt_is_the_same_for_the_same_input() {
        let a = answer_prompt("Q?", "[1] t\nx\n\n", 120);
        assert_eq!(a, answer_prompt("Q?", "[1] t\nx\n\n", 120));
        assert!(a.contains("at most 120 words"));
        assert!(a.contains("Question: Q?"));
    }

    #[test]
    fn the_judge_is_told_the_question_the_reference_and_the_facts_and_nothing_about_the_variant() {
        let prompt = judge_prompt(&question(), "It is three.");
        for needle in ["How many?", "Three.", "- There are three.", "It is three."] {
            assert!(prompt.contains(needle), "{needle}");
        }
        assert!(!prompt.to_lowercase().contains("variant"));
    }

    #[test]
    fn parts_are_read_deduplicated_and_capped() {
        let values = vec![json!({"parts": ["a?", " b? ", "a?", "", "c?", "d?", "e?"]})];
        let (parts, ok) = read_parts(&values, "q", 3);
        assert!(ok);
        assert_eq!(parts, vec!["a?", "b?", "c?"]);
    }

    #[test]
    fn no_parts_gives_the_question_itself() {
        let (parts, ok) = read_parts(&[json!({"other": 1})], "the question", 3);
        assert!(!ok);
        assert_eq!(parts, vec!["the question"]);
    }

    #[test]
    fn a_verdict_is_read_in_its_spellings_and_an_unknown_one_is_refused() {
        let v = read_verdict(&[json!({"reason": "r", "verdict": "Partially"})]).expect("verdict");
        assert_eq!(v, ("partly".to_owned(), "r".to_owned()));
        assert_eq!(
            read_verdict(&[json!({"verdict": "incorrect"})]).map(|v| v.0),
            Some("wrong".to_owned())
        );
        assert!(read_verdict(&[json!({"verdict": "maybe"})]).is_none());
        assert!(read_verdict(&[json!({"reason": "r"})]).is_none());
    }

    #[test]
    fn a_quote_is_found_in_order_or_by_nine_in_ten_of_its_words() {
        assert!(quote_in(
            "The index is removed.",
            "Before. the INDEX is removed! After."
        ));
        assert!(quote_in(
            "alpha beta gamma delta epsilon zeta eta theta iota kappa",
            "kappa iota theta eta zeta epsilon delta gamma beta alpha x"
        ));
        assert!(!quote_in(
            "alpha beta gamma delta",
            "alpha beta other words"
        ));
        assert!(!quote_in("", "anything"));
    }

    #[test]
    fn supports_are_judged_only_when_a_chunk_of_the_document_holds_the_quote() {
        let mut corpus = HashMap::new();
        corpus.insert("d.md".to_owned(), vec!["There are three.".to_owned()]);
        let mut q = question();
        q.supporting.push(Support {
            doc: "gone.md".to_owned(),
            quote: "not anywhere".to_owned(),
        });
        let got = vec![
            hit("1", "d.md", "other text"),
            hit("2", "d.md", "There are three."),
        ];
        let used = vec!["1".to_owned()];
        let check = check_supports(&q, &corpus, &got, &used);
        assert_eq!(check.judgeable, 1);
        assert_eq!(check.in_returned, 1);
        assert_eq!(check.in_context, 0);
        assert_eq!(check.ranks, vec![Some(2)]);
        let used = vec!["1".to_owned(), "2".to_owned()];
        assert_eq!(check_supports(&q, &corpus, &got, &used).in_context, 1);
    }

    #[test]
    fn the_agent_reads_its_own_chunks_once_and_stops_at_the_budget() {
        let long = "word ".repeat(200);
        let mut passages = Passages::default();
        let titles = HashMap::new();
        passages.add(&[hit("1", "a", &long), hit("2", "b", &long)], &titles, 450);
        passages.add(&[hit("2", "b", &long), hit("3", "c", &long)], &titles, 450);
        assert_eq!(passages.used.len(), 2);
        assert_eq!(passages.returned.len(), 3);
        assert!(passages.full);
        assert!(passages.text.starts_with("[1] a\n"));
    }

    #[test]
    fn a_step_is_a_search_or_an_answer_and_nothing_else() {
        let search = json!({"action": "search", "query": " q "});
        assert_eq!(read_step(&[search]), Some(Step::Search("q".to_owned())));
        let answer = json!({"action": "answer", "answer": "a"});
        assert_eq!(read_step(&[answer]), Some(Step::Answer("a".to_owned())));
        assert_eq!(read_step(&[json!({"action": "search"})]), None);
        assert_eq!(read_step(&[json!({"action": "other"})]), None);
    }

    #[test]
    fn the_agent_cannot_search_when_none_is_left() {
        let p = agent_prompt("Q?", "", &[], 0, 120);
        assert!(p.contains("cannot search any more"));
        let p = agent_prompt("Q?", "", &["x".to_owned()], 3, 120);
        assert!(p.contains("at most 3 more"));
        assert!(p.contains("1. x"));
    }

    #[test]
    fn a_step_is_read_in_the_shapes_the_model_writes() {
        let search = Some(Step::Search("q".to_owned()));
        for text in [
            r#"{"action": "search", "query": "q"}"#,
            r#"{"name":"search", "query":"q"}}"#,
            r#"{"name":"search", "args":{"query":"q"}}"#,
            r#"{"name":"search","arguments":{"query":" q "}}{"name":"search","args":{"query":"other"}}"#,
            "```json\n{\"action\": \"search\", \"query\": \"q\"}\n```",
        ] {
            assert_eq!(read_step_text(text), search, "{text}");
        }
        assert_eq!(
            read_step_text(r#"{"name":"answer","args":{"answer":"a"}}"#),
            Some(Step::Answer("a".to_owned()))
        );
        for text in [
            "",
            "no json",
            r#"{"name":"other","query":"q"}"#,
            r#"{"name":"search"}"#,
            r#"{"action":"answer","answer":" "}"#,
        ] {
            assert_eq!(read_step_text(text), None, "{text}");
        }
    }
}
