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
}
