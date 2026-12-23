//! `read_file` of a file that is not text (#4229, #4087 follow-up).
//!
//! Main's artifact read serves a file's TEXT: a binary file is refused as
//! "empty or not text", and a file past its 800 KB byte ceiling is refused
//! unread. Both refusals come only AFTER Main authorized the read (the
//! project, the actor's bucket access list, the system-bucket and workspace
//! rules), so what this module does next, fetching the same object's bytes
//! through the Office host, reads nothing the caller was refused:
//!
//! * an image (PNG, JPEG, GIF, WebP, by its CONTENT, not its name) becomes an
//!   image result ([`crate::image_result`]) when the run's model can see
//!   images, and a sentence naming the reason when it cannot;
//! * a PDF or an Office document is read as text by the platform's document
//!   extractor (the sidecar the attachment path already uses) and served the
//!   way a text file is, with the same line range and the same size refusal;
//! * anything else is refused in a sentence that says what is supported.
//!
//! Every outcome is a tool RESULT, never an error that ends the turn.

use serde_json::Value;

use crate::image_result;
use crate::platform::{ArtifactReadOutcome, ArtifactReadRequest};
use crate::toolkits::families::office_host::{
    MAX_OFFICE_OBJECT_BYTES, OfficeFailure, OfficeHostError, SharedOfficeToolHost,
    TextExtractionFailure,
};

use super::ArtifactToolAuthority;
use super::tools::{empty_range_text, line_range, over_limit_value};

/// Main's own character cap on one read (`maxRuntimeArtifactReadChars`),
/// applied to a document's extracted text the way it is to a text file's.
const MAX_DOCUMENT_CHARS: u64 = 200_000;

/// The image types a model provider takes, by extension.
const IMAGE_EXTENSIONS: [&str; 5] = ["png", "jpg", "jpeg", "gif", "webp"];

/// The document types the platform's reader takes and Main's text read never
/// can (it is not UTF-8).
const DOCUMENT_EXTENSIONS: [&str; 7] = ["pdf", "doc", "docx", "xls", "xlsx", "ppt", "pptx"];

fn extension(name: &str) -> Option<String> {
    let (_, extension) = name.rsplit_once('.')?;
    (!extension.is_empty() && !extension.contains('/')).then(|| extension.to_ascii_lowercase())
}

fn is_image_name(name: &str) -> bool {
    extension(name).is_some_and(|extension| IMAGE_EXTENSIONS.contains(&extension.as_str()))
}

/// Whether the file's name says it is a kind Main's text read cannot serve
/// whatever its size: an image or a PDF or Office document. A large text file
/// is not, and keeps its own refusal.
pub(super) fn is_binary_name(name: &str) -> bool {
    is_image_name(name)
        || extension(name)
            .is_some_and(|extension| DOCUMENT_EXTENSIONS.contains(&extension.as_str()))
}

fn refused(text: impl Into<String>) -> Value {
    Value::String(format!("Could not read the file: {}", text.into()))
}

fn office_failure_text(error: &OfficeHostError) -> &'static str {
    match error.kind() {
        OfficeFailure::NotFound => "no such file or bucket. Check the name with list_files.",
        OfficeFailure::AccessRefused => {
            "this conversation is not allowed to read it. Do not retry; tell the user."
        }
        OfficeFailure::TooLarge => "it is larger than this platform reads.",
        _ => "the platform could not be reached. Tell the user it did not happen.",
    }
}

fn extraction_failure_text(failure: TextExtractionFailure) -> &'static str {
    match failure {
        TextExtractionFailure::NoExtractor => {
            "this deployment has no document reader, so the text of this kind of file cannot be read."
        }
        TextExtractionFailure::Unsupported => {
            "this file type is not supported. A text file, a PDF, a Word, Excel or PowerPoint document, or a PNG, JPEG, GIF or WebP image can be read."
        }
        TextExtractionFailure::Unreadable => {
            "the document could not be read: it is encrypted, damaged, or holds no text (a scan has no text; ask the user for a text version)."
        }
        TextExtractionFailure::TooLarge => {
            "the document is over a limit of the document reader (its size, page count or text). Ask the user for a smaller part of it."
        }
        TextExtractionFailure::TimedOut => {
            "reading the document took longer than the document reader allows."
        }
        TextExtractionFailure::Unreachable => {
            "the document reader could not be reached. Tell the user it did not happen."
        }
    }
}

/// The answer to a `read_file` of a file Main could not serve as text.
pub(super) async fn answer(
    authority: &ArtifactToolAuthority,
    request: &ArtifactReadRequest,
) -> Value {
    let Some(office) = authority.office() else {
        return refused(
            "the file is empty or not text, and this runtime has no reader for other file types.",
        );
    };
    let path = format!("/{}/{}", request.bucket, request.name);
    if is_image_name(&request.name) {
        return image(authority, office, request, &path).await;
    }
    match office.can_read_text(&request.name) {
        Ok(()) => document(office, request).await,
        Err(failure) => {
            // A name that says nothing: the content may still be an image.
            if matches!(failure, TextExtractionFailure::Unsupported) {
                return unnamed(authority, office, request, &path).await;
            }
            refused(extraction_failure_text(failure))
        }
    }
}

fn no_vision(path: &str) -> Value {
    refused(format!(
        "{path} is an image and the model of this run cannot see images, so it cannot be shown. Tell the user to use a model that accepts images, or to describe the image."
    ))
}

fn too_large_image(path: &str, size: u64) -> Value {
    refused(format!(
        "{path} is an image of {size} bytes, over the {} bytes this runtime shows a model. Ask the user for a smaller image.",
        image_result::MAX_READ_IMAGE_BYTES
    ))
}

async fn image(
    authority: &ArtifactToolAuthority,
    office: &SharedOfficeToolHost,
    request: &ArtifactReadRequest,
    path: &str,
) -> Value {
    // The reason is named before anything is downloaded.
    if !authority.accepts_images() {
        return no_vision(path);
    }
    let limit = image_result::MAX_READ_IMAGE_BYTES as u64;
    if let Ok(Some(size)) = office.object_size(&request.bucket, &request.name).await
        && size > limit
    {
        return too_large_image(path, size);
    }
    match office
        .read_object(&request.bucket, &request.name, limit)
        .await
    {
        Ok(bytes) => from_bytes(path, &request.name, &bytes),
        Err(error) if matches!(error.kind(), OfficeFailure::TooLarge) => refused(format!(
            "{path} is over the {limit} bytes this runtime shows a model. Ask the user for a smaller image."
        )),
        Err(error) => refused(office_failure_text(&error)),
    }
}

/// An image result from the bytes, by the CONTENT's type: a name that says
/// `.png` over a PDF, or over text, is not shown as an image.
fn from_bytes(path: &str, name: &str, bytes: &[u8]) -> Value {
    if bytes.is_empty() {
        return refused(format!("{path} is empty."));
    }
    if bytes.len() > image_result::MAX_READ_IMAGE_BYTES {
        return too_large_image(path, bytes.len() as u64);
    }
    match image_result::sniff_media_type(bytes) {
        Some(mime) => image_result::image_result(path, mime, bytes),
        None => refused(format!(
            "{path} is not a PNG, JPEG, GIF or WebP image, whatever its name ({name}) says. Its content is not text either, so it cannot be read."
        )),
    }
}

/// A file whose name is no known kind (no extension, or one the reader does
/// not take): small enough to be an image, it is looked at by its content.
async fn unnamed(
    authority: &ArtifactToolAuthority,
    office: &SharedOfficeToolHost,
    request: &ArtifactReadRequest,
    path: &str,
) -> Value {
    let limit = image_result::MAX_READ_IMAGE_BYTES as u64;
    let unreadable = || {
        refused(format!(
            "{path} is not text, and its name is not a supported file type. A text file, a PDF, a Word, Excel or PowerPoint document, or a PNG, JPEG, GIF or WebP image can be read."
        ))
    };
    match office.object_size(&request.bucket, &request.name).await {
        Ok(Some(size)) if size > limit => return unreadable(),
        Err(error) => return refused(office_failure_text(&error)),
        _ => {}
    }
    let bytes = match office
        .read_object(&request.bucket, &request.name, limit)
        .await
    {
        Ok(bytes) => bytes,
        Err(error) if matches!(error.kind(), OfficeFailure::TooLarge) => return unreadable(),
        Err(error) => return refused(office_failure_text(&error)),
    };
    if image_result::sniff_media_type(&bytes).is_none() {
        return unreadable();
    }
    if !authority.accepts_images() {
        return no_vision(path);
    }
    from_bytes(path, &request.name, &bytes)
}

async fn document(office: &SharedOfficeToolHost, request: &ArtifactReadRequest) -> Value {
    match office.object_size(&request.bucket, &request.name).await {
        Ok(Some(size)) if size > MAX_OFFICE_OBJECT_BYTES => {
            return refused(format!(
                "the document is {size} bytes, over the {MAX_OFFICE_OBJECT_BYTES} bytes the document reader takes."
            ));
        }
        Err(error) => return refused(office_failure_text(&error)),
        _ => {}
    }
    let bytes = match office
        .read_object(&request.bucket, &request.name, MAX_OFFICE_OBJECT_BYTES)
        .await
    {
        Ok(bytes) => bytes,
        Err(error) => return refused(office_failure_text(&error)),
    };
    let byte_length = bytes.len() as u64;
    let text = match office.extract_text(&request.name, bytes).await {
        Ok(text) => text,
        Err(failure) => return refused(extraction_failure_text(failure)),
    };
    if text.trim().is_empty() {
        return refused(
            "the document holds no text to read. A scanned document is pictures of pages; this runtime cannot read pictures of text. Tell the user and ask for a text version.",
        );
    }
    let total_lines = text.lines().count() as u64;
    let characters = text.chars().count() as u64;
    let served = if request.is_ranged() {
        line_range(&text, request.start_line, request.end_line)
    } else {
        text
    };
    let served_characters = served.chars().count() as u64;
    let outcome = ArtifactReadOutcome {
        name: request.name.clone(),
        media_type: String::new(),
        byte_length,
        char_length: characters,
        total_lines,
        max_chars: MAX_DOCUMENT_CHARS,
        over_limit: served_characters > MAX_DOCUMENT_CHARS,
        content: String::new(),
    };
    if outcome.over_limit {
        return over_limit_value(&outcome, request);
    }
    if request.is_ranged() && served.is_empty() {
        return refused(empty_range_text(&outcome));
    }
    // Said before the content: this is the document's text, as the reader
    // extracted it, not the document.
    Value::String(format!(
        "[text extracted from {}; layout, tables' shape and pictures are not included]\n{served}",
        request.name
    ))
}
