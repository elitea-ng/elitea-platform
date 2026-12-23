//! What the author of a pipeline has to correct (issues #4243 and #4245).
//!
//! A run that ends because its definition is refused, or because the prompt of
//! a node is too large, ends with a registered sentence. The person also needs
//! to know WHICH node or state variable, and why. That is one line of names
//! and sizes from the pipeline's own definition: never a state value, never a
//! rendered prompt, never provider text.
//!
//! The failure is a `Copy` kind by the time its frame is built, so the line
//! waits in a slot keyed by the run's execution id (as
//! [`super::model_detail`] does). It rides after the registered sentence and
//! [`SEPARATOR`]; Main admits exactly that shape
//! (`outputapp.SafeMessageAdmitted`). A line that cannot be read leaves the
//! registered sentence alone.

use std::collections::VecDeque;
use std::sync::{Mutex, OnceLock};

/// What follows the registered sentence, before the line. Main's
/// `PipelineDetailSeparator` is the same text.
pub(crate) const SEPARATOR: &str = "\n\nDetails: ";

/// The most characters of the line. Main's `MaxPipelineDetailRunes` is the
/// same number.
pub(crate) const MAX_DETAIL_CHARS: usize = 300;

/// How many runs may wait for their terminal at once; the oldest is dropped.
const MAX_WAITING_RUNS: usize = 256;

fn registry() -> &'static Mutex<VecDeque<(String, String)>> {
    static REGISTRY: OnceLock<Mutex<VecDeque<(String, String)>>> = OnceLock::new();
    REGISTRY.get_or_init(|| Mutex::new(VecDeque::new()))
}

/// The line as bounded single-line text, or `None` when nothing is left.
fn bounded(raw: &str) -> Option<String> {
    let clean: String = raw.chars().filter(|c| !c.is_control()).collect();
    let kept: String = clean.trim().chars().take(MAX_DETAIL_CHARS).collect();
    // Cut at the bound, the line can end in a space Main refuses.
    let kept = kept.trim_end();
    (!kept.is_empty()).then(|| kept.to_owned())
}

/// Remember what the author of this run's pipeline has to correct.
pub(crate) fn note(execution_id: &str, detail: &str) {
    let Some(detail) = bounded(detail) else {
        return;
    };
    if let Ok(mut waiting) = registry().lock() {
        waiting.retain(|(run, _)| run != execution_id);
        while waiting.len() >= MAX_WAITING_RUNS {
            waiting.pop_front();
        }
        waiting.push_back((execution_id.to_owned(), detail));
    }
}

/// The line noted for this run, removed from the slot.
pub(crate) fn take(execution_id: &str) -> Option<String> {
    let mut waiting = registry().lock().ok()?;
    let at = waiting.iter().position(|(run, _)| run == execution_id)?;
    waiting.remove(at).map(|(_, detail)| detail)
}

/// The registered sentence followed by the line.
pub(crate) fn with_detail(sentence: &str, detail: &str) -> String {
    format!("{sentence}{SEPARATOR}{detail}")
}

/// The line of `message`, when it is `sentence` followed by an admitted line.
pub(crate) fn detail_of<'a>(message: &'a str, sentence: &str) -> Option<&'a str> {
    let detail = message.strip_prefix(sentence)?.strip_prefix(SEPARATOR)?;
    (bounded(detail).as_deref() == Some(detail)).then_some(detail)
}

#[cfg(test)]
mod tests {
    use super::{MAX_DETAIL_CHARS, detail_of, note, take, with_detail};

    #[test]
    fn a_line_is_kept_once_for_its_run_and_bounded() {
        note("pipeline-detail-run", "node \"a\":\n too large ");
        note("pipeline-detail-blank", " \n ");
        assert_eq!(
            take("pipeline-detail-run").as_deref(),
            Some("node \"a\": too large")
        );
        assert_eq!(take("pipeline-detail-run"), None);
        assert_eq!(take("pipeline-detail-blank"), None);
        note("pipeline-detail-long", &"x".repeat(MAX_DETAIL_CHARS + 9));
        assert_eq!(
            take("pipeline-detail-long").map(|line| line.chars().count()),
            Some(MAX_DETAIL_CHARS)
        );
    }

    #[test]
    fn only_a_clean_line_after_the_sentence_is_read_back() {
        let message = with_detail("Stopped.", "node \"a\": too large");
        assert_eq!(
            detail_of(&message, "Stopped."),
            Some("node \"a\": too large")
        );
        for bad in [
            "Stopped.".to_owned(),
            with_detail("Stopped.", " "),
            with_detail("Stopped.", "a\nb"),
            with_detail("Other.", "a"),
            with_detail("Stopped.", &"x".repeat(MAX_DETAIL_CHARS + 1)),
        ] {
            assert_eq!(detail_of(&bad, "Stopped."), None, "{bad:?}");
        }
    }
}
