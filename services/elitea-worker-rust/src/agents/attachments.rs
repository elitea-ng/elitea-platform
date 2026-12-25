//! The `input_attachments` content contract on the native runtime (#606).
//!
//! # What arrives here
//!
//! `AgentExecutionPayload::input_attachments` is a JSON ARRAY OF LANGCHAIN
//! CONTENT CHUNKS — not a list of files — exactly as the Python worker receives
//! it (`services/elitea-worker-python/src/elitea_worker/agents/attachments.py`).
//! An attachment is stored as an item whose `content` is a list of chunks, and
//! the admission path CONCATENATES every item's chunks into one flat array
//! (`services/elitea-main/internal/application/agentexecution/attachments.go`,
//! `currentTurnInputAttachments`). The current turn's attachments therefore
//! reach the model as extra chunks appended AFTER the user's own text, which is
//! what [`append_attachment_parts`] produces — the same order and shape the SDK
//! adapter builds in `sdk_adapter.py:926-937`
//! (`input_attachments` → `attachment_message_chunks` → `human_message_content`).
//!
//! # The "needs extraction" marker, and this runtime's boundary
//!
//! A `document` chunk carries a namespaced `elitea_attachment` marker naming the
//! bucket, the object key (`name`), the filepath and the row `item_id`, with
//! `needs_content_extraction: true` (attachments.go, `attachmentContentScaffold`
//! and `attachmentExtractionMarkerKey`). The legacy runtime reads each such file
//! through the SDK artifact toolkit's `read_multiple_files` and APPENDS the text
//! as a second `{"type":"text"}` chunk; the Python worker does the same
//! (`sdk_adapter.py:529-624`, `_read_attachment_documents`).
//!
//! THIS RUNTIME NOW PERFORMS THAT READ, through the one channel it holds. It
//! still has no vault and no `artifact` toolkit family (`toolkits/materialize.rs`
//! rejects `artifact` by kind), and its egress allowlist still reaches the model
//! gateway alone — so the bytes come from elitea-main's private mTLS content
//! listener, over the same live claim and fence that already authorized the turn
//! (`PostAttachmentObject`,
//! `services/elitea-main/internal/infra/storage/runtime_attachment_object.go`).
//! [`pending_attachment_reads`] names what has to be read,
//! [`read_attachment_documents`] reads it, and [`resolved_attachment_chunks`]
//! splices each document in as a SECOND text chunk after its own header —
//! exactly the shape the legacy runtime's extraction step leaves behind, and
//! exactly what the Python worker builds (`sdk_adapter.py:529-624`,
//! `_read_attachment_documents`).
//!
//! WHAT MAIN SERVES, AND WHAT HAPPENS WHEN IT CANNOT. Main extracts the file
//! (PDF, DOCX, PPTX, XLSX or text) and serves its text with a page, slide,
//! sheet or section map; `attachment_context` decides how much of it the
//! model sees within the turn's budget and says so in a note. A file main has
//! no text for (encrypted, an image, damaged, no text layer, too large) comes
//! back as 422 with a reason, which the transport maps to a terminal
//! `Rejected` — never to the retryable `dependency_unavailable` — and the
//! model gets a note that says the file could not be read and why. A
//! transport failure gets the same kind of note. The TURN IS NEVER REFUSED:
//! that is the legacy runtime's own rule for a file the platform cannot read
//! (`rpc/chat_all.py:384-386`), because the question may not even be about
//! the file.
//!
//! A header chunk IMMEDIATELY FOLLOWED by a plain text chunk (one with no marker
//! of its own) is already extracted and is NOT read again. That is the storage
//! shape the legacy runtime leaves behind, and it is also the shape this module
//! produces, so a replayed turn does not pay for the read twice.
//!
//! THE TEXT IS WRITTEN BACK (#607, #3933). [`attachment_writebacks`] turns
//! every document read whole into an `attachment_contents` entry of the
//! terminal frame (`agents/result.rs`), and elitea-main stores it on the
//! attachment row. A later turn's history then carries the header followed by
//! the text, and [`history_attachment_text`] shows that text to the model in
//! the same untrusted block the attaching turn used. A document too large for
//! a row, or only partly extracted, is written back as a bounded excerpt that
//! ends in a note saying it is one (#4055); only a file with no text reaches a
//! later turn as its name alone.
//!
//! # Why a marker is STRIPPED and an unknown chunk `type` is REFUSED
//!
//! The marker is stripped before a chunk reaches the model — its only job is to
//! drive extraction, and the header text already states bucket, filename and
//! filepath in prose, so no provider is trusted to ignore an unknown key.
//!
//! An unknown chunk `type` is refused at admission rather than passed through,
//! because a `type` decides what the MODEL is shown: forwarding one this runtime
//! does not understand would silently change the prompt, and a chunk that fails
//! INSIDE the provider call fails after the turn was admitted and billed. The
//! admitted set is the two chunk shapes the legacy runtime's own processors
//! produce, `text` and `image_url` — matching the Python worker's
//! `_ADMITTED_CHUNK_TYPES` so the two ends stay deploy-compatible. A marker
//! FIELD, by contrast, decides nothing the model sees, so an unknown field is
//! ignored rather than refused: that asymmetry is deliberate and lets
//! elitea-main add a marker field (as it did `item_id` for #607) without making
//! the two services undeployable apart.

use std::collections::BTreeMap;
use std::sync::Arc;

use adk_rust::{Content, Part};
use base64::Engine as _;
use base64::engine::general_purpose::STANDARD as BASE64_STANDARD;
use serde_json::{Map, Value};

use super::assembly::invalid_profile;
use super::attachment_context::AttachmentDocument;
use super::runtime::NativeAgentAssemblyError;
use crate::protocol::control::ClaimBoundRuntimeContextAuthority;
use crate::transport::platform_client::PlatformClient;
use crate::transport::runtime_context::RuntimeContextError;

/// The namespaced marker object. Its name and contents are fixed by the
/// admission path (attachments.go, `attachmentExtractionMarkerKey`); this module
/// only reads them.
pub(super) const ATTACHMENT_MARKER_KEY: &str = "elitea_attachment";
const ATTACHMENT_MARKER_EXTRACT_FIELD: &str = "needs_content_extraction";

/// The Go admission transaction caps ONE turn at 64 attachments, and each can
/// contribute at most two chunks here — its header and its already-extracted
/// text — so 128 is that same bound expressed in the unit this list is counted
/// in. Raising the Go cap without raising this one turns a large but legitimate
/// turn into an admission refusal.
const MAX_INPUT_ATTACHMENT_CHUNKS: usize = 128;

/// varchar(256) each side in migrations/tenant/0127, and the Go admission path
/// refuses anything longer (`maxAttachmentFieldBytes`). A worker that admitted
/// more would be admitting a reference the platform cannot have stored.
const MAX_ATTACHMENT_FIELD_BYTES: usize = 256;

/// The decoded size of ONE attachment image this runtime will put in front of
/// the model, and the encoded budget for a whole turn's images (#981).
///
/// Both numbers are elitea-main's, not this runtime's: `attachments.go` embeds
/// at most `maxInlineAttachmentImageBytes` (256 KiB) of raw bytes per image and
/// `maxInlineAttachmentImageTurnBytes` (512 KiB) of base64 per turn, so a chunk
/// larger than these did not come from the admission path this runtime is
/// deployed against. Re-checking them here is not distrust of that path: the
/// command is signed but its CONTENT is a document, and the cost of a wrong
/// number is a provider request too large to bill, after the turn was admitted.
const MAX_RENDERED_ATTACHMENT_IMAGE_BYTES: usize = 256 * 1024;
const MAX_RENDERED_ATTACHMENT_IMAGE_TURN_BYTES: usize = 512 * 1024;

/// The media types a provider is handed as an image, and the only ones this
/// runtime renders. It is the same four elitea-main embeds (`inlineAttachment
/// ImageMediaTypes`), which is the same four the Anthropic block type accepts
/// (`ImageMediaType`) and every OpenAI-compatible provider documents. A chunk
/// naming anything else is counted unavailable rather than forwarded: a media
/// type the provider rejects fails the turn INSIDE the provider call, which is
/// exactly the failure mode this module refuses to create.
const RENDERABLE_ATTACHMENT_IMAGE_TYPES: [&str; 4] =
    ["image/png", "image/jpeg", "image/gif", "image/webp"];

/// What one rendered image costs the turn's budget: its base64 length, which is
/// the quantity elitea-main bounded when it chose to embed it.
const fn encoded_image_cost(decoded_len: usize) -> usize {
    decoded_len.div_ceil(3) * 4
}

/// Decode one `image_url` chunk's data URL into the part a model client can
/// send, or `None` when it is not something this runtime will render.
///
/// `None` is never an error: the chunk stays out of the prompt, the file's own
/// header chunk still names it to the model, and the caller counts it. The
/// cases are a non-`data:` URL (an http one would make the provider fetch a
/// tenant URL — this runtime does not forward those), an unsupported or absent
/// media type, a payload that is not base64, an empty image, and one past the
/// per-image cap.
fn decode_attachment_image(url: &str) -> Option<(String, Vec<u8>)> {
    let payload = url.strip_prefix("data:")?;
    let (media_type, encoded) = payload.split_once(";base64,")?;
    let media_type = media_type.trim().to_ascii_lowercase();
    if !RENDERABLE_ATTACHMENT_IMAGE_TYPES.contains(&media_type.as_str()) {
        return None;
    }
    // Bounded BEFORE decoding: base64 is 4 characters per 3 bytes, so a payload
    // past this cannot decode to anything this runtime would send, and
    // measuring first keeps a hostile document from allocating for the answer.
    if encoded.len() > MAX_RENDERED_ATTACHMENT_IMAGE_BYTES * 4 / 3 + 4 {
        return None;
    }
    let data = BASE64_STANDARD.decode(encoded).ok()?;
    if data.is_empty() || data.len() > MAX_RENDERED_ATTACHMENT_IMAGE_BYTES {
        return None;
    }
    Some((media_type, data))
}

/// Admit only the chunks this runtime can put in front of a model.
///
/// Called from `validate_common_profile`, so a disagreement between the platform
/// and this runtime is an admission refusal on a turn that has not started
/// rather than a provider error in the middle of one. Every failure is
/// `InvalidInput`, matching the Python worker's `validate_input_attachments`,
/// which raises `InvalidInput` for every one of these cases.
pub(super) fn validate_input_attachments(
    input_attachments: &[Value],
) -> Result<(), NativeAgentAssemblyError> {
    if input_attachments.len() > MAX_INPUT_ATTACHMENT_CHUNKS {
        return Err(invalid_profile());
    }
    for chunk in input_attachments {
        let chunk = chunk.as_object().ok_or_else(invalid_profile)?;
        match chunk.get("type").and_then(Value::as_str) {
            Some("text") => {
                if !chunk.get("text").is_some_and(Value::is_string) {
                    return Err(invalid_profile());
                }
            }
            Some("image_url") => {
                let well_formed = chunk
                    .get("image_url")
                    .and_then(Value::as_object)
                    .and_then(|image| image.get("url"))
                    .is_some_and(Value::is_string);
                if !well_formed {
                    return Err(invalid_profile());
                }
            }
            // Missing, empty, or unrecognised: all `InvalidInput`, exactly as
            // the Python worker treats "type is required" and "type is not
            // supported".
            Some(_) | None => return Err(invalid_profile()),
        }
        validate_marker(chunk.get(ATTACHMENT_MARKER_KEY))?;
    }
    Ok(())
}

/// Splice this turn's attachment chunks into the human message, AFTER the user's
/// own text.
///
/// With no attachments the content is returned unchanged, so an ordinary turn is
/// untouched. Otherwise each chunk is projected into a model-facing part in
/// order — its marker stripped — and appended after the parts already on
/// `content`. A `document` chunk still flagged `needs_content_extraction`, with
/// no already-extracted text beside it, contributes only its header part and is
/// counted as an unavailable read; after [`resolved_attachment_chunks`] has
/// run, that means a file elitea-main would not serve as text, not a file
/// nobody tried to read.
///
/// An `image_url` chunk becomes a real image part (#981): its data URL is
/// decoded into `Part::InlineData`, which both model clients then render —
/// `image_url` on the OpenAI-compatible path, a base64 `ImageBlock` on the
/// Anthropic one. A chunk this runtime will not render (a media type no
/// provider takes, a payload that is not base64, one past the per-image cap, or
/// one that would take the turn past its image budget) is counted as an
/// unavailable part instead, and the file's own header chunk still names it to
/// the model — the behaviour every image had before #981.
#[must_use]
pub(super) fn append_attachment_parts(
    mut content: Content,
    input_attachments: &[Value],
) -> Content {
    if input_attachments.is_empty() {
        return content;
    }
    let mut unreadable_documents = 0_usize;
    let mut unrendered_images = 0_usize;
    // The turn's image budget, spent in ENCODED bytes so it is the same
    // quantity elitea-main spent when it decided what to embed.
    let mut image_budget = MAX_RENDERED_ATTACHMENT_IMAGE_TURN_BYTES;
    for (index, chunk) in input_attachments.iter().enumerate() {
        let Some(object) = chunk.as_object() else {
            // Unreachable after `validate_input_attachments`; skipping keeps a
            // malformed chunk from breaking a turn whose text is fine.
            continue;
        };
        match object.get("type").and_then(Value::as_str) {
            Some("text") => {
                // Text this worker stored after a header (#3933) is shown in
                // the attachment block, as on the turn that read it.
                if is_stored_text(object)
                    && let Some(block) = history_attachment_text(input_attachments, index)
                {
                    content = content.with_text(&block);
                } else if let Some(text) = object.get("text").and_then(Value::as_str) {
                    // The marker is a sibling key and is never copied — reading
                    // `text` alone is what strips it before the model.
                    content = content.with_text(text);
                }
            }
            Some("image_url") => {
                match object
                    .get("image_url")
                    .and_then(Value::as_object)
                    .and_then(|image| image.get("url"))
                    .and_then(Value::as_str)
                    .and_then(decode_attachment_image)
                {
                    // The budget is charged in the units the URL carries, and
                    // ONLY for an image that is actually rendered — a
                    // malformed one must not push the next good one off the
                    // end of the turn.
                    Some((media_type, data)) if encoded_image_cost(data.len()) <= image_budget => {
                        image_budget -= encoded_image_cost(data.len());
                        // Constructed directly rather than through
                        // `Content::with_inline_data`, which PANICS past its
                        // own 10 MB ceiling. Nothing can reach that after
                        // `decode_attachment_image`, and a panic inside an
                        // assembly step would take the worker down rather than
                        // the turn.
                        content.parts.push(Part::InlineData {
                            mime_type: media_type,
                            data,
                            uri: None,
                            annotations: None,
                        });
                    }
                    _ => unrendered_images += 1,
                }
            }
            _ => {}
        }
        if needs_unavailable_read(input_attachments, index, object) {
            unreadable_documents += 1;
        }
    }
    // Counts only — filenames and buckets are tenant data and stay out of worker
    // logs, in line with the data-free diagnostics the rest of this worker keeps.
    // Neither is an error path: the turn runs and the file is named to the model.
    if unreadable_documents > 0 {
        tracing::info!(
            event = "agent_input_attachment_extraction_unavailable",
            count = unreadable_documents,
            "attachment document content extraction is unavailable on the native runtime; \
             the file's header still names it to the model"
        );
    }
    if unrendered_images > 0 {
        tracing::info!(
            event = "agent_input_attachment_image_unavailable",
            count = unrendered_images,
            "an attachment image could not be rendered as a model image part \
             (unsupported media type, malformed data URL, or the turn's image \
             budget); the file's header still names it to the model"
        );
    }
    content
}

/// Admit only the marker object the admission path documents.
///
/// Mirrors the Python worker's `_validate_marker`: a `None`/JSON-null marker is
/// inert; an unknown field is ignored (see the module note on that asymmetry);
/// a present reference field must be bounded; and a marker that ASKS for
/// extraction must name both a bucket and a key, because a marker demanding an
/// impossible read is a contract disagreement, not a missing file.
pub(super) fn validate_marker(marker: Option<&Value>) -> Result<(), NativeAgentAssemblyError> {
    let marker = match marker {
        None | Some(Value::Null) => return Ok(()),
        Some(Value::Object(marker)) => marker,
        Some(_) => return Err(invalid_profile()),
    };
    let needs_extraction = match marker.get(ATTACHMENT_MARKER_EXTRACT_FIELD) {
        None => false,
        Some(Value::Bool(value)) => *value,
        Some(_) => return Err(invalid_profile()),
    };
    // ADR-0058 E1.18a (#2566): the author marks elitea-main adds to the run
    // input. Optional (an older Main writes none), refused when malformed.
    elitea_agent_runtime::untrusted::AuthorMarks::from_object(marker)
        .map_err(|_| invalid_profile())?;
    for field in ["bucket", "name", "filepath", "item_id"] {
        let malformed = marker
            .get(field)
            .is_some_and(|value| !value.is_null() && !bounded_reference_text(value));
        if malformed {
            return Err(invalid_profile());
        }
    }
    if needs_extraction
        && !(marker.get("bucket").is_some_and(bounded_reference_text)
            && marker.get("name").is_some_and(bounded_reference_text))
    {
        return Err(invalid_profile());
    }
    Ok(())
}

/// One attached document's object reference: the `(bucket, name)` pair its
/// marker carries, which is exactly what the read route selects on.
///
/// `name` keeps its conversation-uuid prefix. That is not cosmetic — it is the
/// object KEY, and elitea-main authorizes the read by requiring the CLAIM's own
/// conversation to prefix it. A worker that trimmed it to a basename would have
/// every read refused, correctly.
#[derive(Clone, Debug, Eq, Ord, PartialEq, PartialOrd)]
pub(crate) struct AttachmentReference {
    bucket: String,
    name: String,
}

impl AttachmentReference {
    /// A stored conversation attachment, by the bucket and key the platform
    /// listed.
    pub(crate) fn stored(bucket: &str, name: &str) -> Self {
        Self {
            bucket: bucket.to_owned(),
            name: name.to_owned(),
        }
    }

    /// The bucket the object is stored in.
    #[must_use]
    pub(crate) fn bucket(&self) -> &str {
        &self.bucket
    }

    /// The object key, conversation prefix included.
    #[must_use]
    pub(crate) fn name(&self) -> &str {
        &self.name
    }
}

/// The text chunk to splice in after each header, by reference: a rendered
/// document (whole, or an overview) or the note that says why it has none.
///
/// A `BTreeMap` rather than a hash map so a turn's reads are deterministic in
/// order — the same input produces the same prompt, which is what makes a
/// replay comparable.
pub(crate) type AttachmentContents = BTreeMap<AttachmentReference, String>;

/// What one read produced.
pub(crate) enum AttachmentRead {
    /// Main served text for the file.
    Document(AttachmentDocument),
    /// The file has no text this turn can show. The reason is a stable code
    /// (`encrypted`, `unsupported_format`, `not_found`, `unavailable`, ...)
    /// that `attachment_context` turns into a sentence for the model.
    Unreadable(&'static str),
}

/// Every read of this turn, by reference.
pub(crate) type AttachmentReads = BTreeMap<AttachmentReference, AttachmentRead>;

/// The author marks of each pending attachment (ADR-0058 E1.18a), by
/// reference: what its block's header carries.
pub(crate) type AttachmentMarks =
    BTreeMap<AttachmentReference, elitea_agent_runtime::untrusted::AuthorMarks>;

/// The author marks elitea-main put on each extraction marker of the turn.
///
/// The same object attached twice is one read and one block. Its bytes are
/// those of the LAST upload of that key, so the last marker that names the
/// reference decides. A marker without marks (an older Main) gives none.
pub(crate) fn attachment_marks(input_attachments: &[Value]) -> AttachmentMarks {
    let mut marks = AttachmentMarks::new();
    for (index, chunk) in input_attachments.iter().enumerate() {
        let Some(object) = chunk.as_object() else {
            continue;
        };
        let Some(reference) = extraction_reference(input_attachments, index, object) else {
            continue;
        };
        let Some(marker) = object.get(ATTACHMENT_MARKER_KEY).and_then(Value::as_object) else {
            continue;
        };
        let parsed =
            elitea_agent_runtime::untrusted::AuthorMarks::from_object(marker).unwrap_or_default();
        marks.insert(reference, parsed);
    }
    marks
}

/// The text one turn may hold in memory for all its attachments together.
/// Main serves at most 2 MiB per file and admission allows 64 files; this cap
/// keeps one turn's worst case far below that product. A file past it gets
/// the `turn_limit` note.
const MAX_TURN_ATTACHMENT_TEXT_BYTES: usize = 16 * 1_024 * 1_024;

/// The references whose text still has to be read, deduplicated and in
/// first-seen order.
///
/// The same file attached twice costs ONE read, and the order is stable so a
/// turn is reproducible. Mirrors the Python worker's `pending_attachment_reads`.
pub(crate) fn pending_attachment_reads(input_attachments: &[Value]) -> Vec<AttachmentReference> {
    let mut pending: Vec<AttachmentReference> = Vec::new();
    for (index, chunk) in input_attachments.iter().enumerate() {
        let Some(object) = chunk.as_object() else {
            continue;
        };
        let Some(reference) = extraction_reference(input_attachments, index, object) else {
            continue;
        };
        if !pending.contains(&reference) {
            pending.push(reference);
        }
    }
    pending
}

/// Read this turn's pending attachments through the live claim.
///
/// NOTHING HERE MAY FAIL THE TURN, and that is the whole contract. A refused
/// conversation, a file main has no text for, a stale reference, a transport
/// failure — each becomes an `Unreadable` outcome with a reason, never an
/// error. The caller renders a note for it, so the model is told the file
/// exists, that it was not read, and why.
///
/// Reads are issued ONE AT A TIME on purpose. The Python worker batches per
/// bucket because its SDK call takes a file list; this route takes one object,
/// and a turn's attachment count is capped at 64 by admission, so serialising
/// keeps one turn from opening 64 concurrent streams on the bounded content
/// listener (`ContentMaxStreams`) and starving every other execution's reads.
pub(crate) async fn read_attachment_documents(
    platform: &PlatformClient,
    authority: &ClaimBoundRuntimeContextAuthority,
    pending: &[AttachmentReference],
) -> AttachmentReads {
    let mut reads = AttachmentReads::new();
    let mut held = 0_usize;
    let mut failures = 0_usize;
    for reference in pending {
        let outcome = match platform
            .read_attachment_object(authority, &reference.bucket, &reference.name)
            .await
        {
            Ok(object) => {
                let (content, layout) = object.into_parts();
                if content.is_empty() {
                    AttachmentRead::Unreadable("no_text")
                } else if held + content.len() > MAX_TURN_ATTACHMENT_TEXT_BYTES {
                    AttachmentRead::Unreadable("turn_limit")
                } else {
                    held += content.len();
                    AttachmentRead::Document(AttachmentDocument { content, layout })
                }
            }
            Err(error) => {
                failures += 1;
                // The CODE and the reason only. Bucket, key and filename are
                // tenant data and stay out of worker logs, in line with the
                // data-free diagnostics the rest of this worker keeps.
                if let Some(reason) = error.rejection_reason() {
                    tracing::info!(
                        event = "agent_input_attachment_unreadable",
                        reason,
                        "an attached document has no text the platform can serve; \
                         the model is told why"
                    );
                    AttachmentRead::Unreadable(reason)
                } else {
                    tracing::info!(
                        event = "agent_input_attachment_read_failed",
                        error_code = error.code(),
                        "an attached document could not be read; the model is told so"
                    );
                    AttachmentRead::Unreadable(match error {
                        RuntimeContextError::NotFound(_) => "not_found",
                        RuntimeContextError::AuthorizationFailed(_) => "not_available",
                        _ => "unavailable",
                    })
                }
            }
        };
        reads.insert(reference.clone(), outcome);
    }
    if failures > 0 {
        tracing::info!(
            event = "agent_input_attachment_read_unavailable",
            count = failures,
            "attachment document content could not be read for every reference; \
             the turn continues and each file is still named to the model"
        );
    }
    reads
}

/// The most objects one conversation listing asks for. Main serves at most this
/// many per call, newest upload first, and says when it left more out; the
/// listing is that one page and nothing here lists past it.
const CONVERSATION_LISTING_LIMIT: i32 = 500;

/// The Attachments module's channel to the conversation's stored files, over
/// the same live claim that read this turn's own attachments.
///
/// Listing goes through the claim-bound artifact route (`list_artifacts`,
/// which applies the actor's bucket access list), reading through the
/// attachment route (`read_attachment_object`, which refuses any key outside
/// the claim's own conversation). Neither names a project. No new internal
/// route: both are the ones the `artifact` toolkit family and the turn's input
/// already use.
///
/// NOTHING IS ASSUMED ABOUT WHERE THE FILES ARE. The listing sends an empty
/// bucket and prefix, which main reads as "this claim's conversation, in the
/// project's attachment bucket" (the project's storage policy, else main's
/// `storage.DefaultAttachmentBucket`), newest upload first. The worker therefore
/// needs neither the bucket's name nor the conversation's canonical id (a
/// conversation can be addressed by uuid or by numeric id), and learns both
/// from the answer.
pub(crate) struct ClaimAttachmentSource {
    platform: Arc<PlatformClient>,
    authority: Arc<ClaimBoundRuntimeContextAuthority>,
    current_turn: Vec<AttachmentReference>,
}

impl ClaimAttachmentSource {
    pub(crate) fn new(
        platform: Arc<PlatformClient>,
        authority: Arc<ClaimBoundRuntimeContextAuthority>,
        current_turn: Vec<AttachmentReference>,
    ) -> Self {
        Self {
            platform,
            authority,
            current_turn,
        }
    }
}

/// The project's attachment bucket for the claim's conversation, learned from
/// Main. Only the claim-bound LIST route resolves an empty bucket and echoes it
/// (storage policy, else `storage.DefaultAttachmentBucket`), so the worker
/// sends one bucketless list call asking for the name alone
/// (`bucket_only`: nothing is listed, no keys are read or ordered) and keeps
/// the answer for the run. The worker holds no bucket name of its own. The data
/// tools move binary objects (xlsx, PNG) through the object API, which needs
/// the name in its URL; the claim-bound text Read and Write do not accept an
/// empty bucket.
///
/// The failures split as the Attachments listing's do: an authorization
/// refusal (a claim with no canonical conversation, a scheduled or pipeline
/// run) is `NotAvailable`, and nothing else is retried.
pub(crate) struct ClaimAttachmentBucket {
    platform: Arc<PlatformClient>,
    authority: Arc<ClaimBoundRuntimeContextAuthority>,
}

impl ClaimAttachmentBucket {
    pub(crate) fn new(
        platform: Arc<PlatformClient>,
        authority: Arc<ClaimBoundRuntimeContextAuthority>,
    ) -> Self {
        Self {
            platform,
            authority,
        }
    }
}

#[async_trait::async_trait]
impl elitea_agent_runtime::toolkits::AttachmentBucketResolver for ClaimAttachmentBucket {
    async fn attachment_bucket(
        &self,
    ) -> Result<String, elitea_agent_runtime::toolkits::AttachmentBucketError> {
        use elitea_agent_runtime::toolkits::AttachmentBucketError as Failure;
        let request = crate::transport::runtime_context::ArtifactListRequest {
            bucket: String::new(),
            prefix: String::new(),
            recursive: false,
            limit: 1,
            bucket_only: true,
        };
        match self
            .platform
            .list_artifacts(&self.authority, &request)
            .await
        {
            Ok(outcome) if !outcome.bucket.is_empty() => Ok(outcome.bucket),
            Ok(_) => Err(Failure::Unavailable),
            Err(RuntimeContextError::AuthorizationFailed(_)) => Err(Failure::NotAvailable),
            Err(error) => {
                tracing::info!(
                    event = "data_analysis_bucket_unresolved",
                    error_code = error.code(),
                    "the conversation's attachment bucket could not be resolved"
                );
                Err(Failure::Unavailable)
            }
        }
    }
}

#[async_trait::async_trait]
impl super::attachment_tools::AttachmentSource for ClaimAttachmentSource {
    async fn list(
        &self,
    ) -> Result<super::attachment_tools::Listing, super::attachment_tools::SourceError> {
        use super::attachment_tools::{ListedAttachment, Listing, SourceError};
        let request = crate::transport::runtime_context::ArtifactListRequest {
            bucket: String::new(),
            prefix: String::new(),
            recursive: false,
            limit: CONVERSATION_LISTING_LIMIT,
            bucket_only: false,
        };
        let outcome = match self
            .platform
            .list_artifacts(&self.authority, &request)
            .await
        {
            Ok(outcome) => outcome,
            Err(error) => {
                tracing::info!(
                    event = "agent_attachments_listing_failed",
                    error_code = error.code(),
                    "the conversation's attachments could not be listed"
                );
                return Err(match error {
                    RuntimeContextError::AuthorizationFailed(_) => SourceError::NotAvailable,
                    _ => SourceError::Unavailable,
                });
            }
        };
        let key_prefix = outcome
            .files
            .iter()
            .map(|file| file.name.as_str())
            .chain(
                self.current_turn
                    .iter()
                    .map(|reference| reference.name.as_str()),
            )
            .find_map(|name| name.split_once('/').map(|(prefix, _)| format!("{prefix}/")));
        // Main's order is kept (newest upload first).
        let mut attachments: Vec<ListedAttachment> = outcome
            .files
            .into_iter()
            .map(|file| ListedAttachment {
                reference: AttachmentReference {
                    bucket: outcome.bucket.clone(),
                    name: file.name,
                },
                size_bytes: file.byte_length,
                modified_at: file.modified_at,
            })
            .collect();
        // This message's own files are listed even if the page missed them.
        for reference in &self.current_turn {
            if !attachments
                .iter()
                .any(|entry| &entry.reference == reference)
            {
                attachments.push(ListedAttachment {
                    reference: reference.clone(),
                    size_bytes: 0,
                    modified_at: String::new(),
                });
            }
        }
        Ok(Listing {
            attachments,
            truncated: outcome.truncated,
            bucket: Some(outcome.bucket),
            key_prefix,
        })
    }

    async fn read(&self, reference: &AttachmentReference) -> AttachmentRead {
        let mut reads = read_attachment_documents(
            &self.platform,
            &self.authority,
            std::slice::from_ref(reference),
        )
        .await;
        reads
            .remove(reference)
            .unwrap_or(AttachmentRead::Unreadable("unavailable"))
    }
}

/// Project the admitted chunks with this turn's reads spliced in.
///
/// Each successfully read document is inserted as a SECOND `{"type":"text"}`
/// chunk directly after its own header, which is what the legacy runtime's
/// extraction step does (`rpc/chat_all.py:366-374`) and what the Python worker's
/// `attachment_message_chunks` produces. Two properties follow from that
/// placement and both are load-bearing:
///
///   * the text sits next to the header that names the file, so a turn carrying
///     several documents cannot associate one file's body with another's name;
///   * the result is the shape [`carries_extracted_text`] already recognises,
///     so nothing downstream counts a filled attachment as an unavailable read.
///
/// The marker is deliberately NOT stripped here — [`append_attachment_parts`]
/// strips it as it renders, and it is what tells this projection which chunks
/// are headers in the first place.
#[must_use]
pub(crate) fn resolved_attachment_chunks(
    input_attachments: &[Value],
    extracted: &AttachmentContents,
) -> Vec<Value> {
    if extracted.is_empty() {
        return input_attachments.to_vec();
    }
    let mut chunks: Vec<Value> = Vec::with_capacity(input_attachments.len() + extracted.len());
    for (index, chunk) in input_attachments.iter().enumerate() {
        chunks.push(chunk.clone());
        let Some(object) = chunk.as_object() else {
            continue;
        };
        let Some(reference) = extraction_reference(input_attachments, index, object) else {
            continue;
        };
        let Some(text) = extracted.get(&reference) else {
            continue;
        };
        if text.is_empty() {
            continue;
        }
        chunks.push(serde_json::json!({"type": "text", "text": text}));
    }
    chunks
}

/// The reference a chunk asks to have read, if it asks at all.
///
/// `None` for a chunk with no marker, a marker that does not ask for
/// extraction, a marker naming nothing to read, or a header already followed by
/// its own text. Mirrors the Python worker's `_extraction_reference`.
fn extraction_reference(
    input_attachments: &[Value],
    index: usize,
    object: &Map<String, Value>,
) -> Option<AttachmentReference> {
    let reference = marker_reference(object)?;
    if carries_extracted_text(input_attachments, index) {
        return None;
    }
    Some(reference)
}

/// The reference a header's marker names when it asks for extraction,
/// whether or not its text already follows it.
fn marker_reference(object: &Map<String, Value>) -> Option<AttachmentReference> {
    let marker = object.get(ATTACHMENT_MARKER_KEY)?.as_object()?;
    if marker.get(ATTACHMENT_MARKER_EXTRACT_FIELD) != Some(&Value::Bool(true)) {
        return None;
    }
    let bucket = marker
        .get("bucket")
        .filter(|value| bounded_reference_text(value))?;
    let name = marker
        .get("name")
        .filter(|value| bounded_reference_text(value))?;
    Some(AttachmentReference {
        bucket: bucket.as_str()?.to_owned(),
        name: name.as_str()?.to_owned(),
    })
}

/// The marker field that names a text chunk as the stored text of the header
/// before it (#3933). The chunk says so itself, so a document whose text
/// opens like an attachment header is still read as that document's text.
const STORED_TEXT_MARKER_FIELD: &str = "stored_text";

/// Whether `object` is a text chunk this worker wrote back after a header.
fn is_stored_text(object: &Map<String, Value>) -> bool {
    object.get("type").and_then(Value::as_str) == Some("text")
        && object
            .get(ATTACHMENT_MARKER_KEY)
            .and_then(Value::as_object)
            .and_then(|marker| marker.get(STORED_TEXT_MARKER_FIELD))
            == Some(&Value::Bool(true))
}

/// The marker keys elitea-main adds to the RUN INPUT only (ADR-0058 E1.18a):
/// they depend on who asks, so they are never part of the stored row.
const RUN_ONLY_MARKER_FIELDS: [&str; 2] = ["record", "author_is_actor"];

/// What this turn writes back onto its attachment rows (#607, #3933).
///
/// One entry per header chunk whose document was read whole: the header as
/// admission stored it (the run-only author marks removed, the
/// `elitea_attachment` marker kept, because it is what tells a later turn the
/// file was read) followed by the text as a second `{"type":"text"}` chunk
/// whose own marker names it stored text ([`STORED_TEXT_MARKER_FIELD`]), which
/// [`carries_extracted_text`] recognises whatever the text says. An entry bigger than Main accepts is
/// left out whole; the binding leaves out more if the frame has no room.
#[must_use]
pub(crate) fn attachment_writebacks(
    input_attachments: &[Value],
    stored: &AttachmentContents,
) -> Vec<crate::protocol::elitea::runtime::v1::AgentExecutionAttachmentContentV1> {
    let mut entries = Vec::new();
    let mut written = std::collections::BTreeSet::new();
    for (index, chunk) in input_attachments.iter().enumerate() {
        let Some(object) = chunk.as_object() else {
            continue;
        };
        let Some(reference) = extraction_reference(input_attachments, index, object) else {
            continue;
        };
        let Some(text) = stored.get(&reference) else {
            continue;
        };
        let Some(item_id) = object
            .get(ATTACHMENT_MARKER_KEY)
            .and_then(|marker| marker.get("item_id"))
            .and_then(Value::as_str)
            .filter(|id| uuid::Uuid::try_parse(id).is_ok_and(|parsed| parsed.to_string() == *id))
        else {
            continue;
        };
        if !written.insert(item_id.to_owned()) {
            continue;
        }
        let mut header = object.clone();
        if let Some(marker) = header
            .get_mut(ATTACHMENT_MARKER_KEY)
            .and_then(Value::as_object_mut)
        {
            for field in RUN_ONLY_MARKER_FIELDS {
                marker.remove(field);
            }
        }
        let Ok(content) = serde_json::to_vec(&serde_json::json!([
            Value::Object(header),
            {
                "type": "text",
                "text": text,
                ATTACHMENT_MARKER_KEY: {STORED_TEXT_MARKER_FIELD: true},
            },
        ])) else {
            continue;
        };
        if content.len() > super::result::MAX_ATTACHMENT_CONTENT_WRITEBACK_BYTES {
            continue;
        }
        entries.push(
            crate::protocol::elitea::runtime::v1::AgentExecutionAttachmentContentV1 {
                item_id: item_id.to_owned(),
                content,
            },
        );
    }
    entries
}

/// The text part at `index` of an earlier turn's message as the model reads
/// it (#3933): when it is the text stored after an attachment's header, the
/// untrusted attachment block around it, with the marks Main put on that
/// header for this run; `None` for every other part.
pub(super) fn history_attachment_text(parts: &[Value], index: usize) -> Option<String> {
    let header_index = index.checked_sub(1)?;
    let header = parts.get(header_index)?.as_object()?;
    let reference = marker_reference(header)?;
    if !carries_extracted_text(parts, header_index) {
        return None;
    }
    let body = parts.get(index)?.get("text")?.as_str()?;
    let marks = header
        .get(ATTACHMENT_MARKER_KEY)
        .and_then(Value::as_object)
        .and_then(|marker| elitea_agent_runtime::untrusted::AuthorMarks::from_object(marker).ok())
        .unwrap_or_default();
    Some(super::attachment_context::stored_attachment_block(
        &reference,
        &marks.fields(),
        body,
    ))
}

/// Whether the chunk at `index` STILL asks for a read by the time it is
/// rendered.
///
/// Which now means the read was attempted and did not produce text: the
/// projection above inserts each successful read as the following chunk, and
/// that is precisely what [`extraction_reference`] stops naming. So this is the
/// count of files the model was told about but not shown — not the count of
/// files with a marker.
fn needs_unavailable_read(
    input_attachments: &[Value],
    index: usize,
    object: &Map<String, Value>,
) -> bool {
    extraction_reference(input_attachments, index, object).is_some()
}

/// Whether the header at `index` is already followed by its own extracted text:
/// the text chunk this worker wrote back, which says so in its own marker
/// (#3933), or a plain `text` chunk with no marker, the shape the legacy
/// runtime leaves behind after its extraction step ran.
///
/// A plain text chunk is NOT this file's text when it is the header of the
/// NEXT attachment (#3560). An embedded image's header carries no marker (it
/// has been read), so with a document attached before an image the
/// document's successor is the image's header; counting that as the
/// document's text left the document unread and unannounced.
fn carries_extracted_text(input_attachments: &[Value], index: usize) -> bool {
    input_attachments
        .get(index + 1)
        .and_then(Value::as_object)
        .is_some_and(|successor| {
            if is_stored_text(successor) {
                return true;
            }
            successor.get("type").and_then(Value::as_str) == Some("text")
                && !successor.contains_key(ATTACHMENT_MARKER_KEY)
                && !successor
                    .get("text")
                    .and_then(Value::as_str)
                    .is_some_and(opens_with_header_scaffold)
        })
}

/// Whether `text` opens with the `Bucket: ` and `Filename: ` lines of an
/// attachment header, the scaffold elitea-main writes for every attached file
/// (`attachmentContentScaffold` in attachments.go). Extracted text never does:
/// it is wrapped in an attachment block. A following `image_url` chunk is NOT
/// a sign on its own, because legacy input can hold a header, its extracted
/// text, then a bare image.
fn opens_with_header_scaffold(text: &str) -> bool {
    let mut lines = text.lines();
    lines
        .next()
        .is_some_and(|line| line.starts_with("Bucket: "))
        && lines
            .next()
            .is_some_and(|line| line.starts_with("Filename: "))
}

fn bounded_reference_text(value: &Value) -> bool {
    value.as_str().is_some_and(|text| {
        !text.is_empty()
            && text.len() <= MAX_ATTACHMENT_FIELD_BYTES
            && !text
                .bytes()
                .any(|byte| matches!(byte, b'\0' | b'\r' | b'\n'))
    })
}

/// The conversation's attachment bucket is where generated images are saved
/// (#1969): the same platform answer the data tools use.
#[async_trait::async_trait]
impl elitea_agent_runtime::toolkits::ImageArtifactBucket for ClaimAttachmentBucket {
    async fn artifact_bucket(
        &self,
    ) -> Result<String, elitea_agent_runtime::toolkits::ImageBucketError> {
        use elitea_agent_runtime::toolkits::AttachmentBucketError as Source;
        use elitea_agent_runtime::toolkits::AttachmentBucketResolver as _;
        use elitea_agent_runtime::toolkits::ImageBucketError as Failure;
        self.attachment_bucket().await.map_err(|error| match error {
            Source::NotAvailable => Failure::NotAvailable,
            Source::Unavailable => Failure::Unavailable,
        })
    }
}

#[cfg(test)]
mod tests {
    use std::sync::Mutex;
    use std::time::Duration;

    use super::*;
    use crate::agents::runtime::NativeAgentAssemblyErrorCode;
    use crate::protocol::control::test_runtime_context_authority;
    use crate::transport::input_content::content_fake::{
        ContextAnswer, ContextCall, ContextRoutes, Routes,
    };
    use crate::transport::runtime_context::{RuntimeContextClient, RuntimeContextConfig};
    use adk_rust::Part;
    use serde_json::json;
    use std::sync::Arc;
    use tonic::Status;

    fn text_parts(content: &Content) -> Vec<String> {
        content
            .parts
            .iter()
            .filter_map(|part| match part {
                Part::Text { text } => Some(text.clone()),
                _ => None,
            })
            .collect()
    }

    fn user_message() -> Content {
        Content::new("user").with_text("the question")
    }

    #[test]
    fn empty_attachments_leave_the_user_message_unchanged() {
        let content = append_attachment_parts(user_message(), &[]);
        assert_eq!(text_parts(&content), vec!["the question".to_owned()]);
    }

    #[test]
    fn text_chunks_are_appended_after_the_user_text_in_order() {
        let attachments = vec![
            json!({"type": "text", "text": "first file header"}),
            json!({"type": "text", "text": "second file header"}),
        ];
        let content = append_attachment_parts(user_message(), &attachments);
        assert_eq!(
            text_parts(&content),
            vec![
                "the question".to_owned(),
                "first file header".to_owned(),
                "second file header".to_owned(),
            ]
        );
    }

    #[test]
    fn a_header_with_no_text_beside_it_is_announced_alone() {
        // The rendering half in isolation: a header whose read produced nothing
        // (a pdf, a refused conversation, a transport failure) still names the
        // file to the model and contributes no body. `append_attachment_parts`
        // renders what it is given, so this is also what an assembly that
        // performed no read at all produces.
        let attachments = vec![json!({
            "type": "text",
            "text": "Bucket: chat-attachments\nFilename: conv/report.txt\nfilepath: /chat-attachments/conv/report.txt",
            "elitea_attachment": {
                "needs_content_extraction": true,
                "bucket": "chat-attachments",
                "name": "conv/report.txt",
                "filepath": "/chat-attachments/conv/report.txt",
                "item_id": "11111111-1111-1111-1111-111111111111"
            }
        })];
        let content = append_attachment_parts(user_message(), &attachments);
        let parts = text_parts(&content);
        assert_eq!(parts.len(), 2, "the header is announced");
        assert!(
            parts[1].contains("report.txt"),
            "the file is named to the model"
        );
        // The marker was stripped: nothing part-side carries the namespaced key.
        assert!(
            !parts
                .iter()
                .any(|part| part.contains(ATTACHMENT_MARKER_KEY)),
            "the marker must not reach the model"
        );
    }

    #[test]
    fn an_already_extracted_header_renders_both_chunks() {
        // A header immediately followed by a plain text chunk is the shape the
        // legacy runtime leaves after extraction ran. Both are plain text here,
        // so both reach the model verbatim with no read required.
        let attachments = vec![
            json!({
                "type": "text",
                "text": "Bucket: chat-attachments\nFilename: conv/report.txt",
                "elitea_attachment": {
                    "needs_content_extraction": true,
                    "bucket": "chat-attachments",
                    "name": "conv/report.txt"
                }
            }),
            json!({"type": "text", "text": "the extracted body of report.txt"}),
        ];
        let content = append_attachment_parts(user_message(), &attachments);
        assert_eq!(
            text_parts(&content),
            vec![
                "the question".to_owned(),
                "Bucket: chat-attachments\nFilename: conv/report.txt".to_owned(),
                "the extracted body of report.txt".to_owned(),
            ]
        );
    }

    fn image_parts(content: &Content) -> Vec<(String, Vec<u8>)> {
        content
            .parts
            .iter()
            .filter_map(|part| match part {
                Part::InlineData {
                    mime_type, data, ..
                } => Some((mime_type.clone(), data.clone())),
                _ => None,
            })
            .collect()
    }

    fn data_url(media_type: &str, bytes: &[u8]) -> String {
        format!("data:{media_type};base64,{}", BASE64_STANDARD.encode(bytes))
    }

    #[test]
    fn an_attached_image_becomes_a_model_image_part() {
        // #981. The bytes the admission path embedded reach the model as an
        // image part, after the file's own header text and in the order the
        // chunks arrived.
        let bytes = b"\x89PNG\r\n\x1a\nautotest".to_vec();
        let attachments = vec![
            json!({"type": "text", "text": "Filename: conv/shot.png"}),
            json!({"type": "image_url", "image_url": {"url": data_url("image/png", &bytes)}}),
        ];
        let content = append_attachment_parts(user_message(), &attachments);
        assert_eq!(
            text_parts(&content),
            vec![
                "the question".to_owned(),
                "Filename: conv/shot.png".to_owned()
            ]
        );
        assert_eq!(image_parts(&content), vec![("image/png".to_owned(), bytes)]);
        // Header first, image after it: a picture with no idea which file it is
        // is worse than one the model can name.
        assert!(matches!(content.parts[2], Part::InlineData { .. }));
    }

    #[test]
    fn every_renderable_media_type_reaches_the_model_as_itself() {
        for media_type in ["image/png", "image/jpeg", "image/gif", "image/webp"] {
            let attachments = vec![
                json!({"type": "image_url", "image_url": {"url": data_url(media_type, b"bytes")}}),
            ];
            let content = append_attachment_parts(user_message(), &attachments);
            assert_eq!(
                image_parts(&content),
                vec![(media_type.to_owned(), b"bytes".to_vec())],
                "{media_type} must render as itself"
            );
        }
    }

    #[test]
    fn an_image_this_runtime_will_not_render_is_counted_not_forwarded() {
        // Every shape that must NOT reach a provider: a remote URL (which would
        // make the provider fetch a tenant address), a media type no provider
        // takes, a payload that is not base64, an empty image, and one past the
        // per-image cap. Each leaves the user's own text alone.
        let oversized = data_url(
            "image/png",
            &vec![7_u8; MAX_RENDERED_ATTACHMENT_IMAGE_BYTES + 1],
        );
        for url in [
            "https://example.invalid/pic.png".to_owned(),
            data_url("image/bmp", b"bytes"),
            "data:image/png;base64,not base64!!".to_owned(),
            data_url("image/png", b""),
            oversized,
        ] {
            let attachments = vec![json!({"type": "image_url", "image_url": {"url": url}})];
            let content = append_attachment_parts(user_message(), &attachments);
            assert_eq!(text_parts(&content), vec!["the question".to_owned()]);
            assert!(
                image_parts(&content).is_empty(),
                "nothing may be forwarded for a chunk this runtime will not render"
            );
            assert_eq!(content.parts.len(), 1);
        }
    }

    #[test]
    fn the_turns_image_budget_bounds_what_is_rendered() {
        // Three images at the per-image cap: the turn's budget admits the ones
        // that fit and counts the rest, so a provider request cannot grow past
        // what elitea-main bounded when it embedded them.
        let big = vec![3_u8; MAX_RENDERED_ATTACHMENT_IMAGE_BYTES];
        let attachments: Vec<Value> = (0..3)
            .map(
                |_| json!({"type": "image_url", "image_url": {"url": data_url("image/png", &big)}}),
            )
            .collect();
        let content = append_attachment_parts(user_message(), &attachments);
        let rendered = image_parts(&content).len();
        let per_image = encoded_image_cost(big.len());
        assert_eq!(
            rendered,
            MAX_RENDERED_ATTACHMENT_IMAGE_TURN_BYTES / per_image,
            "the budget is spent in encoded bytes, once per rendered image"
        );
        assert!(
            rendered < 3,
            "the budget must actually bound something here"
        );
    }

    #[test]
    fn a_refused_image_does_not_spend_the_budget_a_good_one_needs() {
        // The malformed one is counted, not charged: otherwise one bad chunk
        // could push a perfectly good picture off the end of the turn.
        let big = vec![3_u8; MAX_RENDERED_ATTACHMENT_IMAGE_BYTES];
        let attachments = vec![
            json!({"type": "image_url", "image_url": {"url": "data:image/png;base64,!!!!"}}),
            json!({"type": "image_url", "image_url": {"url": data_url("image/png", &big)}}),
        ];
        let content = append_attachment_parts(user_message(), &attachments);
        assert_eq!(image_parts(&content).len(), 1);
    }

    fn err_code(input_attachments: &[Value]) -> NativeAgentAssemblyErrorCode {
        validate_input_attachments(input_attachments)
            .expect_err("expected a refusal")
            .code()
    }

    #[test]
    fn well_formed_chunks_are_admitted() {
        validate_input_attachments(&[
            json!({"type": "text", "text": "header"}),
            json!({"type": "text", "text": "body"}),
            json!({"type": "image_url", "image_url": {"url": "data:image/png;base64,AAAA"}}),
            json!({
                "type": "text",
                "text": "header",
                "elitea_attachment": {
                    "needs_content_extraction": true,
                    "bucket": "chat-attachments",
                    "name": "conv/report.txt",
                    "filepath": "/chat-attachments/conv/report.txt",
                    "item_id": "abc"
                }
            }),
        ])
        .expect("well-formed attachments must be admitted");
    }

    #[test]
    fn malformed_shapes_are_refused_as_invalid_input() {
        for attachment in [
            json!("not an object"),
            json!({"artifact_id": "one"}),      // no type
            json!({"type": ""}),                // empty type
            json!({"type": "video"}),           // unsupported type
            json!({"type": "text"}),            // text missing
            json!({"type": "text", "text": 7}), // text not a string
            json!({"type": "image_url"}),       // image missing
            json!({"type": "image_url", "image_url": {"url": 7}}),
            json!({"type": "text", "text": "x", "elitea_attachment": "not an object"}),
            json!({"type": "text", "text": "x", "elitea_attachment": {"needs_content_extraction": "yes"}}),
            // needs extraction but names nothing to read.
            json!({"type": "text", "text": "x", "elitea_attachment": {"needs_content_extraction": true}}),
        ] {
            assert_eq!(
                err_code(std::slice::from_ref(&attachment)),
                NativeAgentAssemblyErrorCode::InvalidInput,
                "expected InvalidInput for {attachment}"
            );
        }
    }

    #[test]
    fn too_many_chunks_are_refused() {
        let attachments =
            vec![json!({"type": "text", "text": "x"}); MAX_INPUT_ATTACHMENT_CHUNKS + 1];
        assert_eq!(
            err_code(&attachments),
            NativeAgentAssemblyErrorCode::InvalidInput
        );
    }

    #[test]
    fn a_null_or_absent_marker_is_inert() {
        validate_input_attachments(&[
            json!({"type": "text", "text": "x"}),
            json!({"type": "text", "text": "x", "elitea_attachment": null}),
        ])
        .expect("an absent or null marker is admitted");
    }

    // ---------------------------------------------------------------------
    // The read path (#606): what has to be read, what a read produces, and
    // what happens when it cannot happen at all.
    // ---------------------------------------------------------------------

    /// One header chunk exactly as admission writes it.
    fn header(name: &str) -> Value {
        json!({
            "type": "text",
            "text": format!("Bucket: chat-attachments\nFilename: {name}"),
            "elitea_attachment": {
                "needs_content_extraction": true,
                "bucket": "chat-attachments",
                "name": name,
                "filepath": format!("/chat-attachments/{name}"),
                "item_id": "11111111-1111-1111-1111-111111111111"
            }
        })
    }

    fn reference(name: &str) -> AttachmentReference {
        AttachmentReference {
            bucket: "chat-attachments".to_owned(),
            name: name.to_owned(),
        }
    }

    #[test]
    fn pending_reads_are_deduplicated_in_first_seen_order() {
        // The same file attached twice is an ordinary thing for a user to do
        // and must cost ONE read. The third file already carries its text and
        // must cost none.
        let attachments = vec![
            header("conv/a.txt"),
            header("conv/b.txt"),
            header("conv/a.txt"),
            header("conv/c.txt"),
            json!({"type": "text", "text": "c.txt was already extracted"}),
            json!({"type": "text", "text": "a plain chunk with no marker"}),
            json!({"type": "image_url", "image_url": {"url": "data:image/png;base64,AAAA"}}),
        ];
        assert_eq!(
            pending_attachment_reads(&attachments),
            vec![reference("conv/a.txt"), reference("conv/b.txt")],
        );
    }

    #[test]
    fn a_read_document_is_spliced_beside_its_own_header() {
        // Two files, one read: the body must land next to ITS header, not at
        // the end of the list, or a turn with several documents would hand the
        // model one file's text under another file's name.
        let attachments = vec![header("conv/a.txt"), header("conv/b.txt")];
        let mut extracted = AttachmentContents::new();
        extracted.insert(reference("conv/a.txt"), "the body of a".to_owned());

        let resolved = resolved_attachment_chunks(&attachments, &extracted);
        assert_eq!(resolved.len(), 3);
        assert_eq!(
            resolved[1],
            json!({"type": "text", "text": "the body of a"})
        );

        let parts = text_parts(&append_attachment_parts(user_message(), &resolved));
        assert_eq!(parts.len(), 4);
        assert!(parts[1].contains("a.txt"), "a's header names it");
        assert_eq!(parts[2], "the body of a", "a's body follows a's header");
        assert!(parts[3].contains("b.txt"), "b is still announced");
        assert!(
            !parts
                .iter()
                .any(|part| part.contains(ATTACHMENT_MARKER_KEY)),
            "the marker must not reach the model"
        );

        // …and the filled attachment is no longer a pending read, so a replay
        // does not pay for it twice.
        assert_eq!(
            pending_attachment_reads(&resolved),
            vec![reference("conv/b.txt")]
        );
    }

    #[test]
    fn nothing_read_leaves_the_chunks_exactly_as_they_arrived() {
        let attachments = vec![header("conv/a.txt")];
        let resolved = resolved_attachment_chunks(&attachments, &AttachmentContents::new());
        assert_eq!(resolved, attachments);
    }

    /// An embedded image exactly as admission writes it: a header with no
    /// marker (the image has been read), then its `image_url` chunk.
    fn embedded_image(name: &str) -> [Value; 2] {
        [
            json!({
                "type": "text",
                "text": format!(
                    "Bucket: chat-attachments\nFilename: {name}\nfilepath: /chat-attachments/{name}\n\nNOTE: the next chunk"
                ),
            }),
            json!({"type": "image_url", "image_url": {"url": "data:image/png;base64,AAAA"}}),
        ]
    }

    #[test]
    fn a_document_before_an_embedded_image_is_still_read() {
        // Issue 3560: with a PDF attached before an image, the image's header
        // (plain text, no marker) was taken for the PDF's extracted text, so
        // the PDF was never read and the model answered without it.
        let [image_header, image] = embedded_image("conv/red.png");
        let attachments = vec![header("conv/brief.pdf"), image_header, image];
        assert_eq!(
            pending_attachment_reads(&attachments),
            vec![reference("conv/brief.pdf")],
        );

        let mut extracted = AttachmentContents::new();
        extracted.insert(reference("conv/brief.pdf"), "Ref: QA5-PDF-1".to_owned());
        let resolved = resolved_attachment_chunks(&attachments, &extracted);
        assert_eq!(resolved.len(), 4);
        assert_eq!(
            resolved[1],
            json!({"type": "text", "text": "Ref: QA5-PDF-1"})
        );
        assert_eq!(
            pending_attachment_reads(&resolved),
            Vec::<AttachmentReference>::new()
        );

        let content = append_attachment_parts(user_message(), &resolved);
        let parts = text_parts(&content);
        assert_eq!(parts.len(), 4);
        assert!(parts[1].contains("brief.pdf"), "the pdf's header names it");
        assert_eq!(
            parts[2], "Ref: QA5-PDF-1",
            "the pdf's text follows its header"
        );
        assert!(parts[3].contains("red.png"), "the image is still announced");
        assert_eq!(image_parts(&content).len(), 1, "the image still renders");
    }

    #[test]
    fn every_order_reads_each_document_exactly_once() {
        // Issue 3560: PDF, image and TXT in every order. Each document is
        // pending once, and once read its text sits right after its own header.
        let [image_header, image] = embedded_image("conv/red.png");
        let groups: [Vec<Value>; 3] = [
            vec![header("conv/brief.pdf")],
            vec![image_header, image],
            vec![header("conv/notes.txt")],
        ];
        for order in [
            [0, 1, 2],
            [0, 2, 1],
            [1, 0, 2],
            [1, 2, 0],
            [2, 0, 1],
            [2, 1, 0],
        ] {
            let attachments: Vec<Value> = order
                .iter()
                .flat_map(|index| groups[*index].clone())
                .collect();
            let mut pending = pending_attachment_reads(&attachments);
            pending.sort();
            assert_eq!(
                pending,
                vec![reference("conv/brief.pdf"), reference("conv/notes.txt")],
                "order {order:?}"
            );
            let mut extracted = AttachmentContents::new();
            extracted.insert(reference("conv/brief.pdf"), "pdf body".to_owned());
            extracted.insert(reference("conv/notes.txt"), "txt body".to_owned());
            let resolved = resolved_attachment_chunks(&attachments, &extracted);
            assert_eq!(resolved.len(), attachments.len() + 2, "order {order:?}");
            assert!(
                pending_attachment_reads(&resolved).is_empty(),
                "order {order:?}"
            );
            for (name, body) in [("brief.pdf", "pdf body"), ("notes.txt", "txt body")] {
                let at = resolved
                    .iter()
                    .position(|chunk| {
                        chunk.get(ATTACHMENT_MARKER_KEY).is_some()
                            && chunk["text"]
                                .as_str()
                                .is_some_and(|text| text.contains(name))
                    })
                    .expect("each document keeps its header");
                assert_eq!(
                    resolved.get(at + 1).map(|next| &next["text"]),
                    Some(&json!(body))
                );
                let copies = resolved
                    .iter()
                    .filter(|chunk| chunk["text"] == json!(body))
                    .count();
                assert_eq!(copies, 1, "order {order:?}: {name} appears once");
            }
        }
    }

    #[test]
    fn a_header_shaped_successor_is_not_taken_for_extracted_text() {
        // The scaffold sign alone: an image header with no image chunk after
        // it (one past the turn's budget, say) is still another file's header.
        let attachments = vec![
            header("conv/brief.pdf"),
            json!({"type": "text", "text": "Bucket: chat-attachments\nFilename: conv/big.png"}),
        ];
        assert_eq!(
            pending_attachment_reads(&attachments),
            vec![reference("conv/brief.pdf")],
        );
    }

    #[test]
    fn extracted_text_before_a_bare_image_is_not_read_again() {
        // Legacy shape: a header, its extracted text, then an image with no
        // header of its own. The text is the document's; nothing is pending.
        let attachments = vec![
            header("conv/brief.pdf"),
            json!({"type": "text", "text": "Ref: QA5-PDF-1"}),
            json!({"type": "image_url", "image_url": {"url": "data:image/png;base64,AAAA"}}),
        ];
        assert_eq!(
            pending_attachment_reads(&attachments),
            Vec::<AttachmentReference>::new()
        );
    }

    type Reply = Result<ContextAnswer, Status>;

    struct FixedRpc {
        replies: Mutex<Vec<Reply>>,
        routes: Arc<Mutex<Vec<String>>>,
    }

    #[tonic::async_trait]
    impl ContextRoutes for FixedRpc {
        async fn answer(&self, call: ContextCall) -> Reply {
            self.routes
                .lock()
                .map_err(|_| Status::unavailable("routes"))?
                .push(call.route);
            self.replies
                .lock()
                .map_err(|_| Status::unavailable("replies"))?
                .pop()
                .unwrap_or_else(|| Err(Status::unavailable("no reply")))
        }
    }

    #[allow(
        clippy::unnecessary_wraps,
        reason = "a fixture reply is the Result the fake service answers with"
    )]
    fn document(body: &str) -> Reply {
        Ok(ContextAnswer::Json(body.as_bytes().to_vec()))
    }

    #[allow(
        clippy::unnecessary_wraps,
        reason = "a fixture reply is the Result the fake service answers with"
    )]
    fn unreadable(reason: &str) -> Reply {
        Ok(ContextAnswer::Unreadable(reason.to_owned()))
    }

    fn platform_with(replies: Vec<Reply>) -> (PlatformClient, Arc<Mutex<Vec<String>>>) {
        let routes = Arc::new(Mutex::new(Vec::new()));
        let rpc = FixedRpc {
            // popped from the back, so the fixture reads naturally in order.
            replies: Mutex::new(replies.into_iter().rev().collect()),
            routes: Arc::clone(&routes),
        };
        let client = RuntimeContextClient::with_rpc(
            Routes(rpc),
            RuntimeContextConfig {
                origin: "https://content.internal".to_owned(),
                deadline: Duration::from_secs(1),
                max_response_bytes: 32 * 1_024,
                max_application_response_bytes: 1_024 * 1_024,
                max_attachment_response_bytes: 6 * 1_024 * 1_024,
                max_artifact_response_bytes: 2 * 1_024 * 1_024,
            },
        )
        .expect("attachment fixture client");
        (PlatformClient::new(Arc::new(client)), routes)
    }

    /// Read and render exactly as `resolve_attachment_contents` does, with a
    /// large window so a small document is inlined whole.
    async fn read_and_render(platform: &PlatformClient, attachments: &[Value]) -> Vec<Value> {
        let pending = pending_attachment_reads(attachments);
        let reads =
            read_attachment_documents(platform, &test_runtime_context_authority(), &pending).await;
        let budget = crate::agents::attachment_context::AttachmentBudget::new(258_499, false, 0);
        let marks = attachment_marks(attachments);
        let rendered = crate::agents::attachment_context::render_attachment_reads(
            &pending, reads, &marks, &budget, true,
        );
        resolved_attachment_chunks(attachments, &rendered.texts)
    }

    fn v2_document(content: &str) -> Value {
        json!({
            "schema_version": "elitea.runtime.attachment-object.v2",
            "project_id": "00000000-0000-0000-0000-000000000017",
            "bucket": "chat-attachments",
            "name": "conv/report.pdf",
            "media_type": "application/pdf",
            "byte_length": 582_299,
            "format": "pdf",
            "extractor_version": "elitea-extract/1",
            "content": content,
            "units": [
                {"kind": "page", "label": "1", "start": 0, "end": 12, "has_text": true},
                {"kind": "page", "label": "2", "start": 14, "end": content.len(), "has_text": true}
            ],
            "unit_count": 2,
            "low_text_units": [],
            "text_bytes": content.len(),
            "token_estimate": content.len().div_ceil(4),
            "complete": true,
            "partial_reason": ""
        })
    }

    #[tokio::test(flavor = "current_thread")]
    async fn an_extracted_pdf_reaches_the_model_whole_and_marked_complete() {
        // The v2 document main serves for a PDF: the text and its page map.
        let attachments = vec![header("conv/report.pdf")];
        let content = "first page 1\n\nsecond SPLICEDOK page";
        let (platform, _) = platform_with(vec![document(&v2_document(content).to_string())]);
        let resolved = read_and_render(&platform, &attachments).await;
        let parts = text_parts(&append_attachment_parts(user_message(), &resolved));
        assert_eq!(parts.len(), 3);
        assert!(
            parts[1].contains("report.pdf"),
            "the file is still announced"
        );
        assert!(
            parts[2].contains("SPLICEDOK"),
            "the token inside the file reaches the model"
        );
        assert!(parts[2].contains("COMPLETE"));
        assert!(parts[2].contains("--- page 2 ---"));
        assert!(parts[2].contains("| pdf | 2 pages | complete]"));
    }

    /// ADR-0058 E1.18a (#2566): the attachment block's header carries the
    /// author marks elitea-main put on the marker, and only those.
    #[tokio::test(flavor = "current_thread")]
    async fn an_attachment_block_carries_the_markers_author_marks() {
        let content = "first page 1\n\nsecond page";
        for (marks, want) in [
            (
                json!({"record": "g-1", "author_is_actor": true}),
                " record=\"g-1\" author_is_actor=\"true\">",
            ),
            (
                json!({"record": "g-2", "author_is_actor": false}),
                " record=\"g-2\">",
            ),
        ] {
            let mut chunk = header("conv/report.pdf");
            for (key, value) in marks.as_object().expect("marks") {
                chunk["elitea_attachment"][key] = value.clone();
            }
            let attachments = vec![chunk];
            validate_input_attachments(&attachments).expect("marks are admitted");
            let (platform, _) = platform_with(vec![document(&v2_document(content).to_string())]);
            let resolved = read_and_render(&platform, &attachments).await;
            let parts = text_parts(&append_attachment_parts(user_message(), &resolved));
            let block = parts[2]
                .lines()
                .find(|line| line.starts_with("<untrusted-attachment-"))
                .expect("the block's opening marker");
            assert!(block.ends_with(want), "{block}");
        }
        // An older Main's marker has no marks: the header has none.
        let attachments = vec![header("conv/report.pdf")];
        let (platform, _) = platform_with(vec![document(&v2_document(content).to_string())]);
        let resolved = read_and_render(&platform, &attachments).await;
        let parts = text_parts(&append_attachment_parts(user_message(), &resolved));
        assert!(!parts[2].contains("record="), "{}", parts[2]);
    }

    #[test]
    fn a_malformed_author_mark_on_a_marker_is_refused() {
        for marks in [
            json!({"record": "a b"}),
            json!({"record": 1}),
            json!({"author_is_actor": "true"}),
        ] {
            let mut chunk = header("conv/report.pdf");
            for (key, value) in marks.as_object().expect("marks") {
                chunk["elitea_attachment"][key] = value.clone();
            }
            assert_eq!(
                err_code(&[chunk]),
                NativeAgentAssemblyErrorCode::InvalidInput,
                "{marks}"
            );
        }
    }

    #[tokio::test(flavor = "current_thread")]
    async fn a_v1_document_from_an_older_main_still_reads() {
        let attachments = vec![header("conv/report.txt")];
        let (platform, _) = platform_with(vec![document(
            &json!({
                "schema_version": "elitea.runtime.attachment-object.v1",
                "project_id": "00000000-0000-0000-0000-000000000017",
                "bucket": "chat-attachments",
                "name": "conv/report.txt",
                "media_type": "text/plain",
                "byte_length": 30,
                "content": "The secret word is SPLICEDOK.\n",
            })
            .to_string(),
        )]);
        let resolved = read_and_render(&platform, &attachments).await;
        let parts = text_parts(&append_attachment_parts(user_message(), &resolved));
        assert_eq!(parts.len(), 3);
        assert!(parts[2].contains("SPLICEDOK"));
    }

    #[tokio::test(flavor = "current_thread")]
    async fn an_unreadable_outcome_is_a_terminal_rejection_with_its_reason_not_an_outage() {
        let (platform, _) = platform_with(vec![unreadable("encrypted")]);
        let Err(error) = platform
            .read_attachment_object(
                &test_runtime_context_authority(),
                "chat-attachments",
                "conv/x.pdf",
            )
            .await
        else {
            panic!("an unreadable outcome must not read as success");
        };
        assert_eq!(error.code(), "runtime_context.rejected");
        assert_eq!(error.rejection_reason(), Some("encrypted"));
        assert!(!error.retryable(), "a file with no text is not retried");

        // An unknown reason, or a bare FailedPrecondition, is still a
        // rejection, never an outage.
        for (odd, reply) in [
            ("made-up", unreadable("made-up")),
            ("", unreadable("")),
            (
                "failed precondition",
                Err(Status::failed_precondition("unreadable")),
            ),
        ] {
            let (platform, _) = platform_with(vec![reply]);
            let Err(error) = platform
                .read_attachment_object(
                    &test_runtime_context_authority(),
                    "chat-attachments",
                    "conv/x.pdf",
                )
                .await
            else {
                panic!("an unreadable outcome must not read as success");
            };
            assert_eq!(error.rejection_reason(), Some("unreadable"), "{odd}");
            assert!(!error.retryable());
        }
    }

    #[tokio::test(flavor = "current_thread")]
    async fn an_unreadable_document_is_named_explained_and_never_refuses_the_turn() {
        // Every refusal main can answer, plus a transport failure. Each must
        // produce NO document text, NO error, and a turn that renders the
        // header AND a note that says the file was not read and why.
        for (response, phrase) in [
            (
                Some(Err(Status::permission_denied("refused"))),
                "not available to this conversation",
            ),
            // Main's NotFound is a missing OBJECT.
            (Some(Err(Status::not_found("gone"))), "no longer exists"),
            // Unimplemented is the RPC: a deployment with no Go object store
            // serves no attachments. The file exists.
            (
                Some(Err(Status::unimplemented("no object store"))),
                "cannot read attached files",
            ),
            // An empty upload is "empty", never "too large".
            (Some(unreadable("empty")), "the file is empty"),
            (Some(unreadable("encrypted")), "password-protected"),
            (Some(unreadable("no_text")), "no text layer"),
            (
                Some(Err(Status::unavailable("overloaded"))),
                "could not read it",
            ),
            // A served document that names a project the claim did not bind.
            (
                Some(document(
                    &json!({
                        "schema_version": "elitea.runtime.attachment-object.v1",
                        "project_id": "00000000-0000-0000-0000-000000000999",
                        "bucket": "chat-attachments",
                        "name": "conv/report.txt",
                        "media_type": "text/plain",
                        "byte_length": 5,
                        "content": "leak!",
                    })
                    .to_string(),
                )),
                "not available to this conversation",
            ),
            // A document answering about a DIFFERENT object than was asked for.
            (
                Some(document(
                    &json!({
                        "schema_version": "elitea.runtime.attachment-object.v1",
                        "project_id": "00000000-0000-0000-0000-000000000017",
                        "bucket": "chat-attachments",
                        "name": "other-conversation/secret.txt",
                        "media_type": "text/plain",
                        "byte_length": 6,
                        "content": "secret",
                    })
                    .to_string(),
                )),
                "not available to this conversation",
            ),
            // No response at all: the transport is down.
            (None, "could not read it"),
        ] {
            let attachments = vec![header("conv/report.txt")];
            let (platform, _) = platform_with(response.into_iter().collect());
            let resolved = read_and_render(&platform, &attachments).await;
            let parts = text_parts(&append_attachment_parts(user_message(), &resolved));
            assert_eq!(parts.len(), 3, "the header and the note reach the model");
            assert!(parts[1].contains("report.txt"));
            assert!(parts[2].contains("could not be read"), "{}", parts[2]);
            assert!(parts[2].contains(phrase), "{phrase}: {}", parts[2]);
            assert!(!parts[2].contains("leak!") && !parts[2].contains("secret\n"));
        }
    }

    #[tokio::test(flavor = "current_thread")]
    async fn a_unit_map_that_does_not_fit_the_text_is_refused() {
        let content = "first page 1\n\nsecond page";
        let mut past_the_text = v2_document(content);
        // A unit that ends past the text.
        past_the_text["units"][1]["end"] = json!(content.len() + 5);
        let (platform, _) = platform_with(vec![document(&past_the_text.to_string())]);
        let Err(error) = platform
            .read_attachment_object(
                &test_runtime_context_authority(),
                "chat-attachments",
                "conv/report.pdf",
            )
            .await
        else {
            panic!("a unit map past the text must be refused");
        };
        assert_eq!(error.code(), "runtime_context.invalid_response");
    }

    #[tokio::test(flavor = "current_thread")]
    async fn the_object_key_travels_whole_as_one_typed_field() {
        // The key contains slashes and a space. Main used to route on the
        // escaped path, where an unescaped `/` addressed a route that did not
        // exist; the key is now a request field, so it must arrive verbatim.
        let (platform, routes) = platform_with(Vec::new());
        let _ = platform
            .read_attachment_object(
                &test_runtime_context_authority(),
                "chat-attachments",
                "5f5a1ad4-2b30-4a54-9b7f-2d05a0d3f6c1/report file.txt",
            )
            .await;
        let routes = routes.lock().expect("captured routes");
        assert_eq!(
            *routes,
            ["attachments/chat-attachments/5f5a1ad4-2b30-4a54-9b7f-2d05a0d3f6c1/report file.txt"]
        );
    }
}
