//! The text of a file: which kinds are read, the document reader of the host,
//! and the cap on what one answer holds.

use adk_core::{AdkError, ErrorCategory, ErrorComponent};
use serde_json::Value;

use crate::toolkits::families::office_host::{
    OfficeToolHost, SharedOfficeToolHost, TextExtractionFailure,
};
use crate::toolkits::families::vcs_text::{guard_text_read, requested_label, slice_lines};

/// The largest file whose text is read.
pub(in crate::toolkits) const MAX_READ_BYTES: usize = 20 * 1_024 * 1_024;

pub(in crate::toolkits::families) const UNSUPPORTED_BLOCKED: &str = "Not supported type of files entered. Supported types are TXT, DOCX, PDF, PPTX, XLSX and XLS only.";

/// The extensions `read_document` refuses before it downloads anything (the
/// SDK's deny list of executables and compiled binaries).
const BLOCKED_EXTENSIONS: &[&str] = &[
    "exe", "dll", "com", "scr", "cpl", "sys", "drv", "msi", "msix", "bin", "so", "dylib", "o", "a",
    "lib", "obj", "elf", "out", "app", "dmg", "pkg", "deb", "rpm", "apk", "run", "class", "pyc",
    "pyo",
];

pub(in crate::toolkits::families) fn is_blocked_binary(path: &str) -> bool {
    let name = path.rsplit('/').next().unwrap_or(path);
    name.rsplit_once('.')
        .filter(|(stem, _)| !stem.is_empty())
        .is_some_and(|(_, extension)| {
            let extension = extension.to_ascii_lowercase();
            BLOCKED_EXTENSIONS.contains(&extension.as_str())
        })
}

pub(in crate::toolkits::families) fn refusal(
    code: &'static str,
    message: &'static str,
) -> AdkError {
    AdkError::new(
        ErrorComponent::Tool,
        ErrorCategory::InvalidInput,
        code,
        message,
    )
}

/// Why a document could not be turned into text, one sentence per cause.
const fn failure_parts(
    failure: TextExtractionFailure,
) -> (ErrorCategory, &'static str, &'static str) {
    match failure {
        TextExtractionFailure::NoExtractor => (
            ErrorCategory::Unsupported,
            "sharepoint.file.no_reader",
            "this runtime lends no document reader for this kind of file, so its text cannot be read",
        ),
        TextExtractionFailure::Unsupported => (
            ErrorCategory::InvalidInput,
            "sharepoint.file.unsupported",
            "the file type is not supported: documents (PDF, DOCX, XLSX, PPTX, DOC, XLS, PPT), text files (TXT, MD, CSV, JSON, HTML, XML) and common code files are read; images, archives (ZIP, RAR), media (MP4, MP3) and executables are not",
        ),
        TextExtractionFailure::Unreadable => (
            ErrorCategory::InvalidInput,
            "sharepoint.file.unreadable",
            "the file could not be read: it is encrypted, damaged, or holds no text",
        ),
        TextExtractionFailure::TooLarge => (
            ErrorCategory::InvalidInput,
            "sharepoint.file.reader_limit",
            "the file is over a limit of the document reader (its size, page count or text)",
        ),
        TextExtractionFailure::TimedOut => (
            ErrorCategory::Timeout,
            "sharepoint.file.reader_timeout",
            "reading the file took longer than the document reader allows",
        ),
        TextExtractionFailure::Unreachable => (
            ErrorCategory::Unavailable,
            "sharepoint.file.reader_unreachable",
            "the document reader could not be reached",
        ),
    }
}

pub(in crate::toolkits::families) fn text_failure(failure: TextExtractionFailure) -> AdkError {
    let (category, code, message) = failure_parts(failure);
    AdkError::new(ErrorComponent::Tool, category, code, message)
}

/// The host a text read needs, and a file it can read, BEFORE any byte is
/// downloaded: the reader exists, and the file's kind (by its name) is one it
/// reads.
pub(in crate::toolkits::families) fn check_readable(
    host: &SharedOfficeToolHost,
    name: &str,
) -> Result<(), AdkError> {
    OfficeToolHost::can_read_text(host.as_ref(), name).map_err(text_failure)
}

/// [`check_readable`] as the sentence of a refusal, for a caller that checks
/// from inside the client; `None` when the file can be read.
pub(in crate::toolkits::families) fn unreadable_reason(
    host: Option<&SharedOfficeToolHost>,
    name: &str,
) -> Option<&'static str> {
    let failure = match host {
        None => TextExtractionFailure::NoExtractor,
        Some(host) => OfficeToolHost::can_read_text(host.as_ref(), name).err()?,
    };
    Some(failure_parts(failure).2)
}

/// The file name at the end of a path (an address of a file, whatever its
/// form).
pub(in crate::toolkits::families) fn file_name_of(path: &str) -> &str {
    path.rsplit('/').next().unwrap_or(path)
}

pub(in crate::toolkits::families) fn reader_host(
    host: Option<&SharedOfficeToolHost>,
) -> Result<&SharedOfficeToolHost, AdkError> {
    host.ok_or_else(|| text_failure(TextExtractionFailure::NoExtractor))
}

pub(in crate::toolkits::families) async fn extract(
    host: &SharedOfficeToolHost,
    name: &str,
    bytes: Vec<u8>,
) -> Result<String, AdkError> {
    OfficeToolHost::extract_text(host.as_ref(), name, bytes)
        .await
        .map_err(text_failure)
}

/// A line slice and the read limit, as the SDK's `bound_read_result`: the
/// text, or the guidance object when it is over the limit. An empty range is
/// an error that names the file's line count, never an empty answer.
pub(in crate::toolkits::families) fn bound_text(
    full: &str,
    path: &str,
    start_line: Option<usize>,
    end_line: Option<usize>,
) -> Result<Value, AdkError> {
    if let (Some(start), Some(end)) = (start_line, end_line)
        && end < start
    {
        return Err(refusal(
            "sharepoint.read.range_inverted",
            "the line range is inverted: end_line is before start_line",
        ));
    }
    let content = slice_lines(full, start_line, end_line);
    if content.is_empty() && !full.is_empty() && (start_line.is_some() || end_line.is_some()) {
        return Err(refusal(
            "sharepoint.read.range_empty",
            "the requested line range is empty: start_line is past the end of the file",
        ));
    }
    let requested = requested_label(start_line, end_line);
    Ok(guard_text_read(content, path, &requested, full))
}
