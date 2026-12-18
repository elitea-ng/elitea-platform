//! Reading one file of a checkout on demand: the reader Inventory Ask built
//! for #3974, shared with `DeepWiki`'s `read_source` (#3994 L1) so there is
//! one reader, not two.
//!
//! What it guarantees, whichever engine calls it:
//!
//! * **A path stays in the tree.** [`normalize`] refuses an empty path, `..`,
//!   `.`, a `.git` first component, a NUL and a backslash; what it returns is
//!   the key the checkout lists the file under.
//! * **A regular file, never a link.** [`read_text`] checks the entry and
//!   every folder above it at the moment it reads it (the clone already
//!   checked out no link outside the tree; this is the second check).
//! * **Text only, bounded.** At most `max` bytes are read; a NUL in the first
//!   [`BINARY_PROBE`] bytes refuses the file as binary.
//! * **Bounded answers.** [`numbered`] numbers lines and stops before an
//!   answer passes its byte limit; [`window`] validates a requested range.
//!
//! Nothing here stores or logs file text: the caller hands it to the model
//! or the reader and drops it.

use elitea_engine_core::errors::{EngineError, ErrorType};
use std::io::Read as _;
use std::path::Path;

/// How much of a file is looked at for a NUL byte (a binary file).
pub const BINARY_PROBE: usize = 8 * 1024;

fn value_error(message: impl Into<String>) -> EngineError {
    EngineError::new(ErrorType::Value, message.into())
}

fn not_found(message: impl Into<String>) -> EngineError {
    EngineError::new(ErrorType::FileNotFound, message.into())
}

/// A path as the checkout keys it, or `None` for one that cannot name a
/// file of the tree (empty, `..`, `.`, `.git`, a NUL or a backslash).
#[must_use]
pub fn normalize(path: &str) -> Option<String> {
    let mut trimmed = path.trim();
    while let Some(rest) = trimmed.strip_prefix("./") {
        trimmed = rest;
    }
    let trimmed = trimmed.trim_start_matches('/');
    if trimmed.is_empty() || trimmed.contains(['\0', '\\']) {
        return None;
    }
    let parts: Vec<&str> = trimmed.split('/').filter(|part| !part.is_empty()).collect();
    if parts.is_empty()
        || parts.iter().any(|part| matches!(*part, ".." | "."))
        || parts.first() == Some(&".git")
    {
        return None;
    }
    Some(parts.join("/"))
}

/// `path:12` or `path:12-30` as `(path, 12, Some(30))`: the form a citation
/// prints, which a model may pass back as the path.
#[must_use]
pub fn split_line_suffix(path: &str) -> Option<(&str, usize, Option<usize>)> {
    let (head, tail) = path.rsplit_once(':')?;
    let (start, end) = match tail.split_once('-') {
        Some((start, end)) => (start.parse().ok()?, Some(end.parse().ok()?)),
        None => (tail.parse().ok()?, None),
    };
    (!head.is_empty()).then_some((head, start, end))
}

/// `text` cut to at most `bytes`, at a character boundary.
#[must_use]
pub fn cut(text: &str, bytes: usize) -> &str {
    if text.len() <= bytes {
        return text;
    }
    let mut end = bytes;
    while !text.is_char_boundary(end) {
        end -= 1;
    }
    &text[..end]
}

/// A file's text (at most `max` bytes of it) and whether it was cut.
///
/// # Errors
///
/// `FileNotFound` for a missing entry or one that is not a regular file;
/// `Value` for a binary file.
pub fn read_text(root: &Path, key: &str, max: u64) -> Result<(String, bool), EngineError> {
    let path = root.join(key);
    let unreadable =
        |error: &std::io::Error| not_found(format!("'{key}' cannot be read: {}", error.kind()));
    // Every folder on the way is a real folder: a link among them would
    // lead the read out of the tree however its last component looks.
    let mut folder = root.to_path_buf();
    let parts: Vec<&str> = key.split('/').collect();
    for part in &parts[..parts.len().saturating_sub(1)] {
        folder.push(part);
        let metadata = std::fs::symlink_metadata(&folder).map_err(|e| unreadable(&e))?;
        if !metadata.file_type().is_dir() {
            return Err(not_found(format!("'{key}' is not a file of the tree")));
        }
    }
    // A regular file, never a link (the listing holds none; this is the
    // second check, at the moment of reading).
    let metadata = std::fs::symlink_metadata(&path).map_err(|e| unreadable(&e))?;
    if !metadata.file_type().is_file() {
        return Err(not_found(format!("'{key}' is not a regular file")));
    }
    let file = std::fs::File::open(&path).map_err(|e| unreadable(&e))?;
    let mut bytes = Vec::new();
    file.take(max)
        .read_to_end(&mut bytes)
        .map_err(|e| unreadable(&e))?;
    if bytes[..bytes.len().min(BINARY_PROBE)].contains(&0) {
        return Err(value_error(format!(
            "'{key}' is a binary file; only text files can be read"
        )));
    }
    Ok((
        String::from_utf8_lossy(&bytes).into_owned(),
        metadata.len() > max,
    ))
}

/// The lines `first..=last` of `text`, numbered, within `max_bytes`: the
/// numbered text and the last line shown.
#[must_use]
pub fn numbered(lines: &[&str], first: usize, last: usize, max_bytes: usize) -> (String, usize) {
    let mut out = String::new();
    let mut shown = first.saturating_sub(1);
    for (index, line) in lines
        .iter()
        .enumerate()
        .take(last)
        .skip(first.saturating_sub(1))
    {
        let number = index + 1;
        let entry = format!("{number:>6}\t{line}\n");
        if out.len() + entry.len() > max_bytes {
            if out.is_empty() {
                // One line longer than the whole answer: its start.
                out.push_str(cut(&entry, max_bytes));
                out.push('\n');
                shown = number;
            }
            break;
        }
        out.push_str(&entry);
        shown = number;
    }
    (out, shown)
}

/// The range `start..=end` of a file of `total` lines, checked: `start`
/// defaults to 1, `end` to the last line and is clamped to it. `cut_file`
/// and `max` say why a start past the end may still be inside the file.
///
/// # Errors
///
/// `Value` for a start past the end or an end before the start.
pub fn window(
    key: &str,
    total: usize,
    start: Option<usize>,
    end: Option<usize>,
    cut_file: bool,
    max: u64,
) -> Result<(usize, usize), EngineError> {
    let first = start.unwrap_or(1).max(1);
    if first > total {
        return Err(value_error(if cut_file {
            format!(
                "line_start {first} is beyond what can be read of '{key}': only its first {max} bytes ({total} lines) are read; the file has more lines"
            )
        } else {
            format!("line_start {first} is past the end of '{key}' ({total} lines)")
        }));
    }
    let last = end.unwrap_or(total).min(total);
    if last < first {
        return Err(value_error(format!(
            "line_end {last} is before line_start {first}"
        )));
    }
    Ok((first, last))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn paths_are_kept_inside_the_tree() {
        assert_eq!(normalize("./src//app.py").as_deref(), Some("src/app.py"));
        assert_eq!(normalize("/src/app.py").as_deref(), Some("src/app.py"));
        for refused in [
            "",
            "  ",
            "../etc/passwd",
            "src/../../x",
            "src/./x",
            ".git/config",
            "a\\b",
            "a\0b",
        ] {
            assert_eq!(normalize(refused), None, "{refused:?}");
        }
    }

    #[test]
    fn a_cited_line_suffix_is_read_as_lines() {
        assert_eq!(
            split_line_suffix("src/app.py:12-30"),
            Some(("src/app.py", 12, Some(30)))
        );
        assert_eq!(
            split_line_suffix("src/app.py:7"),
            Some(("src/app.py", 7, None))
        );
        assert_eq!(split_line_suffix("src/app.py"), None);
        assert_eq!(split_line_suffix("c:x"), None);
    }

    #[test]
    fn numbering_stops_within_the_byte_limit() {
        let lines = ["alpha", "beta", "gamma"];
        let (text, shown) = numbered(&lines, 1, 3, 1024);
        assert_eq!(text, "     1\talpha\n     2\tbeta\n     3\tgamma\n");
        assert_eq!(shown, 3);
        let (text, shown) = numbered(&lines, 2, 3, 15);
        assert_eq!((text.as_str(), shown), ("     2\tbeta\n", 2));
        let long = "x".repeat(100);
        let (text, shown) = numbered(&[long.as_str()], 1, 1, 20);
        assert_eq!(shown, 1);
        assert!(text.len() <= 21, "{text}");
    }

    #[test]
    fn a_window_is_clamped_and_checked() {
        assert_eq!(window("a", 10, None, None, false, 9).ok(), Some((1, 10)));
        assert_eq!(
            window("a", 10, Some(3), Some(99), false, 9).ok(),
            Some((3, 10))
        );
        assert!(window("a", 10, Some(11), None, false, 9).is_err());
        assert!(
            window("a", 10, Some(11), None, true, 9)
                .err()
                .is_some_and(|e| e.message.contains("only its first 9 bytes"))
        );
        assert!(window("a", 10, Some(5), Some(4), false, 9).is_err());
    }

    #[test]
    fn a_binary_or_linked_entry_is_refused() {
        let root = std::env::temp_dir().join(format!("repo-ingest-read-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&root);
        std::fs::create_dir_all(root.join("src")).unwrap();
        std::fs::write(root.join("src/a.txt"), "one\ntwo\n").unwrap();
        std::fs::write(root.join("bin.dat"), [1u8, 0, 2]).unwrap();
        assert_eq!(
            read_text(&root, "src/a.txt", 1024).ok(),
            Some(("one\ntwo\n".to_owned(), false))
        );
        assert_eq!(
            read_text(&root, "src/a.txt", 3).ok(),
            Some(("one".to_owned(), true))
        );
        assert!(read_text(&root, "bin.dat", 1024).is_err_and(|e| e.error_type == ErrorType::Value));
        assert!(
            read_text(&root, "src", 1024).is_err_and(|e| e.error_type == ErrorType::FileNotFound)
        );
        #[cfg(unix)]
        {
            std::os::unix::fs::symlink(root.join("src/a.txt"), root.join("link.txt")).unwrap();
            assert!(read_text(&root, "link.txt", 1024).is_err());
            // A linked folder is not followed either.
            std::os::unix::fs::symlink(root.join("src"), root.join("linked")).unwrap();
            assert!(read_text(&root, "linked/a.txt", 1024).is_err());
        }
        let _ = std::fs::remove_dir_all(&root);
    }
}
