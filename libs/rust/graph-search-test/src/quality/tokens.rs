//! Token counts for the context budget. The count is cl100k, as the
//! product's chunkers count; the chat model has its own tokenizer, so the
//! budget is the same for every variant but not exact for the model.

use std::sync::LazyLock;
use tiktoken_rs::CoreBPE;

static CL100K: LazyLock<Result<CoreBPE, String>> =
    LazyLock::new(|| tiktoken_rs::cl100k_base().map_err(|e| e.to_string()));

/// The tokens of `text`. A text counts by its characters (a quarter each)
/// when the encoding cannot be built, which the first call of a run reports.
#[must_use]
pub fn count(text: &str) -> usize {
    match &*CL100K {
        Ok(bpe) => bpe.encode_ordinary(text).len(),
        Err(_) => text.chars().count().div_ceil(4),
    }
}

/// Whether the encoding is there.
///
/// # Errors
/// The encoding's own message.
pub fn check() -> Result<(), String> {
    CL100K.as_ref().map(|_| ()).map_err(Clone::clone)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_text_has_tokens() {
        check().expect("cl100k");
        assert!(count("one two three four five") >= 5);
        assert_eq!(count(""), 0);
    }
}
