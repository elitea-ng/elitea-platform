//! A tool result that carries an image (`read_file` on a PNG, JPEG, WebP or
//! GIF when the model can see images).
//!
//! The result is one flat JSON object, so it travels through every tool
//! path as any other (the local session, the cloud executor's runner):
//!
//! ```json
//! {"kind":"image","path":"docs/diagram.png","mime":"image/png",
//!  "bytes":48211,"width":1280,"height":720,"image_base64":"iVBORw0..."}
//! ```
//!
//! Chat completions' tool messages are text-only, so the model adapter
//! sends the object without `image_base64` as the tool message and the
//! image itself as a following user message. Everything else that reads a
//! tool result (the thread history, the commit, the session store, the
//! context accounting) must leave the base64 out: [`without_image`] and
//! [`TOKEN_ESTIMATE`] are for them.

use std::borrow::Cow;

use base64::Engine as _;
use serde_json::{Map, Value};

/// The member holding the image's bytes, standard base64.
pub const IMAGE_FIELD: &str = "image_base64";
/// The `kind` of an image result.
pub const IMAGE_KIND: &str = "image";
/// What one image costs a request, whatever its bytes: providers bill an
/// image by its dimensions (a few hundred to ~1.6k tokens at the 2048 px
/// longest side the tools allow), not by its size.
pub const TOKEN_ESTIMATE: u64 = 1_600;

/// The most bytes of one image a file read hands the model (#4229): the
/// per-image cap of the cloud model clients (`MAX_INLINE_IMAGE_BYTES`, the
/// size an attached image may have), so `read_file` and attachments agree. An
/// image of this size is about 342 KB as base64; it fits every cap on its way
/// (the tool result carries no size cap of its own, the bytes are removed
/// before events and stored history, and a request with
/// [`MAX_IMAGES_IN_REQUEST`] of them is far under the 8 MiB request body
/// limit). The request estimate counts an inline image once, not by its bytes.
pub const MAX_READ_IMAGE_BYTES: usize = 256 * 1024;
/// The most images of a conversation a model request carries as pixels. An
/// image costs about [`TOKEN_ESTIMATE`] tokens every time the request is sent
/// again, so the newest ones are sent and an older one is replaced by its
/// description (the file can be read again).
pub const MAX_IMAGES_IN_REQUEST: usize = 2;

/// The media type of `bytes` by its content (never by a name): the four
/// formats every model provider takes as an image.
#[must_use]
pub fn sniff_media_type(bytes: &[u8]) -> Option<&'static str> {
    if bytes.starts_with(&[0x89, b'P', b'N', b'G', 0x0D, 0x0A, 0x1A, 0x0A]) {
        Some("image/png")
    } else if bytes.starts_with(&[0xFF, 0xD8, 0xFF]) {
        Some("image/jpeg")
    } else if bytes.starts_with(b"GIF87a") || bytes.starts_with(b"GIF89a") {
        Some("image/gif")
    } else if bytes.len() >= 12 && bytes.starts_with(b"RIFF") && bytes[8..12] == *b"WEBP" {
        Some("image/webp")
    } else {
        None
    }
}

/// An image result for `bytes` read from `path`; `mime` is what
/// [`sniff_media_type`] found.
#[must_use]
pub fn image_result(path: &str, mime: &str, bytes: &[u8]) -> Value {
    let mut result = Map::new();
    result.insert("kind".to_owned(), Value::from(IMAGE_KIND));
    result.insert("path".to_owned(), Value::from(path));
    result.insert("mime".to_owned(), Value::from(mime));
    result.insert("bytes".to_owned(), Value::from(bytes.len()));
    result.insert(
        IMAGE_FIELD.to_owned(),
        Value::from(base64::engine::general_purpose::STANDARD.encode(bytes)),
    );
    Value::Object(result)
}

/// Whether `value` is an image result that still carries its bytes.
#[must_use]
pub fn carries_image(value: &Value) -> bool {
    is_image_result(value)
}

/// An image taken out of a tool result.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ToolImage {
    pub mime: String,
    pub base64: String,
}

fn is_image_result(value: &Value) -> bool {
    value.get("kind").and_then(Value::as_str) == Some(IMAGE_KIND)
        && value.get(IMAGE_FIELD).is_some_and(Value::is_string)
}

/// Take the image out of `result`, leaving the rest (its metadata) in place;
/// `None`, and `result` untouched, when it is not an image result.
pub fn take_image(result: &mut Value) -> Option<ToolImage> {
    if !is_image_result(result) {
        return None;
    }
    let mime = result.get("mime").and_then(Value::as_str)?.to_owned();
    let Value::String(base64) = result.as_object_mut()?.remove(IMAGE_FIELD)? else {
        return None;
    };
    Some(ToolImage { mime, base64 })
}

/// `result` without its image bytes (borrowed when it has none).
#[must_use]
pub fn without_image(result: &Value) -> Cow<'_, Value> {
    if !is_image_result(result) {
        return Cow::Borrowed(result);
    }
    let mut copy = result.clone();
    if let Some(map) = copy.as_object_mut() {
        map.remove(IMAGE_FIELD);
    }
    Cow::Owned(copy)
}

#[cfg(test)]
mod tests {
    use serde_json::json;

    use super::*;

    fn image() -> Value {
        json!({"kind": "image", "mime": "image/png", "bytes": 3, "image_base64": "AAEC"})
    }

    #[test]
    fn the_image_is_taken_out_and_the_metadata_stays() {
        let mut result = image();
        let taken = take_image(&mut result).expect("an image");
        assert_eq!(taken.mime, "image/png");
        assert_eq!(taken.base64, "AAEC");
        assert!(result.get(IMAGE_FIELD).is_none());
        assert_eq!(result["bytes"], 3);
    }

    #[test]
    fn the_type_is_read_from_the_content() {
        let png = [0x89, b'P', b'N', b'G', 0x0D, 0x0A, 0x1A, 0x0A, 0];
        assert_eq!(sniff_media_type(&png), Some("image/png"));
        assert_eq!(
            sniff_media_type(&[0xFF, 0xD8, 0xFF, 0xE0]),
            Some("image/jpeg")
        );
        assert_eq!(sniff_media_type(b"GIF89a.."), Some("image/gif"));
        assert_eq!(
            sniff_media_type(b"RIFF\0\0\0\0WEBPVP8 "),
            Some("image/webp")
        );
        // A PDF, text, a RIFF that is not WebP and an empty file are none.
        assert_eq!(sniff_media_type(b"%PDF-1.7"), None);
        assert_eq!(sniff_media_type(b"RIFF\0\0\0\0WAVEfmt "), None);
        assert_eq!(sniff_media_type(b""), None);
    }

    #[test]
    fn a_built_result_is_an_image_result_and_loses_its_bytes_on_show() {
        let result = image_result("/b/n.png", "image/png", &[1, 2, 3]);
        assert!(carries_image(&result));
        assert_eq!(result["bytes"], 3);
        assert_eq!(result["path"], "/b/n.png");
        let shown = without_image(&result);
        assert!(!carries_image(&shown));
        assert_eq!(shown["mime"], "image/png");
    }

    #[test]
    fn other_results_are_left_alone() {
        let mut text = json!({"kind": "text", "image_base64": "AAEC"});
        assert!(take_image(&mut text).is_none());
        assert!(text.get(IMAGE_FIELD).is_some());
        assert!(matches!(without_image(&text), Cow::Borrowed(_)));
        assert!(without_image(&image()).get(IMAGE_FIELD).is_none());
    }
}
