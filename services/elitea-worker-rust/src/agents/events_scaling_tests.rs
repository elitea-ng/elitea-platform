//! How the cost of streamed text grows with the number of tokens (#4883).
//!
//! `merge_stream_value` returns a new `String` that holds the whole text so
//! far, and its caller replaces the accumulated text with it, so every token
//! copies the text streamed before it. The test counts these copies, not
//! seconds: a copy is a token after which the buffer of the accumulated text
//! is another allocation (the new one is built while the old one is alive, so
//! the two addresses differ). An accumulator that appends in place moves its
//! buffer only when it grows, about `log2` of the text size times.

use super::ContinuationOverlap;

const TOKEN: &str = "token-8 ";

/// Streams `tokens` partial events through the accumulator and returns how
/// many of them moved its buffer.
fn buffer_moves(tokens: usize) -> usize {
    let mut overlap = ContinuationOverlap::new(String::new());
    let mut moves = 0;
    for _ in 0..tokens {
        let before = overlap.raw_content.as_ptr();
        overlap
            .project(TOKEN.to_owned(), false, false)
            .expect("a partial event is projected");
        if overlap.raw_content.as_ptr() != before {
            moves += 1;
        }
    }
    moves
}

/// The bound: the buffer moves when it grows. Doubling needs `log2` of the
/// final size, plus a few for the first small sizes.
fn allowed_moves(tokens: usize) -> usize {
    let bytes = tokens * TOKEN.len();
    2 * bytes.ilog2() as usize + 10
}

/// Expected to fail until #4899 stops copying the whole turn text per delta
/// (and so is `should_panic`: when the fix lands the test fails and says the
/// mark must go).
#[test]
#[should_panic(expected = "copies the text streamed before it")]
fn the_accumulated_text_is_not_copied_for_every_token() {
    for tokens in [10, 100, 1_000, 10_000] {
        let moves = buffer_moves(tokens);
        assert!(
            moves <= allowed_moves(tokens),
            "{tokens} tokens: {moves} of them moved the buffer (allowed {}): every token copies the text streamed before it",
            allowed_moves(tokens)
        );
    }
}
