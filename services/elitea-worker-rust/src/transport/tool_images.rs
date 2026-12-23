//! Images a tool returned, shown to the model (#4229).
//!
//! A tool that reads a picture (`read_file` of a PNG) answers an image result
//! ([`elitea_agent_runtime::image_result`]): a small JSON object with the
//! picture's bytes in `image_base64`. Chat completions' tool messages are
//! text-only, so each model request is rewritten here, at the one place both
//! model clients build their body from:
//!
//! * the tool message keeps the object WITHOUT the bytes (what the file is,
//!   its type and size), so the request, the context estimate and everything
//!   stored from the tool result carry no base64;
//! * the picture itself follows the tool messages as one user message with
//!   an image part, the part both clients already render for an attached
//!   image;
//! * only the newest [`MAX_IMAGES_IN_REQUEST`] pictures are sent. An image
//!   costs tokens every time the request goes out again, so an older one is
//!   described as "no longer shown" and the model reads the file again if it
//!   needs it.
//!
//! [`for_provider`] does that for a request that is about to be sent, and puts
//! every transparent picture of it on white (#4087): an attachment, a picture
//! a tool read, one a document tool or the index asks about. Only the copy
//! for the model changes.
//!
//! A picture a provider would refuse (another type, over the per-image cap) is
//! never sent: its tool message says so, instead of failing the request.

use std::borrow::Cow;
use std::collections::HashSet;

use adk_rust::{Content, LlmRequest, Part};
use base64::Engine as _;
use base64::engine::general_purpose::STANDARD as BASE64_STANDARD;
use bytes::Bytes;
use elitea_agent_runtime::image_result::{self, MAX_IMAGES_IN_REQUEST};
use serde_json::Value;

use super::openai_compatible_facade::MAX_INLINE_IMAGE_BYTES;
use crate::indexing::image_fit;

const SENDABLE_TYPES: [&str; 4] = ["image/png", "image/jpeg", "image/gif", "image/webp"];

fn is_tool_role(content: &Content) -> bool {
    matches!(content.role.as_str(), "function" | "tool")
}

fn image_part(part: &Part) -> bool {
    matches!(
        part,
        Part::FunctionResponse { function_response, .. }
            if image_result::carries_image(&function_response.response)
    )
}

/// `request` as a provider is to read it: the tool images [`rendered`], and
/// every transparent picture on white. Both model clients call it once, before
/// they build the body of a request they send.
pub(super) async fn for_provider(request: LlmRequest) -> LlmRequest {
    let mut request = match rendered(&request) {
        Cow::Owned(rendered) => rendered,
        Cow::Borrowed(_) => request,
    };
    for part in request
        .contents
        .iter_mut()
        .flat_map(|content| &mut content.parts)
    {
        // Another type, or one over the cap, is refused by the client itself.
        if let Part::InlineData {
            mime_type, data, ..
        } = part
            && data.len() <= MAX_INLINE_IMAGE_BYTES
            && SENDABLE_TYPES.contains(&mime_type.as_str())
            && let Some(flat) =
                image_fit::on_white(Bytes::copy_from_slice(data), MAX_INLINE_IMAGE_BYTES).await
        {
            flat.media_type.clone_into(mime_type);
            *data = flat.bytes.to_vec();
        }
    }
    request
}

/// `request` with every tool image rendered for the provider (borrowed
/// unchanged when it holds none).
pub(super) fn rendered(request: &LlmRequest) -> Cow<'_, LlmRequest> {
    if !request
        .contents
        .iter()
        .any(|content| is_tool_role(content) && content.parts.iter().any(image_part))
    {
        return Cow::Borrowed(request);
    }
    // The newest images are the ones shown.
    let mut shown: HashSet<(usize, usize)> = HashSet::new();
    'newest: for (index, content) in request.contents.iter().enumerate().rev() {
        if !is_tool_role(content) {
            continue;
        }
        for (position, part) in content.parts.iter().enumerate().rev() {
            if image_part(part) {
                if shown.len() == MAX_IMAGES_IN_REQUEST {
                    break 'newest;
                }
                shown.insert((index, position));
            }
        }
    }
    let mut contents = Vec::with_capacity(request.contents.len() + 1);
    let mut pending: Vec<Part> = Vec::new();
    for (index, content) in request.contents.iter().enumerate() {
        // The pictures of the tool messages before this one go right after
        // the LAST of them: a provider wants every result of one assistant
        // turn together.
        if !is_tool_role(content) && !pending.is_empty() {
            contents.push(user_content(std::mem::take(&mut pending)));
        }
        let mut content = content.clone();
        if is_tool_role(&content) {
            for (position, part) in content.parts.iter_mut().enumerate() {
                if let Part::FunctionResponse {
                    function_response, ..
                } = part
                    && image_result::carries_image(&function_response.response)
                {
                    let show = shown.contains(&(index, position));
                    render_one(
                        &function_response.name,
                        &mut function_response.response,
                        show,
                        &mut pending,
                    );
                }
            }
        }
        contents.push(content);
    }
    if !pending.is_empty() {
        contents.push(user_content(pending));
    }
    let mut owned = request.clone();
    owned.contents = contents;
    Cow::Owned(owned)
}

fn user_content(parts: Vec<Part>) -> Content {
    Content {
        role: "user".to_owned(),
        parts,
    }
}

/// Take the bytes out of one result, saying in its metadata whether the
/// picture follows; `pending` collects the picture when it does.
fn render_one(tool: &str, response: &mut Value, show: bool, pending: &mut Vec<Part>) {
    let path = response
        .get("path")
        .and_then(Value::as_str)
        .unwrap_or_default()
        .to_owned();
    let Some(taken) = image_result::take_image(response) else {
        return;
    };
    let decoded = BASE64_STANDARD
        .decode(taken.base64.as_bytes())
        .ok()
        .filter(|data| {
            !data.is_empty()
                && data.len() <= MAX_INLINE_IMAGE_BYTES
                && SENDABLE_TYPES.contains(&taken.mime.as_str())
        });
    let note = match (show, decoded) {
        (true, Some(data)) => {
            pending.push(Part::Text {
                text: format!("The image {path} returned by {tool}:"),
            });
            pending.push(Part::InlineData {
                mime_type: taken.mime,
                data,
                uri: None,
                annotations: None,
            });
            "the image follows in the next message"
        }
        (false, Some(_)) => {
            "an earlier image, no longer shown to save context; read the file again to see it"
        }
        (_, None) => "the image could not be sent to the model (its type or size)",
    };
    if let Some(object) = response.as_object_mut() {
        object.insert("image".to_owned(), Value::from(note));
    }
}

#[cfg(test)]
mod tests {
    use adk_rust::FunctionResponseData;
    use serde_json::json;

    use super::*;

    fn tool_content(id: &str, response: Value) -> Content {
        Content {
            role: "tool".to_owned(),
            parts: vec![Part::FunctionResponse {
                function_response: FunctionResponseData::new("read_file", response),
                id: Some(id.to_owned()),
                annotations: None,
            }],
        }
    }

    fn png(path: &str) -> Value {
        image_result::image_result(
            path,
            "image/png",
            &[0x89, b'P', b'N', b'G', 0x0D, 0x0A, 0x1A, 0x0A, 1, 2, 3],
        )
    }

    fn request(contents: Vec<Content>) -> LlmRequest {
        LlmRequest::new("m", contents)
    }

    fn images(request: &LlmRequest) -> usize {
        request
            .contents
            .iter()
            .flat_map(|content| &content.parts)
            .filter(|part| matches!(part, Part::InlineData { .. }))
            .count()
    }

    /// #4087: an attached picture and one a tool read are both on white, an
    /// opaque one keeps its bytes.
    #[tokio::test]
    async fn transparent_pictures_are_sent_on_white() {
        let encoded = |alpha: u8| {
            let mut out = std::io::Cursor::new(Vec::new());
            image::RgbaImage::from_pixel(6, 6, image::Rgba([0, 0, 0, alpha]))
                .write_to(&mut out, image::ImageFormat::Png)
                .expect("encode");
            out.into_inner()
        };
        let attached = |data: Vec<u8>| Part::InlineData {
            mime_type: "image/png".to_owned(),
            data,
            uri: None,
            annotations: None,
        };
        let opaque = encoded(255);
        let sent = for_provider(request(vec![
            user_content(vec![attached(encoded(0)), attached(opaque.clone())]),
            tool_content(
                "c1",
                image_result::image_result("/b/n.png", "image/png", &encoded(0)),
            ),
        ]))
        .await;
        let data: Vec<&Vec<u8>> = sent
            .contents
            .iter()
            .flat_map(|content| &content.parts)
            .filter_map(|part| match part {
                Part::InlineData { data, .. } => Some(data),
                _ => None,
            })
            .collect();
        assert_eq!(data.len(), 3);
        for flat in [data[0], data[2]] {
            let picture = image::load_from_memory(flat).expect("decodes").to_rgba8();
            assert_eq!(picture.get_pixel(3, 3), &image::Rgba([255; 4]));
        }
        assert_eq!(data[1], &opaque);
        assert!(no_base64(&sent));
    }

    fn no_base64(request: &LlmRequest) -> bool {
        !serde_json::to_string(&request.contents)
            .expect("serialises")
            .contains(image_result::IMAGE_FIELD)
    }

    #[test]
    fn a_request_without_an_image_result_is_not_copied() {
        let plain = request(vec![
            Content::new("user").with_text("hi"),
            tool_content("a", json!({"ok": true})),
        ]);
        assert!(matches!(rendered(&plain), Cow::Borrowed(_)));
    }

    #[test]
    fn the_picture_follows_the_tool_message_and_the_bytes_leave_it() {
        let asked = request(vec![
            Content::new("user").with_text("look"),
            tool_content("a", png("/b/n.png")),
        ]);
        let shown = rendered(&asked);
        assert_eq!(images(&shown), 1);
        assert!(no_base64(&shown));
        let last = shown.contents.last().expect("last");
        assert_eq!(last.role, "user");
        let tool = &shown.contents[1];
        let Part::FunctionResponse {
            function_response, ..
        } = &tool.parts[0]
        else {
            panic!("a tool message");
        };
        assert_eq!(function_response.response["path"], "/b/n.png");
        assert_eq!(
            function_response.response["image"],
            "the image follows in the next message"
        );
    }

    #[test]
    fn only_the_newest_images_are_sent_and_older_ones_say_so() {
        let mut contents = vec![Content::new("user").with_text("look")];
        for number in 0..=MAX_IMAGES_IN_REQUEST {
            contents.push(tool_content(
                &format!("c{number}"),
                png(&format!("/b/{number}.png")),
            ));
            contents.push(Content::new("model").with_text("seen"));
        }
        contents.push(Content::new("user").with_text("again"));
        let asked = request(contents);
        let shown = rendered(&asked);
        assert_eq!(images(&shown), MAX_IMAGES_IN_REQUEST);
        assert!(no_base64(&shown));
        let Part::FunctionResponse {
            function_response, ..
        } = &shown.contents[1].parts[0]
        else {
            panic!("the oldest tool message");
        };
        assert!(
            function_response.response["image"]
                .as_str()
                .is_some_and(|note| note.contains("no longer shown"))
        );
    }

    #[test]
    fn a_picture_a_provider_would_refuse_is_never_sent() {
        let mut result = image_result::image_result("/b/n.bmp", "image/bmp", &[1, 2, 3]);
        result["mime"] = json!("image/bmp");
        let asked = request(vec![
            Content::new("user").with_text("look"),
            tool_content("a", result),
        ]);
        let shown = rendered(&asked);
        assert_eq!(images(&shown), 0);
        assert!(no_base64(&shown));
    }

    fn sized(path: &str, len: usize) -> Value {
        let mut bytes = vec![0_u8; len];
        bytes[..8].copy_from_slice(&[0x89, b'P', b'N', b'G', 0x0D, 0x0A, 0x1A, 0x0A]);
        image_result::image_result(path, "image/png", &bytes)
    }

    fn asked_with(images: Vec<Value>) -> LlmRequest {
        let mut contents = vec![Content::new("user").with_text("look")];
        for (number, image) in images.into_iter().enumerate() {
            contents.push(tool_content(&format!("c{number}"), image));
        }
        let mut request = request(contents);
        request.model = "fixture-model".to_owned();
        request.config = Some(
            super::super::openai_compatible_facade::admitted_generation_config(
                &super::super::openai_compatible_facade::test_model_facade_invocation(),
            ),
        );
        request
    }

    /// The bodies of all three request builders carry `count` pictures.
    fn pictures_in_bodies(request: &LlmRequest) -> [usize; 3] {
        use super::super::anthropic_facade::test_encoded_anthropic_body;
        use super::super::openai_compatible_facade::{
            test_encoded_body, test_model_facade_invocation,
        };
        let invocation = test_model_facade_invocation();
        let count = |body: &Value| body.to_string().matches("base64").count();
        [
            count(&test_encoded_body(request, &invocation, false)),
            count(&test_encoded_body(request, &invocation, true)),
            count(&test_encoded_anthropic_body(request, &invocation)),
        ]
    }

    #[test]
    fn an_image_at_the_limit_reaches_every_request_builder_and_one_byte_more_does_not() {
        let limit = image_result::MAX_READ_IMAGE_BYTES;
        // Two images at the limit, the most a request carries.
        let exact = asked_with(vec![sized("/b/1.png", limit), sized("/b/2.png", limit)]);
        let shown = rendered(&exact);
        assert_eq!(images(&shown), 2);
        assert!(no_base64(&shown));
        assert_eq!(pictures_in_bodies(&exact), [2, 2, 2]);
        // One byte more is never sent; the request still goes out.
        let over = asked_with(vec![sized("/b/3.png", limit + 1)]);
        assert_eq!(images(&rendered(&over)), 0);
        assert_eq!(pictures_in_bodies(&over), [0, 0, 0]);
    }
}
