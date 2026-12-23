//! The `artifact` toolkit family (#906): claim-scoped bucket list, read, write
//! and delete, and (`extra_tools.rs`) read-many, grep, edit, append, metadata and
//! bucket creation.
//!
//! IT IS NOT LIKE ITS NEIGHBOURS, and the difference is the whole reason it did
//! not exist until now. Every other family in this directory talks to a third
//! party over the egress allowlist with a credential main redeemed into the
//! frozen snapshot, so `materialize.rs` can build it from settings alone. An
//! artifact bucket is THIS platform's own storage: there is no third-party
//! endpoint, no credential to redeem, and the worker's egress allowlist reaches
//! the model gateway alone. `materialize.rs`'s own header says so — "artifact-
//! owning families have separate authority owners and therefore never fall
//! through this map".
//!
//! The authority it owns instead is the live execution CLAIM, and main serves
//! the four operations from the private mTLS content listener
//! (`ContentServer.PostArtifact*`,
//! `services/elitea-main/internal/infra/storage/runtime_artifact_object.go`),
//! where the project comes from the claimed execution row and the per-bucket
//! access list is applied to the claim's own actor. So this family is built
//! where the claim is in scope — `agents::ordinary::materialize_runtime`, the
//! same place the two builder tools are bound — and carries
//! `ArtifactToolAuthority` for the same reason `BuilderToolAuthority` exists:
//! a tool the model calls mid-run has no other way to hold the claim it must
//! act under, and minting a second one would be a second authorization this
//! worker is not permitted to perform.

#![allow(dead_code)] // Production toolkit assembly remains capability-gated.

mod binary_read;
pub mod config;
mod extra_tools;
pub mod tools;

use std::sync::Arc;

use crate::host::PlatformWriter;

use super::browser::BrowserToolHost;
use super::github::external_wait::ExternalWaitAuthority;
use super::office_host::SharedOfficeToolHost;
use super::provider::ProviderToolHost;
use super::web::WebToolHost;

/// The platform-write authority the artifact family acts under, shared for
/// one run.
///
/// In the cloud worker it is the live claim (`ClaimPlatformWriter` holds the
/// `PlatformClient` and the claim-bound runtime-context authority, which is
/// neither cloneable nor formattable and is shared behind an `Arc`, never
/// duplicated); on the desktop it is the native session. The family sees
/// only the [`PlatformWriter`] capability.
#[derive(Clone)]
pub struct ArtifactToolAuthority {
    writer: Arc<dyn PlatformWriter>,
    office: Option<SharedOfficeToolHost>,
    web: Option<WebToolHost>,
    browser: Option<BrowserToolHost>,
    provider: Option<ProviderToolHost>,
    /// ADR-0045 Amendment 1: the wait authority of a cloud chat root, which
    /// offers a GitHub toolkit's `wait_for_ci`. Nested agents' pinned copies
    /// and pipeline nodes lend none.
    external_waits: Option<ExternalWaitAuthority>,
    /// FU-353 D4(a): when true (delegated/nested saved-agent or saved-pipeline
    /// paths), every artifact tool pins its bucket strictly to the toolkit's
    /// configured bucket and refuses cross-bucket `bucket_name`/`filepath`
    /// overrides or new bucket creation.
    pin_configured_bucket: bool,
    /// Whether the run's model can see images (the catalogue's
    /// `supports_vision`, frozen into the start by Main). `read_file` returns
    /// an image only when it is true (#4229); the default is false, so a
    /// host that does not say never sends an image to a model that cannot
    /// take one.
    image_input: bool,
}

impl ArtifactToolAuthority {
    #[must_use]
    pub fn new(writer: Arc<dyn PlatformWriter>) -> Self {
        Self {
            writer,
            office: None,
            web: None,
            browser: None,
            provider: None,
            external_waits: None,
            pin_configured_bucket: false,
            image_input: false,
        }
    }

    /// This authority told whether the run's model can see images (#4229).
    #[must_use]
    pub const fn with_image_input(mut self, image_input: bool) -> Self {
        self.image_input = image_input;
        self
    }

    /// Whether the run's model can see images.
    #[must_use]
    pub const fn accepts_images(&self) -> bool {
        self.image_input
    }

    /// Restrict this authority so every artifact tool may access only the
    /// toolkit's configured bucket (FU-353 D4(a)).
    #[must_use]
    pub const fn with_pinned_bucket(mut self) -> Self {
        self.pin_configured_bucket = true;
        self
    }

    /// Whether bucket overrides outside the toolkit's configured bucket are
    /// refused.
    #[must_use]
    pub const fn is_bucket_pinned(&self) -> bool {
        self.pin_configured_bucket
    }

    /// This authority with the web capability (#1238): the claim's meter and
    /// the deployment's egress policy. Without it a `web` or `host_intel`
    /// toolkit is built but refuses every call (`metering_unavailable`).
    #[must_use]
    pub fn with_web(mut self, web: WebToolHost) -> Self {
        self.web = Some(web);
        self
    }

    /// The web capability, when the host lends one.
    #[must_use]
    pub fn web(&self) -> Option<&WebToolHost> {
        self.web.as_ref()
    }

    /// This authority with the cloud browser (ADR-0049): the run's session,
    /// meter and browser state. Without it a `browser` toolkit is built but
    /// refuses every call (`browser_unavailable`).
    #[must_use]
    pub fn with_browser(mut self, browser: BrowserToolHost) -> Self {
        self.browser = Some(browser);
        self
    }

    /// The cloud browser, when the host lends one.
    #[must_use]
    pub fn browser(&self) -> Option<&BrowserToolHost> {
        self.browser.as_ref()
    }

    /// This authority with the provider bridge (#3992): the run's actor
    /// bearer, claim token and project. Without it a provider toolkit
    /// (`wikis_query`, `inventory_search`) is left out as unsupported.
    #[must_use]
    pub fn with_provider_tools(mut self, provider: ProviderToolHost) -> Self {
        self.provider = Some(provider);
        self
    }

    /// The provider bridge, when the host lends one.
    #[must_use]
    pub fn provider_tools(&self) -> Option<&ProviderToolHost> {
        self.provider.as_ref()
    }

    /// This authority with the wait authority (ADR-0045 Amendment 1): the
    /// platform host and the run's wait state. Without it a GitHub toolkit's
    /// `wait_for_ci` is not offered.
    #[must_use]
    pub fn with_external_waits(mut self, waits: ExternalWaitAuthority) -> Self {
        self.external_waits = Some(waits);
        self
    }

    /// The wait authority, when the host lends one.
    #[must_use]
    pub fn external_waits(&self) -> Option<&ExternalWaitAuthority> {
        self.external_waits.as_ref()
    }

    /// This authority with the Office capability (ADR-0032): binary objects
    /// in and out and a chat model, for the families that author documents.
    /// Without it a `pptx` toolkit is left out as unsupported.
    #[must_use]
    pub fn with_office(mut self, office: SharedOfficeToolHost) -> Self {
        self.office = Some(office);
        self
    }

    /// The Office capability, when the host lends one.
    #[must_use]
    pub fn office(&self) -> Option<&SharedOfficeToolHost> {
        self.office.as_ref()
    }

    pub fn writer(&self) -> &dyn PlatformWriter {
        self.writer.as_ref()
    }
}
