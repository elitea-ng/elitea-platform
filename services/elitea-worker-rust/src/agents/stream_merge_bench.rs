//! The turn-text merge of `events::merge_stream_value` against the version it
//! replaced (#4899): the reference copy, the property test that the two agree,
//! and the entry points of `benches/stream_merge.rs`.
//!
//! The reference copied the whole text so far for every delta, so a turn cost
//! O(T squared) in copies.

use super::events::{MAX_COMPLETED_CONTENT_BYTES, merge_stream_value};

/// The reference refused a text past the completed-content limit.
#[derive(Debug, Eq, PartialEq)]
pub struct Exhausted;

fn extend_reference(target: &mut String, value: &str) -> Result<(), Exhausted> {
    if target.len().saturating_add(value.len()) > MAX_COMPLETED_CONTENT_BYTES {
        return Err(Exhausted);
    }
    target.push_str(value);
    Ok(())
}

/// The function as it was before #4899: the new text and the delta.
///
/// # Errors
///
/// [`Exhausted`] when the text would pass the completed-content limit.
pub fn merge_reference(
    previous: &str,
    current: String,
    aggregate: bool,
) -> Result<(String, String), Exhausted> {
    if !aggregate {
        let mut accumulated = previous.to_owned();
        extend_reference(&mut accumulated, &current)?;
        return Ok((accumulated, current));
    }
    if previous.is_empty() {
        if current.len() > MAX_COMPLETED_CONTENT_BYTES {
            return Err(Exhausted);
        }
        let delta = current.clone();
        Ok((current, delta))
    } else if let Some(delta) = current.strip_prefix(previous) {
        let delta = delta.to_owned();
        Ok((current, delta))
    } else {
        let mut accumulated = previous.to_owned();
        extend_reference(&mut accumulated, &current)?;
        Ok((accumulated, current))
    }
}

/// What folding one turn cost, counted from the accumulating buffer itself
/// (this crate forbids the unsafe code a counting allocator needs): each
/// allocation is a new buffer or a change of capacity, and its bytes are the
/// capacity then held. The copies of the delta, equal in both versions, are
/// not counted.
#[derive(Debug, Eq, PartialEq)]
pub struct TurnCost {
    /// The turn's final text.
    pub text: String,
    /// The bytes of delta handed to the stream, which the two versions share.
    pub streamed: usize,
    /// Buffers of the accumulating text allocated or grown.
    pub allocations: u64,
    /// Capacity of those buffers, in bytes.
    pub bytes: u64,
}

fn bytes_of(length: usize) -> u64 {
    u64::try_from(length).unwrap_or(u64::MAX)
}

/// A turn of `deltas` through the reference: its text and cost. The reference
/// builds a new buffer of the whole text so far for every delta.
#[must_use]
pub fn run_reference(deltas: &[String]) -> TurnCost {
    let mut cost = TurnCost {
        text: String::new(),
        streamed: 0,
        allocations: 0,
        bytes: 0,
    };
    for delta in deltas {
        let (next, out) = merge_reference(&cost.text, delta.clone(), false).unwrap_or_default();
        cost.streamed += out.len();
        cost.allocations += 1 + u64::from(next.capacity() != cost.text.len());
        cost.bytes += bytes_of(next.capacity());
        cost.text = next;
    }
    cost
}

/// The same turn through the in-place merge.
#[must_use]
pub fn run_in_place(deltas: &[String]) -> TurnCost {
    let mut cost = TurnCost {
        text: String::new(),
        streamed: 0,
        allocations: 0,
        bytes: 0,
    };
    for delta in deltas {
        let capacity = cost.text.capacity();
        let out = merge_stream_value(&mut cost.text, delta.clone(), false).unwrap_or_default();
        cost.streamed += out.len();
        if cost.text.capacity() != capacity {
            cost.allocations += 1;
            cost.bytes += bytes_of(cost.text.capacity());
        }
    }
    cost
}

#[cfg(test)]
mod tests {
    use super::*;

    /// A fixed xorshift stream: the sequences are random-looking and the same
    /// on every run.
    struct Xorshift(u64);

    impl Xorshift {
        fn step(&mut self) -> u64 {
            self.0 ^= self.0 << 13;
            self.0 ^= self.0 >> 7;
            self.0 ^= self.0 << 17;
            self.0
        }

        fn below(&mut self, bound: u64) -> usize {
            usize::try_from(self.step() % bound).expect("small bound")
        }
    }

    /// Partial and aggregate events in a random order, with texts that restate
    /// the text so far, repeat it, or are new, and multibyte characters.
    fn random_current(rng: &mut Xorshift, so_far: &str) -> String {
        const PIECES: [&str; 6] = ["a", "ab", "\u{e9}", "\u{1f600}", "x y", ""];
        match rng.below(4) {
            0 => format!("{so_far}{}", PIECES[rng.below(6)]),
            1 => so_far.to_owned(),
            _ => PIECES[rng.below(6)].repeat(1 + rng.below(3)),
        }
    }

    #[test]
    fn in_place_merge_equals_the_reference_for_random_sequences() {
        let mut rng = Xorshift(0x9E37_79B9_7F4A_7C15);
        for _ in 0..2_000 {
            let mut old_text = String::new();
            let mut new_text = String::new();
            for _ in 0..=rng.below(12) {
                let aggregate = rng.below(3) == 0;
                let current = random_current(&mut rng, &old_text);
                let old = merge_reference(&old_text, current.clone(), aggregate);
                let new = merge_stream_value(&mut new_text, current, aggregate);
                match (old, new) {
                    (Ok((next, delta)), Ok(new_delta)) => {
                        assert_eq!(delta, new_delta);
                        assert_eq!(next, new_text);
                        old_text = next;
                    }
                    (Err(Exhausted), Err(_)) => assert_eq!(old_text, new_text),
                    (old, new) => panic!(
                        "the merges disagree: reference ok={}, in place ok={}",
                        old.is_ok(),
                        new.is_ok()
                    ),
                }
            }
        }
    }

    #[test]
    fn the_completed_content_limit_holds_for_both_and_leaves_the_text_unchanged() {
        let limit = MAX_COMPLETED_CONTENT_BYTES;
        let mut text = "a".repeat(limit - 1);
        let before = text.clone();
        assert!(merge_stream_value(&mut text, "bb".to_owned(), false).is_err());
        assert_eq!(text, before, "a refused delta leaves the text as it was");
        assert!(merge_reference(&before, "bb".to_owned(), false).is_err());
        let delta = merge_stream_value(&mut text, "b".to_owned(), false).expect("fits exactly");
        assert_eq!((delta.as_str(), text.len()), ("b", limit));
        // An aggregate first event over the limit is refused by both.
        let mut empty = String::new();
        assert!(merge_stream_value(&mut empty, "c".repeat(limit + 1), true).is_err());
        assert_eq!(empty, "");
        assert!(merge_reference("", "c".repeat(limit + 1), true).is_err());
    }

    #[test]
    fn a_long_turn_of_small_deltas_has_the_same_text_and_stream() {
        let deltas: Vec<String> = (0..2_000)
            .map(|index| format!("w{index:04} \u{e9}"))
            .collect();
        let (old, new) = (run_reference(&deltas), run_in_place(&deltas));
        println!(
            "2000 deltas: reference {} buffer allocations, {} bytes; in place {} allocations, {} bytes",
            old.allocations, old.bytes, new.allocations, new.bytes
        );
        assert_eq!((&old.text, old.streamed), (&new.text, new.streamed));
        assert!(
            new.allocations * 20 < old.allocations,
            "the in-place merge grows its buffer a few dozen times, not once per delta"
        );
    }
}
