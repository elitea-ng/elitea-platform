//! Claim-materialized configured toolsets for a direct ADK `LlmAgent`.
//!
//! Main freezes toolkit identity and redeems schema-declared secrets before the
//! worker receives the request. This boundary consumes only that immutable
//! request snapshot, applies one deployment-policy generation, and constructs
//! native ADK toolsets. MCP and nested applications have separate authority
//! owners and therefore never fall through this map.
//!
//! The `artifact` family (#906) is the one entry here whose authority is NOT in
//! the snapshot: there is no third-party endpoint and no credential to redeem,
//! only this platform's own storage reached under the live execution CLAIM. So
//! it is materialized only when a caller LENDS that claim — see
//! `materialize_configured_toolsets_with_artifact_authority` — and where none
//! is in scope (pipelines, nested applications) it stays exactly what it was:
//! skipped with `agent_toolkit_skipped`, which is the honest answer for a
//! runtime that cannot serve it there.
//!
//! The index tools (ADR-0030 I1) are the second lent authority: for an
//! indexing family whose frozen toolkit carries Main's `indexes` catalog, the
//! toolset is composed of the family's tools and the five index tools, acting
//! under an `IndexToolAuthority` the host lends
//! (`materialize_configured_toolsets_with_authorities`). No catalog (the
//! Python indexing path) means no index tools; a catalog with the authority
//! withheld ([`IndexToolSupport::Withheld`]) means they are left out, logged
//! with the reason the host states. Only where the index toolset IS composed
//! is an index-only `selected_tools` admissible — it then selects none of the
//! family's own tools and the family is not built at all; elsewhere every
//! family refuses it as the unsupported selection it always was.

use std::fmt;
use std::sync::Arc;

use adk_core::Toolset;
use elitea_object_ids::ToolkitId;

use super::DelegatedAuthorizationCatalog;
use super::families::UnsupportedSetting;
use super::families::analyse_jira;
use super::families::artifact::ArtifactToolAuthority;
use super::families::attachment_host::AttachmentHost;
use super::families::bigquery;
use super::families::confluence;
#[cfg(feature = "toolkit-delta-lake")]
use super::families::delta_lake;
use super::families::index_tools::{
    CompositeToolset, IndexCatalog, IndexToolSupport, IndexToolsWithheld, IndexToolsetErrorCode,
    build_index_toolset, is_index_family, selection_is_index_only,
};
use super::families::jira;
use super::families::memory::{MemoryToolName, MemoryToolsetError, build_memory_toolset};
use super::families::microsoft_delegated::config::{DelegatedConfigError, DelegatedToolkitConfig};
use super::families::microsoft_delegated::toolset::{
    DelegatedToolsetError, MaterializedDelegatedToolset,
};
use super::families::provider::{self, ProviderListingFailure};
use super::families::qtest;
#[cfg(feature = "toolkit-sql")]
use super::families::sql;
use super::families::testio;
use super::families::testrail;
use super::families::xray_cloud;
use super::families::{
    aha, artifact, azure, azure_search, bitbucket, browser, carrier, elastic, figma, gcp, github,
    gitlab, gitlab_org, google_places, keycloak, kubernetes, openapi, outlook, outlook_calendar,
    postman, rally, report_portal, salesforce, service_now, sharepoint, slack, sonar, web, yagmail,
    zephyr, zephyr_squad,
};
#[cfg(feature = "toolkit-office")]
use super::families::{docx, pptx, xlsx};
use super::family_error::family_error;
use super::governed::client::GovernedToolkitSpec;
use super::governed::github_wait;
use super::governed::{GovernedBuild, GovernedError, GovernedOperationClient, is_credential_free};
use super::policy::ToolAdmissionPolicy;
use super::snapshot::{AdmittedToolSnapshot, FrozenToolKind, FrozenToolReference};
use super::toolkit_access::{AccessScope, NothingAllowed, REASON_READ_ONLY, RulesMissing};

const MAX_AGENT_TOOLSETS: usize = 1_024;

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum ToolsetMaterializationErrorCode {
    InvalidConfiguration,
    UnsupportedToolkit,
    ResourceExhausted,
    DependencyUnavailable,
}

#[derive(Clone, Copy)]
pub struct ToolsetMaterializationError {
    code: ToolsetMaterializationErrorCode,
    /// Set when the toolkit's configuration asks for a setting this runtime
    /// deliberately refuses (#1207 review round 2). Within one
    /// materialization pass such a toolkit is collected as a
    /// [`LeftOutToolkit`]; a caller that cannot report one receives it as an
    /// `UnsupportedToolkit` error carrying the reason.
    refusal: Option<UnsupportedSetting>,
}

impl ToolsetMaterializationError {
    pub(super) const fn new(code: ToolsetMaterializationErrorCode) -> Self {
        Self {
            code,
            refusal: None,
        }
    }

    pub(super) const fn refused(setting: UnsupportedSetting) -> Self {
        Self {
            code: if setting.is_invalid_configuration() {
                ToolsetMaterializationErrorCode::InvalidConfiguration
            } else {
                ToolsetMaterializationErrorCode::UnsupportedToolkit
            },
            refusal: Some(setting),
        }
    }

    #[must_use]
    pub const fn code(self) -> ToolsetMaterializationErrorCode {
        self.code
    }

    /// Whether a governed run refused this toolkit because no credential
    /// adapter governs its type (#1120).
    #[must_use]
    pub const fn is_toolkit_not_governable(self) -> bool {
        matches!(self.refusal, Some(UnsupportedSetting::ToolkitNotGovernable))
    }

    /// The refused setting, as a sentence that carries no configuration
    /// value; `None` for every other failure.
    #[must_use]
    pub const fn refusal_reason(self) -> Option<&'static str> {
        match self.refusal {
            Some(setting) => Some(setting.reason()),
            None => None,
        }
    }
}

impl fmt::Debug for ToolsetMaterializationError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("ToolsetMaterializationError")
            .field("code", &self.code)
            .field("refusal", &self.refusal)
            .finish_non_exhaustive()
    }
}

impl fmt::Display for ToolsetMaterializationError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        if let Some(setting) = self.refusal {
            formatter.write_str("the frozen toolkit configuration is refused: ")?;
            return formatter.write_str(setting.reason());
        }
        formatter.write_str(match self.code {
            ToolsetMaterializationErrorCode::DependencyUnavailable => {
                "the toolkit specification could not be retrieved"
            }
            ToolsetMaterializationErrorCode::InvalidConfiguration => {
                "the frozen toolkit configuration is invalid"
            }
            ToolsetMaterializationErrorCode::UnsupportedToolkit => {
                "the frozen toolkit requires a runtime authority that is not available"
            }
            ToolsetMaterializationErrorCode::ResourceExhausted => {
                "the frozen toolkit set exceeds its approved limit"
            }
        })
    }
}

impl std::error::Error for ToolsetMaterializationError {}

/// A configured toolkit left out of the agent, wholly or but for its index
/// tools: its configuration asks for a setting this runtime refuses (#1207
/// review round 2), or its family is not ported.
///
/// Before, such a toolkit was skipped exactly like an unported family — one
/// warning in the worker log — while the capability snapshot listed it as
/// supported, so the user saw an enabled toolkit that did nothing. The
/// ordinary agent path now names every refused toolkit in the run's opening
/// notice ([`left_out_toolkits_notice_text`]), in the same place and shape as
/// the skipped internal tools (#866) and application children (#973).
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct LeftOutToolkit {
    toolkit_name: String,
    /// The stored name, unbounded, so a caller can match the toolkit it left
    /// out by the name its nodes select (#3598). Never rendered.
    selected_as: String,
    toolkit_type: String,
    /// Set when only this one tool of an otherwise built toolkit was left
    /// out (`unsupported_tool_selection`): the toolkit's other selected tools
    /// are served.
    tool_name: Option<String>,
    cause: LeftOutReason,
    reason: &'static str,
}

/// Why a configured toolkit (or part of it) was left out of the run.
#[derive(Clone, Copy, Debug, Eq, Ord, PartialEq, PartialOrd)]
pub enum LeftOutReason {
    /// The toolkit's family is not served by this runtime at all.
    UnsupportedFamily,
    /// The family is not served, but the toolkit's index tools are: only they
    /// are available.
    FamilyNotPortedIndexToolsKept,
    /// The configuration asks for a setting this runtime refuses.
    UnsupportedSetting,
    /// The toolkit is built, but one tool of its stored selection is not
    /// served by this runtime (not ported, or not available on this path).
    ToolNotServed,
    /// A tool of the stored selection is blocked by the deployment's policy.
    ToolBlockedByPolicy,
    /// A governed run refused the toolkit: no credential adapter governs its
    /// type (#1120).
    ToolkitNotGovernable,
    /// Main left the toolkit out: its credential was deleted or is not
    /// shared with the person running the turn (#4028).
    CredentialUnavailable,
}

impl LeftOutReason {
    /// Stable machine code, carried in the structured run notice.
    #[must_use]
    pub const fn code(self) -> &'static str {
        match self {
            Self::UnsupportedFamily => "unsupported_toolkit_family",
            Self::FamilyNotPortedIndexToolsKept => "index_tools_only",
            Self::UnsupportedSetting => "unsupported_setting",
            Self::ToolNotServed => "unsupported_tool_selection",
            Self::ToolBlockedByPolicy => "tool_blocked_by_policy",
            Self::ToolkitNotGovernable => "toolkit_not_governable",
            Self::CredentialUnavailable => super::snapshot::CREDENTIAL_UNAVAILABLE_CODE,
        }
    }
}

/// What the materializer found for a toolkit it did not fully build.
#[derive(Clone, Copy)]
enum ToolkitSkip<'a> {
    Setting(UnsupportedSetting),
    UnsupportedFamily {
        index_tools_kept: bool,
    },
    Tool {
        name: &'a str,
        cause: LeftOutReason,
        reason: &'static str,
    },
}

impl LeftOutToolkit {
    fn new(reference: &FrozenToolReference<'_>, skip: ToolkitSkip<'_>) -> Self {
        let mut tool_name = None;
        let (cause, reason) = match skip {
            ToolkitSkip::Tool {
                name,
                cause,
                reason,
            } => {
                tool_name = Some(bounded_label(name));
                (cause, reason)
            }
            ToolkitSkip::Setting(UnsupportedSetting::ToolkitNotGovernable) => (
                LeftOutReason::ToolkitNotGovernable,
                UnsupportedSetting::ToolkitNotGovernable.reason(),
            ),
            // ADR-0039's named refusal, with the sentence that says why a
            // provider toolkit (#4015) is one: the run token's reach.
            ToolkitSkip::Setting(UnsupportedSetting::ProviderToolkitNotGoverned) => (
                LeftOutReason::ToolkitNotGovernable,
                UnsupportedSetting::ProviderToolkitNotGoverned.reason(),
            ),
            ToolkitSkip::Setting(UnsupportedSetting::CredentialUnavailable) => (
                LeftOutReason::CredentialUnavailable,
                UnsupportedSetting::CredentialUnavailable.reason(),
            ),
            ToolkitSkip::Setting(setting) => (LeftOutReason::UnsupportedSetting, setting.reason()),
            ToolkitSkip::UnsupportedFamily {
                index_tools_kept: false,
            } => (
                LeftOutReason::UnsupportedFamily,
                "this toolkit type is not available on this worker yet, so its tools were left out",
            ),
            ToolkitSkip::UnsupportedFamily {
                index_tools_kept: true,
            } => (
                LeftOutReason::FamilyNotPortedIndexToolsKept,
                "only its index tools are available (its other tools are not ported)",
            ),
        };
        Self {
            toolkit_name: bounded_label(reference.toolkit_name()),
            selected_as: reference.toolkit_name().to_owned(),
            toolkit_type: bounded_label(reference.tool_type()),
            tool_name,
            cause,
            reason,
        }
    }

    #[cfg(test)]
    pub(crate) fn fixture(
        name: &str,
        kind: &str,
        cause: LeftOutReason,
        reason: &'static str,
    ) -> Self {
        Self {
            toolkit_name: bounded_label(name),
            selected_as: name.to_owned(),
            toolkit_type: bounded_label(kind),
            tool_name: None,
            cause,
            reason,
        }
    }

    /// A toolkit a governed run refused because no credential adapter
    /// governs its type (an MCP connection, an unadapted family).
    #[must_use]
    pub fn not_governable(toolkit: &str, kind: &str) -> Self {
        Self {
            toolkit_name: bounded_label(toolkit),
            selected_as: toolkit.to_owned(),
            toolkit_type: bounded_label(kind),
            tool_name: None,
            cause: LeftOutReason::ToolkitNotGovernable,
            reason: UnsupportedSetting::ToolkitNotGovernable.reason(),
        }
    }

    /// One tool of a built toolkit that the runtime does not serve.
    #[must_use]
    pub fn unserved_tool(toolkit: &str, kind: &str, tool: &str, reason: &'static str) -> Self {
        Self {
            toolkit_name: bounded_label(toolkit),
            selected_as: toolkit.to_owned(),
            toolkit_type: bounded_label(kind),
            tool_name: Some(bounded_label(tool)),
            cause: LeftOutReason::ToolNotServed,
            reason,
        }
    }

    /// The one tool left out, when only a tool (not the toolkit) was.
    #[must_use]
    pub fn tool_name(&self) -> Option<&str> {
        self.tool_name.as_deref()
    }

    /// Machine-readable cause, for the structured run notice.
    #[must_use]
    pub const fn reason_code(&self) -> &'static str {
        self.cause.code()
    }

    #[must_use]
    pub const fn cause(&self) -> LeftOutReason {
        self.cause
    }

    #[must_use]
    pub fn toolkit_name(&self) -> &str {
        &self.toolkit_name
    }

    /// The stored name the toolkit is selected by, unbounded: for matching
    /// only, never for a notice ([`Self::toolkit_name`] is the bounded label).
    #[must_use]
    pub fn selected_as(&self) -> &str {
        &self.selected_as
    }

    #[must_use]
    pub fn toolkit_type(&self) -> &str {
        &self.toolkit_type
    }

    #[must_use]
    pub const fn reason(&self) -> &'static str {
        self.reason
    }
}

/// The longest label (toolkit name or type, attached agent name) a notice
/// repeats, in BYTES. They come from stored rows the runtime does not
/// otherwise bound, and a notice rides a size-capped node event.
pub const MAX_NOTICE_LABEL_BYTES: usize = 128;

/// A stored label made safe to repeat in a notice: control characters
/// removed, cut at [`MAX_NOTICE_LABEL_BYTES`] on a character boundary. The one
/// bound every notice in the worker shares.
#[must_use]
pub fn bounded_label(value: &str) -> String {
    let mut out = String::new();
    for character in value.chars().filter(|character| !character.is_control()) {
        if out.len() + character.len_utf8() > MAX_NOTICE_LABEL_BYTES {
            break;
        }
        out.push(character);
    }
    out
}

/// Join already-sorted, deduplicated notice lines, keeping at most `max` and
/// ALWAYS saying how many were not shown, so a long list never reads as the
/// whole list.
#[must_use]
pub fn capped_notice_lines(mut lines: Vec<String>, max: usize) -> String {
    let hidden = lines.len().saturating_sub(max);
    lines.truncate(max);
    if hidden > 0 {
        lines.push(format!("({hidden} more not shown)"));
    }
    lines.join("\n")
}

/// How many leading items of each list a capped notice keeps: the lists are
/// taken round-robin (rank 0 of every list, then rank 1, ...) while fewer
/// than `max_items` are kept and the next item's `cost` still fits in
/// `max_cost`, so one long list cannot push the others out. It stops at the
/// first item that does not fit. Shared by the model notice
/// (`left_out_toolkits_notice_text`: a line cap) and the worker's structured
/// chat notice (`skipped_capabilities`: an entry cap and a byte budget).
#[must_use]
pub fn round_robin_take<T>(
    lists: &[Vec<T>],
    max_items: usize,
    max_cost: usize,
    mut cost: impl FnMut(&T) -> usize,
) -> Vec<usize> {
    let mut kept = vec![0; lists.len()];
    let (mut items, mut spent) = (0usize, 0usize);
    let mut rank = 0;
    loop {
        let mut took = false;
        for (index, list) in lists.iter().enumerate() {
            let Some(item) = list.get(rank) else {
                continue;
            };
            let size = cost(item);
            if items == max_items || spent.saturating_add(size) > max_cost {
                return kept;
            }
            items += 1;
            spent += size;
            kept[index] += 1;
            took = true;
        }
        if !took {
            return kept;
        }
        rank += 1;
    }
}

/// Most lines a model-visible toolkit notice lists.
const MAX_NOTICE_LINES: usize = 32;

/// One deterministic line per toolkit left out, naming the toolkit and the
/// reason; `None` when nothing was left out. The set decides the text, never
/// the order the version listed the toolkits in.
#[must_use]
pub fn left_out_toolkits_notice_text(left_out: &[LeftOutToolkit]) -> Option<String> {
    // Whole-toolkit lines come first, then per-tool lines; when the cap cuts
    // the list, the two kinds are taken round-robin (as the chat notice
    // does), so many omitted tools cannot push a whole toolkit out. A tool
    // blocked by the deployment's policy is NOT named to the model: the
    // notice never listed blocked names, and still does not.
    let mut toolkits = Vec::new();
    let mut tools = Vec::new();
    for toolkit in left_out {
        if let Some(tool) = &toolkit.tool_name {
            if toolkit.cause == LeftOutReason::ToolBlockedByPolicy {
                continue;
            }
            tools.push(format!(
                "tool '{}.{}' ({}) is not enabled on this worker: {}",
                toolkit.toolkit_name, tool, toolkit.toolkit_type, toolkit.reason
            ));
        } else {
            // #4028: a deleted credential is the user's to fix, not this
            // worker's limitation, so the line does not blame the worker.
            let state = match toolkit.cause {
                LeftOutReason::FamilyNotPortedIndexToolsKept => {
                    "is only partly enabled on this worker"
                }
                LeftOutReason::CredentialUnavailable => "is not available",
                _ => "is not enabled on this worker",
            };
            toolkits.push(format!(
                "toolkit '{}' ({}) {state}: {}",
                toolkit.toolkit_name, toolkit.toolkit_type, toolkit.reason
            ));
        }
    }
    for lines in [&mut toolkits, &mut tools] {
        lines.sort_unstable();
        lines.dedup();
    }
    let total = toolkits.len() + tools.len();
    if total == 0 {
        return None;
    }
    let lists = [toolkits, tools];
    let kept = round_robin_take(&lists, MAX_NOTICE_LINES, usize::MAX, |_| 0);
    let [toolkits, tools] = lists;
    let mut lines: Vec<String> = toolkits.into_iter().take(kept[0]).collect();
    lines.extend(tools.into_iter().take(kept[1]));
    let hidden = total - lines.len();
    if hidden > 0 {
        lines.push(format!("({hidden} more not shown)"));
    }
    Some(lines.join("\n"))
}

/// The configured toolsets one pass built, and the toolkits it refused.
pub struct ConfiguredToolsets {
    pub toolsets: Vec<Arc<dyn Toolset>>,
    pub delegated_authorization: DelegatedAuthorizationCatalog,
    /// Toolkits left out for a refused setting, for the caller to report.
    pub left_out: Vec<LeftOutToolkit>,
}

pub async fn materialize_configured_toolsets_with_tokens_and_authorization(
    snapshot: &AdmittedToolSnapshot<'_>,
    policy: &Arc<ToolAdmissionPolicy>,
    delegated_tokens: &serde_json::Map<String, serde_json::Value>,
) -> Result<(Vec<Arc<dyn Toolset>>, DelegatedAuthorizationCatalog), ToolsetMaterializationError> {
    materialize_configured_toolsets_with_artifact_authority(
        snapshot,
        policy,
        delegated_tokens,
        None,
    )
    .await
}

/// The same materialization, with the live execution claim LENT to the one
/// family that needs it.
///
/// `artifacts` is an `Option` rather than a required argument because only the
/// ordinary agent path holds a claim that outlives assembly. A caller with
/// none passes `None` and gets exactly what it got before #906: an artifact
/// toolkit skipped with a warning naming it. That is deliberately not an
/// error — the toolkit is a real capability of the product that this runtime
/// cannot serve in that position, and refusing the whole profile would turn
/// one unavailable tool into an agent that stops answering.
///
/// These callers (pipelines, nested applications, direct tool calls) have no
/// opening notice to name a refused toolkit in, so a refused setting is an
/// `UnsupportedToolkit` ERROR here, carrying the reason — visible as
/// "configuration type is not supported" rather than a toolkit that silently
/// does nothing. The ordinary agent path uses
/// [`materialize_configured_toolsets_reporting_refusals`] instead.
pub async fn materialize_configured_toolsets_with_artifact_authority(
    snapshot: &AdmittedToolSnapshot<'_>,
    policy: &Arc<ToolAdmissionPolicy>,
    delegated_tokens: &serde_json::Map<String, serde_json::Value>,
    artifacts: Option<&ArtifactToolAuthority>,
) -> Result<(Vec<Arc<dyn Toolset>>, DelegatedAuthorizationCatalog), ToolsetMaterializationError> {
    materialize_configured_toolsets_with_authorities(
        snapshot,
        policy,
        delegated_tokens,
        artifacts,
        IndexToolSupport::Withheld(IndexToolsWithheld::NotServedOnThisPath),
    )
    .await
}

/// The same materialization, with both lent authorities: the claim for the
/// `artifact` family and the index tools' host for the indexing families
/// (ADR-0030 I1). Either may be withheld, with the consequences each family
/// documents: no artifact family (unless its index tools are composed, which
/// then stand alone), or no index tools.
pub async fn materialize_configured_toolsets_with_authorities(
    snapshot: &AdmittedToolSnapshot<'_>,
    policy: &Arc<ToolAdmissionPolicy>,
    delegated_tokens: &serde_json::Map<String, serde_json::Value>,
    artifacts: Option<&ArtifactToolAuthority>,
    index_tools: IndexToolSupport<'_>,
) -> Result<(Vec<Arc<dyn Toolset>>, DelegatedAuthorizationCatalog), ToolsetMaterializationError> {
    materialize_configured_toolsets_with_authorities_governed(
        snapshot,
        policy,
        delegated_tokens,
        artifacts,
        index_tools,
        None,
    )
    .await
}

/// [`materialize_configured_toolsets_with_authorities`] for a run that may
/// be governed (#1120). With `governed` set, every toolkit that holds a
/// provider credential is served through its adapter (no claim-time
/// credential reaches it) or refused as not governable; `None` is the legacy
/// path, unchanged.
pub async fn materialize_configured_toolsets_with_authorities_governed(
    snapshot: &AdmittedToolSnapshot<'_>,
    policy: &Arc<ToolAdmissionPolicy>,
    delegated_tokens: &serde_json::Map<String, serde_json::Value>,
    artifacts: Option<&ArtifactToolAuthority>,
    index_tools: IndexToolSupport<'_>,
    governed: Option<&Arc<GovernedOperationClient>>,
) -> Result<(Vec<Arc<dyn Toolset>>, DelegatedAuthorizationCatalog), ToolsetMaterializationError> {
    let materialized = materialize_with_refusals(
        RefusalPolicy::Strict,
        snapshot,
        policy,
        delegated_tokens,
        artifacts,
        index_tools,
        governed,
    )
    .await?;
    Ok((materialized.toolsets, materialized.delegated_authorization))
}

/// What a materialization does with a toolkit refused for one of its settings.
#[derive(Clone, Copy)]
enum RefusalPolicy {
    /// The ordinary turn: every skip is reported for the notice.
    Report,
    /// A nested agent or a pipeline (#3598): a setting the family cannot use
    /// (missing credential, unparsable settings) is left out and reported;
    /// every other refused setting refuses the build.
    LeaveOutUnusable,
    /// No notice at all (a direct tool run): any refused setting refuses the
    /// build.
    Strict,
}

/// The one egress-scoped pass every configured-toolset entry point runs,
/// with `refusals` deciding what a skip does. An unported family and an
/// unserved tool are quiet skips unless the policy reports them.
async fn materialize_with_refusals(
    refusals: RefusalPolicy,
    snapshot: &AdmittedToolSnapshot<'_>,
    policy: &Arc<ToolAdmissionPolicy>,
    delegated_tokens: &serde_json::Map<String, serde_json::Value>,
    artifacts: Option<&ArtifactToolAuthority>,
    index_tools: IndexToolSupport<'_>,
    governed: Option<&Arc<GovernedOperationClient>>,
) -> Result<ConfiguredToolsets, ToolsetMaterializationError> {
    let mut refusal = None;
    let mut left_out = Vec::new();
    // Every client a family builds here is bound to the run's egress policy.
    let mut materialized = crate::egress::scope(
        Arc::clone(policy.egress()),
        materialize_all(
            snapshot,
            policy,
            delegated_tokens,
            artifacts,
            index_tools,
            governed,
            &mut |reference, skip| match (refusals, skip) {
                (RefusalPolicy::Report, _) => {
                    left_out.push(LeftOutToolkit::new(reference, skip));
                }
                (RefusalPolicy::LeaveOutUnusable, ToolkitSkip::Setting(setting))
                    if setting.leaves_only_its_toolkit_out() =>
                {
                    left_out.push(LeftOutToolkit::new(reference, skip));
                }
                (
                    RefusalPolicy::LeaveOutUnusable | RefusalPolicy::Strict,
                    ToolkitSkip::Setting(setting),
                ) => {
                    refusal.get_or_insert(ToolsetMaterializationError::refused(setting));
                }
                (RefusalPolicy::LeaveOutUnusable | RefusalPolicy::Strict, _) => {}
            },
        ),
    )
    .await?;
    if let Some(error) = refusal {
        return Err(error);
    }
    materialized.left_out = left_out;
    Ok(materialized)
}

/// [`materialize_configured_toolsets_with_authorities_governed`] for a
/// caller with no opening notice of its own that still reports what it left
/// out to a root that has one (#3598): a nested agent, a saved pipeline and a
/// pipeline root's own toolkits.
///
/// A toolkit whose stored settings or credential its family cannot use
/// (`UnsupportedSetting::is_invalid_configuration`, for example a Jira
/// toolkit saved with no credential), or a provider toolkit this run cannot
/// use (#3992, `UnsupportedSetting::leaves_only_its_toolkit_out`), is left
/// out and returned in
/// `left_out`, so the caller names it on the root's notice as #3578 does
/// for an ordinary turn. Every other refused setting (plain HTTP,
/// `verify_ssl=false`, a reserved header, a toolkit a governed run cannot
/// govern) still refuses the build, as on the strict path.
pub async fn materialize_configured_toolsets_leaving_out_unusable(
    snapshot: &AdmittedToolSnapshot<'_>,
    policy: &Arc<ToolAdmissionPolicy>,
    delegated_tokens: &serde_json::Map<String, serde_json::Value>,
    artifacts: Option<&ArtifactToolAuthority>,
    index_tools: IndexToolSupport<'_>,
    governed: Option<&Arc<GovernedOperationClient>>,
) -> Result<ConfiguredToolsets, ToolsetMaterializationError> {
    materialize_with_refusals(
        RefusalPolicy::LeaveOutUnusable,
        snapshot,
        policy,
        delegated_tokens,
        artifacts,
        index_tools,
        governed,
    )
    .await
}

/// The ordinary agent path: build every configured toolkit, and REPORT the
/// ones refused for a setting this runtime does not honour instead of
/// failing the agent, so the run can name them
/// ([`left_out_toolkits_notice_text`]).
pub async fn materialize_configured_toolsets_reporting_refusals(
    snapshot: &AdmittedToolSnapshot<'_>,
    policy: &Arc<ToolAdmissionPolicy>,
    delegated_tokens: &serde_json::Map<String, serde_json::Value>,
    artifacts: Option<&ArtifactToolAuthority>,
    index_tools: IndexToolSupport<'_>,
) -> Result<ConfiguredToolsets, ToolsetMaterializationError> {
    materialize_configured_toolsets_reporting_refusals_governed(
        snapshot,
        policy,
        delegated_tokens,
        artifacts,
        index_tools,
        None,
    )
    .await
}

/// [`materialize_configured_toolsets_reporting_refusals`] for a run that may
/// be governed (#1120); a toolkit no adapter governs is REPORTED as
/// `toolkit_not_governable`. `None` is the legacy path, unchanged.
pub async fn materialize_configured_toolsets_reporting_refusals_governed(
    snapshot: &AdmittedToolSnapshot<'_>,
    policy: &Arc<ToolAdmissionPolicy>,
    delegated_tokens: &serde_json::Map<String, serde_json::Value>,
    artifacts: Option<&ArtifactToolAuthority>,
    index_tools: IndexToolSupport<'_>,
    governed: Option<&Arc<GovernedOperationClient>>,
) -> Result<ConfiguredToolsets, ToolsetMaterializationError> {
    materialize_with_refusals(
        RefusalPolicy::Report,
        snapshot,
        policy,
        delegated_tokens,
        artifacts,
        index_tools,
        governed,
    )
    .await
}

async fn materialize_all(
    snapshot: &AdmittedToolSnapshot<'_>,
    policy: &Arc<ToolAdmissionPolicy>,
    delegated_tokens: &serde_json::Map<String, serde_json::Value>,
    artifacts: Option<&ArtifactToolAuthority>,
    index_tools: IndexToolSupport<'_>,
    governed: Option<&Arc<GovernedOperationClient>>,
    on_refused: &mut (dyn FnMut(&FrozenToolReference<'_>, ToolkitSkip<'_>) + Send),
) -> Result<ConfiguredToolsets, ToolsetMaterializationError> {
    if snapshot.len() > MAX_AGENT_TOOLSETS {
        return Err(resource_exhausted());
    }
    let mut toolsets = Vec::new();
    let mut delegated_authorization = DelegatedAuthorizationCatalog::default();
    // #4028: Main left these out at admission (their credential is gone).
    // Nothing is built for them; the run names them, as a toolkit refused
    // for a missing credential here would be.
    for reference in snapshot.left_out() {
        tracing::warn!(
            event = "agent_toolkit_refused",
            reason_code = super::snapshot::CREDENTIAL_UNAVAILABLE_CODE,
            toolkit_type = reference.tool_type(),
            toolkit_id = ?reference.tool_id(),
            "agent toolkit credential is unavailable; the toolkit was left out"
        );
        on_refused(
            reference,
            ToolkitSkip::Setting(UnsupportedSetting::CredentialUnavailable),
        );
    }
    for reference in snapshot
        .iter()
        .filter(|reference| reference.kind() == FrozenToolKind::Configured)
    {
        // The `memory` toolkit (unit M9) has no family half: its authority is
        // the lent vector token, like the index tools.
        // (Spelled as a literal: the Go drift check reads this dispatch.)
        if reference.tool_type() == "memory" {
            if let Some(toolset) = memory_toolset_for(reference, policy, index_tools, on_refused)? {
                toolsets.push(Arc::new(toolset) as Arc<dyn Toolset>);
                report_unserved_selected_tools(reference, policy, artifacts, false, on_refused);
            }
            continue;
        }
        let index_toolset = index_toolset_for(reference, policy, index_tools)?;
        // With the index toolset composed, two toolkits have no family half
        // to build: one whose stored selection names index tools only (none
        // of the family's own tools are selected, so the family would refuse
        // the selection), and an `artifact` toolkit on a path that lends no
        // artifact authority (the family is skipped there; its index tools
        // are not). Without the index toolset both keep their old answer.
        //
        // A family half that is REFUSED (an unsupported setting, reported to
        // the run) or SKIPPED (a selection or family this runtime does not
        // serve) is left out alone: the toolkit's index tools, which depend
        // on none of the family's settings, are still served (review round
        // 2). Without an index toolset such a toolkit is omitted as before.
        // The selection's unserved tools are reported for a built family or
        // stand-alone index tools; a REFUSED toolkit only at toolkit level (C3).
        let mut report_selection = false;
        let stand_alone = index_toolset
            .as_ref()
            .map(|_| index_tools_stand_alone(reference, artifacts))
            .transpose()?
            .flatten();
        let family = if let Some(selection_index_only) = stand_alone {
            report_selection = selection_index_only;
            None
        } else {
            match materialize(reference, policy, delegated_tokens, artifacts, governed).await {
                Ok((toolset, authorization)) => {
                    delegated_authorization
                        .merge(authorization)
                        .map_err(|()| invalid_configuration())?;
                    report_selection = true;
                    Some(toolset)
                }
                Err(error) => {
                    leave_family_out(reference, error, index_toolset.is_some(), on_refused)?;
                    None
                }
            }
        };
        if report_selection {
            report_unserved_selected_tools(
                reference,
                policy,
                artifacts,
                index_toolset.is_some(),
                on_refused,
            );
        }
        let toolset: Arc<dyn Toolset> = match (family, index_toolset) {
            (Some(family), Some(index)) => Arc::new(CompositeToolset::new(
                reference.toolkit_name(),
                vec![family, Arc::new(index)],
            )),
            (Some(family), None) => family,
            (None, Some(index)) => Arc::new(CompositeToolset::new(
                reference.toolkit_name(),
                vec![Arc::new(index)],
            )),
            (None, None) => continue,
        };
        toolsets.push(toolset);
    }
    Ok(ConfiguredToolsets {
        toolsets,
        delegated_authorization,
        left_out: Vec::new(),
    })
}

/// Report a family half that was not built: refused for a setting (named to
/// the run) or skipped as unsupported. On this reporting path a toolkit whose
/// stored settings or credential its family cannot parse arrives here as a
/// refused setting too (#3578: `settings_invalid`, `CredentialMissing`), so
/// one misconfigured toolkit is left out and named, as v1 does. A client or
/// tool-definition build failure, a governed redemption failure, a resource
/// limit or an unavailable dependency still fails the run. A nested agent or
/// a pipeline leaves it out too and names it on its root's notice (#3598,
/// [`materialize_configured_toolsets_leaving_out_unusable`]); a direct tool
/// run, which has nothing to run without it, refuses it with its reason.
fn leave_family_out(
    reference: &FrozenToolReference<'_>,
    error: ToolsetMaterializationError,
    index_tools_kept: bool,
    on_refused: &mut (dyn FnMut(&FrozenToolReference<'_>, ToolkitSkip<'_>) + Send),
) -> Result<(), ToolsetMaterializationError> {
    if let Some(setting) = error.refusal {
        tracing::warn!(
            event = "agent_toolkit_refused",
            reason_code = "unsupported_setting",
            toolkit_type = reference.tool_type(),
            toolkit_id = ?reference.tool_id(),
            reason = setting.reason(),
            index_tools_kept,
            "agent toolkit configuration is refused or unusable; the toolkit's own tools were left out"
        );
        on_refused(reference, ToolkitSkip::Setting(setting));
        return Ok(());
    }
    if error.code() != ToolsetMaterializationErrorCode::UnsupportedToolkit {
        return Err(error);
    }
    tracing::warn!(
        event = "agent_toolkit_skipped",
        reason_code = "unsupported_toolkit_family",
        toolkit_type = reference.tool_type(),
        toolkit_id = ?reference.tool_id(),
        index_tools_kept,
        "agent toolkit is unavailable in this runtime and its own tools were omitted from the native toolsets"
    );
    on_refused(
        reference,
        ToolkitSkip::UnsupportedFamily { index_tools_kept },
    );
    Ok(())
}

/// The `memory` toolkit's toolset when the host lends an authority that
/// serves memory; `None` otherwise, logged with the reason (the toolkit is
/// then skipped, as it was before the family existed).
fn memory_toolset_for(
    reference: &FrozenToolReference<'_>,
    policy: &Arc<ToolAdmissionPolicy>,
    index_tools: IndexToolSupport<'_>,
    on_refused: &mut (dyn FnMut(&FrozenToolReference<'_>, ToolkitSkip<'_>) + Send),
) -> Result<Option<adk_tool::BasicToolset>, ToolsetMaterializationError> {
    let authority = match index_tools {
        IndexToolSupport::Lent(authority) if authority.host().serves_memory() => authority,
        IndexToolSupport::Lent(_) => {
            tracing::warn!(
                event = "agent_toolkit_skipped",
                reason_code = "no_memory_embedding_model",
                toolkit_type = reference.tool_type(),
                toolkit_id = ?reference.tool_id(),
                "the memory toolkit needs the deployment's memory embedding model (runtime.json memory_embedding_model); it was skipped"
            );
            return Ok(None);
        }
        IndexToolSupport::Withheld(reason) => {
            if reason.is_warning() {
                tracing::warn!(
                    event = "agent_toolkit_skipped",
                    reason_code = reason.reason_code(),
                    toolkit_type = reference.tool_type(),
                    toolkit_id = ?reference.tool_id(),
                    "the memory toolkit needs the vector store and the claim's vector token; it was skipped"
                );
            } else {
                tracing::info!(
                    event = "agent_toolkit_skipped",
                    reason_code = reason.reason_code(),
                    toolkit_type = reference.tool_type(),
                    toolkit_id = ?reference.tool_id(),
                    "the memory toolkit is not served on this path; it was skipped"
                );
            }
            return Ok(None);
        }
    };
    let settings = reference.settings().ok_or_else(invalid_configuration)?;
    build_memory_toolset(
        reference.toolkit_name(),
        reference.tool_id(),
        settings,
        policy,
        authority,
    )
    .map(Some)
    .or_else(|error| {
        // A setting the user can fix skips THIS toolkit with a visible
        // reason (the run's notice names it); it never fails the run.
        let setting = match error {
            MemoryToolsetError::InvalidNamespace => UnsupportedSetting::MemoryNamespace,
            MemoryToolsetError::InvalidScope => UnsupportedSetting::MemoryScope,
            MemoryToolsetError::InvalidSelection => UnsupportedSetting::MemorySelection,
            MemoryToolsetError::Invalid => return Err(invalid_configuration()),
            MemoryToolsetError::ResourceExhausted => return Err(resource_exhausted()),
        };
        tracing::warn!(
            event = "agent_toolkit_refused",
            reason_code = "invalid_memory_setting",
            toolkit_type = reference.tool_type(),
            toolkit_id = ?reference.tool_id(),
            reason = setting.reason(),
            "the memory toolkit's settings are malformed; the toolkit was left out"
        );
        on_refused(reference, ToolkitSkip::Setting(setting));
        Ok(None)
    })
}

const REASON_NOT_PORTED: &str = "this tool is not available on this worker yet, so it was left out";
const REASON_NEEDS_FILE_STORE: &str =
    "this tool needs the platform file store, which this run does not lend, so it was left out";
const REASON_NEEDS_WAIT_AUTHORITY: &str = "this tool needs the platform to admit a wait for the run, which this run does not offer (a cloud chat run does), so it was left out";
const REASON_INDEX_RUN: &str =
    "starting an index run is not a chat tool on this worker; use the toolkit's index action";
const REASON_INDEX_TOOLS: &str = "the index tools are not available for this toolkit on this path";
const REASON_POLICY: &str = "this tool is blocked by this deployment's policy";

/// The stored selection's tools a family does not serve, for the run's
/// notice: `(name, needs_file_store)`. `catalog` is the family's whole served
/// list with, per tool, whether it needs the run's file store; a selected name
/// outside it is not ported, and one that needs the file store is omitted when
/// the run lends none. ONE rule for every family (review round 2: it was eight
/// per-family copies).
fn omitted_selection(
    catalog: &[(&'static str, bool)],
    selected: &[Box<str>],
    file_store: bool,
) -> Vec<(String, bool)> {
    selected
        .iter()
        .filter_map(
            |name| match catalog.iter().find(|(served, _)| *served == name.as_ref()) {
                None => Some((name.to_string(), false)),
                Some((_, true)) if !file_store => Some((name.to_string(), true)),
                Some(_) => None,
            },
        )
        .collect()
}

/// The served tool list of a configured family, from the family's own tool
/// list (so it cannot drift from what the family builds); `None` for a type
/// this runtime does not build here (`openapi`, whose tools are the stored
/// spec's operations, and any unported family). Live 4.45.0: the Office
/// families had none, so a selected tool they did not serve vanished with no
/// notice. `materialize_tests::every_served_family_reports_an_unknown_selected_tool`
/// fails for the next family added without one.
#[allow(
    clippy::too_many_lines,
    reason = "one dispatch table over the toolkit families; each arm is a call"
)]
fn family_tool_catalog(tool_type: &str) -> Option<Vec<(&'static str, bool)>> {
    use super::families::{
        ado_boards, ado_plans, ado_repos, ado_wiki, imagegen, zephyr_enterprise, zephyr_essential,
        zephyr_scale,
    };
    Some(match tool_type {
        "ado_boards" => ado_boards::tools::tool_catalog(),
        "ado_plans" => ado_plans::tools::tool_catalog(),
        "ado_repos" => ado_repos::tools::tool_catalog(),
        "ado_wiki" => ado_wiki::tools::tool_catalog(),
        "aha" => aha::tools::tool_catalog(),
        "analyse_jira" => analyse_jira::tools::tool_catalog(),
        "artifact" => artifact::tools::tool_catalog(),
        "azure" => azure::tools::tool_catalog(),
        "azure_search" => azure_search::tools::tool_catalog(),
        "bigquery" => bigquery::tools::tool_catalog(),
        "bitbucket" => bitbucket::tools::tool_catalog(),
        "carrier" => carrier::tools::tool_catalog(),
        "confluence" => confluence::tools::tool_catalog(),
        #[cfg(feature = "toolkit-delta-lake")]
        "delta_lake" => delta_lake::tools::tool_catalog(),
        #[cfg(feature = "toolkit-office")]
        "docx" => docx::schema::tool_catalog(),
        "elastic" => elastic::tools::tool_catalog(),
        "figma" => figma::tools::tool_catalog(),
        "gcp" => gcp::tools::tool_catalog(),
        "github" => github::tools::tool_catalog(),
        "gitlab" => gitlab::tools::tool_catalog(),
        "gitlab_org" => gitlab_org::tools::tool_catalog(),
        "google_places" => google_places::tools::tool_catalog(),
        "imagegen" => imagegen::tool_catalog(),
        "jira" => jira::tools::tool_catalog(),
        "k8s" => kubernetes::tools::tool_catalog(),
        "keycloak" => keycloak::tools::tool_catalog(),
        "memory" => MemoryToolName::ALL
            .iter()
            .map(|tool| (tool.as_str(), false))
            .collect(),
        "outlook" => outlook::tools::tool_catalog(),
        "outlook_calendar" => outlook_calendar::tools::tool_catalog(),
        "postman" => postman::tools::tool_catalog(),
        #[cfg(feature = "toolkit-office")]
        "pptx" => pptx::schema::tool_catalog(),
        "qtest" => qtest::tools::tool_catalog(),
        "rally" => rally::tools::tool_catalog(),
        "report_portal" => report_portal::tools::tool_catalog(),
        "salesforce" => salesforce::tools::tool_catalog(),
        "service_now" => service_now::tools::tool_catalog(),
        "sharepoint" => sharepoint::tools::tool_catalog(),
        "slack" => slack::tools::tool_catalog(),
        "sonar" => sonar::tools::tool_catalog(),
        #[cfg(feature = "toolkit-sql")]
        "sql" => sql::tools::tool_catalog(),
        "testio" => testio::tools::tool_catalog(),
        "testrail" => testrail::tools::tool_catalog(),
        #[cfg(feature = "toolkit-office")]
        "xlsx" => xlsx::schema::tool_catalog(),
        "xray_cloud" => xray_cloud::tools::tool_catalog(),
        "yagmail" => yagmail::tools::tool_catalog(),
        "zephyr" => zephyr::tools::tool_catalog(),
        "zephyr_enterprise" => zephyr_enterprise::tools::tool_catalog(),
        "zephyr_essential" => zephyr_essential::tools::tool_catalog(),
        "zephyr_scale" => zephyr_scale::tools::tool_catalog(),
        "zephyr_squad" => zephyr_squad::tools::tool_catalog(),
        "web" => web::web_tool_catalog(),
        "tavily" => web::tavily_toolkit::tool_catalog(),
        "host_intel" => web::host_intel_tool_catalog(),
        "browser" => browser::browser_tool_catalog(),
        _ => return None,
    })
}

/// The tools of `tool_type` that are catalogued but built only for a run that
/// lends the wait authority (ADR-0045 Amendment 1): not the file store, so
/// they are not in the catalogue's flag. A path without it reports them.
#[must_use]
pub fn wait_bound_tools(tool_type: &str) -> &'static [&'static str] {
    match tool_type {
        "github" => &[super::families::github::external_wait::WAIT_FOR_CI],
        _ => &[],
    }
}

/// Whether `tool_name` of `tool_type` acts through the run's file store (the
/// Office host): the family builds it only when the host is lent. The hosts
/// (the agent assembly, a direct call) read this so the build, the discovery
/// and the call agree (review round 3).
#[must_use]
pub fn tool_needs_file_store(tool_type: &str, tool_name: &str) -> bool {
    family_tool_catalog(tool_type).is_some_and(|catalog| {
        catalog
            .iter()
            .any(|(name, needs)| *needs && *name == tool_name)
    })
}

/// The tools of `tool_type` that need the run's file store (empty for a
/// family with none, or one this runtime does not build).
#[must_use]
pub fn file_store_tools(tool_type: &str) -> Vec<&'static str> {
    family_tool_catalog(tool_type)
        .unwrap_or_default()
        .into_iter()
        .filter_map(|(name, needs)| needs.then_some(name))
        .collect()
}

/// Whether a configured toolkit would build a tool that needs the file
/// store: one of its selected tools does, or (an absent or empty selection
/// meaning every tool) any tool of its family does.
#[must_use]
pub fn toolkit_needs_file_store(
    tool_type: &str,
    settings: Option<&serde_json::Map<String, serde_json::Value>>,
) -> bool {
    let selected: Vec<&str> = settings
        .and_then(|settings| settings.get("selected_tools"))
        .and_then(serde_json::Value::as_array)
        .map(|names| names.iter().filter_map(serde_json::Value::as_str).collect())
        .unwrap_or_default();
    if selected.is_empty() {
        return family_tool_catalog(tool_type)
            .is_some_and(|catalog| catalog.iter().any(|(_, needs)| *needs));
    }
    selected
        .iter()
        .any(|name| tool_needs_file_store(tool_type, name))
}

/// The stored settings with the selected names the family does not serve
/// removed, when at least one served name remains; `None` when nothing
/// needs removing (or nothing would remain, which the family itself answers
/// as before: an empty selection must never widen to "every tool").
///
/// Several families refuse a selection naming any tool they do not serve
/// (`slack`, `postman`, ...): one stale or SDK-only name then left the whole
/// toolkit out with no notice. Pruned here, the toolkit is built with the
/// tools it does serve and each removed name is reported by
/// [`report_unserved_selected_tools`]. Index tools are kept: they belong to
/// the composed index toolset, and every family already knows them.
fn prune_unserved_selection(
    reference: &FrozenToolReference<'_>,
    settings: &serde_json::Map<String, serde_json::Value>,
) -> Option<serde_json::Map<String, serde_json::Value>> {
    let pruned = prune_unserved_names(reference, settings)?;
    let kept = pruned.get("selected_tools")?.as_array()?;
    kept.iter()
        .filter_map(serde_json::Value::as_str)
        .any(|name| !super::families::index_tools::is_sdk_index_tool_name(name.trim()))
        .then_some(pruned)
}

/// The stored settings with every selected name the family does not serve
/// removed (index tools are kept); `None` when nothing is removed, when an
/// entry is malformed (the family refuses it) or when nothing would remain.
fn prune_unserved_names(
    reference: &FrozenToolReference<'_>,
    settings: &serde_json::Map<String, serde_json::Value>,
) -> Option<serde_json::Map<String, serde_json::Value>> {
    let catalog = family_tool_catalog(reference.tool_type())?;
    let names = settings.get("selected_tools")?.as_array()?;
    let served = |name: &str| {
        catalog.iter().any(|(tool, _)| *tool == name)
            || super::families::index_tools::is_sdk_index_tool_name(name)
    };
    let mut kept = Vec::with_capacity(names.len());
    for value in names {
        // A malformed entry is the family's to refuse, as before.
        let name = value.as_str()?;
        if served(name.trim()) {
            kept.push(value.clone());
        }
    }
    if kept.len() == names.len() || kept.is_empty() {
        return None;
    }
    let mut pruned = settings.clone();
    pruned.insert("selected_tools".to_owned(), serde_json::Value::Array(kept));
    Some(pruned)
}

/// Report each tool of the stored selection that the built toolkit does not
/// serve, and each one the deployment's policy blocks. Before this the only
/// trace was one worker log line with COUNTS (`selected_count=5
/// materialized_count=2`): the person who enabled five tools saw an agent
/// with two, and nobody could say which three.
///
/// Run by the reporting materializer ONLY; other callers (direct, pipeline)
/// neither collect nor compute it. Index tools the composed index toolset
/// serves are not omissions.
fn report_unserved_selected_tools(
    reference: &FrozenToolReference<'_>,
    policy: &ToolAdmissionPolicy,
    artifacts: Option<&ArtifactToolAuthority>,
    index_tools_composed: bool,
    on_refused: &mut (dyn FnMut(&FrozenToolReference<'_>, ToolkitSkip<'_>) + Send),
) {
    let selected: Vec<Box<str>> = reference
        .settings()
        .and_then(|settings| settings.get("selected_tools"))
        .and_then(serde_json::Value::as_array)
        .map(|names| {
            names
                .iter()
                .filter_map(serde_json::Value::as_str)
                .map(Box::from)
                .collect()
        })
        .unwrap_or_default();
    let file_store = artifacts.and_then(ArtifactToolAuthority::office).is_some();
    let Some(catalog) = family_tool_catalog(reference.tool_type()) else {
        return;
    };
    let unserved = omitted_selection(&catalog, &selected, file_store);
    let mut omitted: Vec<(String, LeftOutReason, &'static str)> = Vec::new();
    omitted.extend(withheld_by_access(reference, &selected));
    for (name, needs_file_store) in unserved {
        if super::families::index_tools::is_sdk_index_tool_name(&name) {
            if name == "index_data" {
                omitted.push((name, LeftOutReason::ToolNotServed, REASON_INDEX_RUN));
            } else if !index_tools_composed {
                omitted.push((name, LeftOutReason::ToolNotServed, REASON_INDEX_TOOLS));
            }
        } else if needs_file_store {
            omitted.push((name, LeftOutReason::ToolNotServed, REASON_NEEDS_FILE_STORE));
        } else {
            omitted.push((name, LeftOutReason::ToolNotServed, REASON_NOT_PORTED));
        }
    }
    // Catalogued, but built only for a run that lends the wait authority.
    if artifacts
        .and_then(ArtifactToolAuthority::external_waits)
        .is_none()
    {
        for name in &selected {
            if wait_bound_tools(reference.tool_type()).contains(&name.as_ref()) {
                omitted.push((
                    name.to_string(),
                    LeftOutReason::ToolNotServed,
                    REASON_NEEDS_WAIT_AUTHORITY,
                ));
            }
        }
    }
    // Served but blocked by policy: its own cause, not "not ported".
    for name in &selected {
        if !omitted.iter().any(|(omitted, ..)| omitted == name.as_ref())
            && policy.tool_decision(reference.tool_type(), name)
                != crate::toolkits::policy::ToolAdmissionDecision::Allowed
        {
            omitted.push((
                name.to_string(),
                LeftOutReason::ToolBlockedByPolicy,
                REASON_POLICY,
            ));
        }
    }
    omitted.sort();
    omitted.dedup();
    for (name, cause, reason) in &omitted {
        on_refused(
            reference,
            ToolkitSkip::Tool {
                name,
                cause: *cause,
                reason,
            },
        );
    }
}

/// The selected tools that the toolkit's own read only access withholds, for
/// the run's notice ([`AccessScope`]).
fn withheld_by_access(
    reference: &FrozenToolReference<'_>,
    selected: &[Box<str>],
) -> Vec<(String, LeftOutReason, &'static str)> {
    let Some(Ok(Some(access))) = reference
        .settings()
        .map(|settings| AccessScope::of(reference.tool_type(), settings))
    else {
        return Vec::new();
    };
    selected
        .iter()
        .filter(|name| access.withholds(name.trim()))
        .map(|name| {
            (
                name.to_string(),
                LeftOutReason::ToolNotServed,
                REASON_READ_ONLY,
            )
        })
        .collect()
}

/// Whether, with the index toolset composed, this toolkit has no family
/// half: `Some(true)` when its stored selection is index-only (its other
/// names, if any, are then reported as tools left out), `Some(false)` when it
/// is an `artifact` toolkit on a path lending no artifact authority (logged,
/// since the family's own tools are then left out while its index tools are
/// served), `None` when the family half is built.
fn index_tools_stand_alone(
    reference: &FrozenToolReference<'_>,
    artifacts: Option<&ArtifactToolAuthority>,
) -> Result<Option<bool>, ToolsetMaterializationError> {
    let settings = reference.settings().ok_or_else(invalid_configuration)?;
    if selection_is_index_only(settings).map_err(|_| invalid_configuration())? {
        return Ok(Some(true));
    }
    // A selection of index tools plus names the family does not serve (jira
    // `["search_index", "made_up"]`) is index-only too once those names are
    // pruned (review C4): the index tools are served and `made_up` is reported
    // as a tool left out, never as a family this runtime does not port.
    if let Some(pruned) = prune_unserved_names(reference, settings)
        && selection_is_index_only(&pruned).map_err(|_| invalid_configuration())?
    {
        return Ok(Some(true));
    }
    if reference.tool_type() == "artifact" && artifacts.is_none() {
        tracing::warn!(
            event = "agent_toolkit_tools_skipped",
            reason_code = "no_artifact_authority",
            toolkit_type = reference.tool_type(),
            toolkit_id = ?reference.tool_id(),
            "this path lends no artifact authority, so the artifact toolkit serves only its index tools"
        );
        return Ok(Some(false));
    }
    Ok(None)
}

/// The index toolset of an indexing family whose frozen toolkit carries
/// Main's catalog, when the host lends an authority (ADR-0030 I1); `None`
/// otherwise — logged with the host's reason when a catalog is present and
/// the authority is withheld.
fn index_toolset_for(
    reference: &FrozenToolReference<'_>,
    policy: &Arc<ToolAdmissionPolicy>,
    index_tools: IndexToolSupport<'_>,
) -> Result<Option<adk_tool::BasicToolset>, ToolsetMaterializationError> {
    let Some(catalog) = reference
        .indexes()
        .filter(|_| is_index_family(reference.tool_type()))
    else {
        return Ok(None);
    };
    let authority = match index_tools {
        IndexToolSupport::Lent(authority) => authority,
        IndexToolSupport::Withheld(reason) => {
            if reason.is_warning() {
                tracing::warn!(
                    event = "agent_index_tools_unavailable",
                    reason_code = reason.reason_code(),
                    toolkit_type = reference.tool_type(),
                    toolkit_id = ?reference.tool_id(),
                    "{}",
                    reason.message()
                );
            } else {
                tracing::info!(
                    event = "agent_index_tools_unavailable",
                    reason_code = reason.reason_code(),
                    toolkit_type = reference.tool_type(),
                    toolkit_id = ?reference.tool_id(),
                    "{}",
                    reason.message()
                );
            }
            return Ok(None);
        }
    };
    // A catalog Main froze that this runtime cannot read is a disagreement
    // between the two freeze rules (both sides apply `indexcatalog`'s entry
    // rule and its 1024-entry cap), not a configuration the user can fix:
    // the toolkit's index tools are left out with a warning and the family's
    // own tools are served (review round 2).
    let catalog = match IndexCatalog::parse(catalog) {
        Ok(catalog) => catalog,
        Err(error) => {
            tracing::warn!(
                event = "agent_index_tools_unavailable",
                reason_code = "invalid_catalog",
                toolkit_type = reference.tool_type(),
                toolkit_id = ?reference.tool_id(),
                error = %error,
                "the toolkit's frozen index catalog is not readable; its index tools were left out"
            );
            return Ok(None);
        }
    };
    let settings = reference.settings().ok_or_else(invalid_configuration)?;
    // A toolkit without an id cannot be addressed by Main's index delete
    // flow, which `remove_index` runs through; Main freezes every configured
    // toolkit with one.
    let toolkit_id = reference.tool_id().ok_or_else(invalid_configuration)?;
    build_index_toolset(
        reference.toolkit_name(),
        toolkit_id,
        reference.tool_type(),
        settings,
        catalog,
        policy,
        authority,
    )
    .map(Some)
    .map_err(|error| match error.code() {
        IndexToolsetErrorCode::InvalidConfiguration => invalid_configuration(),
        IndexToolsetErrorCode::ResourceExhausted => resource_exhausted(),
    })
}

/// Build the family half of one toolkit. A type with the Access setting
/// ([`super::toolkit_access`]) is built from the tools its access allows and
/// comes back behind the guard that judges each call again, on every path: a
/// chat, a pipeline, a nested agent, a direct run and a governed run.
async fn materialize(
    reference: &FrozenToolReference<'_>,
    policy: &Arc<ToolAdmissionPolicy>,
    delegated_tokens: &serde_json::Map<String, serde_json::Value>,
    artifacts: Option<&ArtifactToolAuthority>,
    governed: Option<&Arc<GovernedOperationClient>>,
) -> Result<(Arc<dyn Toolset>, DelegatedAuthorizationCatalog), ToolsetMaterializationError> {
    if reference.kind() != FrozenToolKind::Configured {
        return Err(unsupported_toolkit());
    }
    let stored = reference.settings().ok_or_else(invalid_configuration)?;
    let access = AccessScope::of(reference.tool_type(), stored).map_err(|RulesMissing| {
        ToolsetMaterializationError::refused(UnsupportedSetting::AccessRulesMissing)
    })?;
    let Some(access) = access else {
        return materialize_family(
            reference,
            stored,
            policy,
            delegated_tokens,
            artifacts,
            governed,
        )
        .await;
    };
    let allowed = access.narrow(stored).map_err(|NothingAllowed| {
        ToolsetMaterializationError::refused(UnsupportedSetting::AccessReadOnly)
    })?;
    let (toolset, authorization) = materialize_family(
        reference,
        &allowed,
        policy,
        delegated_tokens,
        artifacts,
        governed,
    )
    .await?;
    Ok((access.guard(toolset), authorization))
}

#[allow(
    clippy::too_many_lines,
    reason = "one dispatch table over the toolkit families; each arm is a call"
)]
async fn materialize_family(
    reference: &FrozenToolReference<'_>,
    stored: &serde_json::Map<String, serde_json::Value>,
    policy: &Arc<ToolAdmissionPolicy>,
    delegated_tokens: &serde_json::Map<String, serde_json::Value>,
    artifacts: Option<&ArtifactToolAuthority>,
    governed: Option<&Arc<GovernedOperationClient>>,
) -> Result<(Arc<dyn Toolset>, DelegatedAuthorizationCatalog), ToolsetMaterializationError> {
    let pruned = prune_unserved_selection(reference, stored);
    let settings = pruned.as_ref().unwrap_or(stored);
    let name = reference.toolkit_name();
    // The platform side of the attachment tools (files and pictures), when the
    // path lends the artifact authority with its Office capability.
    let attachments = artifacts
        .and_then(ArtifactToolAuthority::office)
        .map(|host| AttachmentHost::new(Arc::clone(host)));
    // A provider toolkit (#4015) on a governed run (ADR-0039 A1.6): admitted
    // with the governed allowlist's tools only, through the bridge, which
    // enforces the same list. A type with none (`wiki_query`), or a toolkit
    // that selects none of them, is left out under ADR-0039's named refusal
    // with the sentence that says why. It holds no credential here, so it
    // never goes to a credential adapter.
    if governed.is_some() && provider::is_provider_toolkit_type(reference.tool_type()) {
        let Some(allowed) = provider::governed_provider_tools(reference.tool_type()) else {
            return Err(ToolsetMaterializationError::refused(
                UnsupportedSetting::ProviderToolkitNotGoverned,
            ));
        };
        let toolset =
            materialize_provider(reference, name, settings, policy, artifacts, Some(allowed))
                .await?;
        return Ok((toolset, DelegatedAuthorizationCatalog::default()));
    }
    // A governed run's GitHub toolkit (ADR-0045 Amendment 1, A1.6) holds one
    // tool, `wait_for_ci`, and no credential: the main service polls, with a
    // token the credential broker decides for each poll. Every other GitHub
    // tool is absent.
    if governed.is_some() && reference.tool_type() == "github" {
        return github_wait::wait_toolset(
            name,
            reference.tool_id(),
            settings,
            policy,
            artifacts.and_then(ArtifactToolAuthority::external_waits),
        )
        .map(|toolset| (toolset, DelegatedAuthorizationCatalog::default()))
        .map_err(|error| match error {
            GovernedError::ToolkitNotGovernable => {
                ToolsetMaterializationError::refused(UnsupportedSetting::ToolkitNotGovernable)
            }
            _ => invalid_configuration(),
        });
    }
    // A governed run (#1120): no claim-time credential reaches a family.
    // A credentialed toolkit is served through its adapter, per invocation,
    // or refused as not governable.
    if let Some(governed) = governed
        && !is_credential_free(reference.tool_type())
    {
        let office = artifacts.and_then(ArtifactToolAuthority::office);
        let spec = GovernedToolkitSpec::new(
            name,
            reference.tool_type(),
            reference.tool_id(),
            settings,
            policy,
        )
        .with_hosts(attachments.as_ref(), office);
        return governed
            .toolset(&spec)
            .map(|toolset| (toolset, DelegatedAuthorizationCatalog::default()))
            .map_err(|error| match error {
                GovernedError::ToolkitNotGovernable => {
                    ToolsetMaterializationError::refused(UnsupportedSetting::ToolkitNotGovernable)
                }
                _ => invalid_configuration(),
            });
    }
    if reference.tool_type() == "artifact" {
        let toolset = materialize_artifact(name, settings, policy, artifacts)?;
        return Ok((toolset, DelegatedAuthorizationCatalog::default()));
    }
    #[cfg(feature = "toolkit-office")]
    if matches!(reference.tool_type(), "pptx" | "docx" | "xlsx") {
        let toolset = materialize_office(reference.tool_type(), name, settings, policy, artifacts)?;
        return Ok((toolset, DelegatedAuthorizationCatalog::default()));
    }
    if reference.tool_type() == "github" {
        let toolset = materialize_github(name, reference.tool_id(), settings, policy, artifacts)?;
        return Ok((toolset, DelegatedAuthorizationCatalog::default()));
    }
    if reference.tool_type() == "imagegen" {
        return materialize_imagegen(name, settings, policy, artifacts)
            .map(|toolset| (toolset, DelegatedAuthorizationCatalog::default()));
    }
    if matches!(reference.tool_type(), "web" | "host_intel" | "tavily") {
        let toolset = materialize_web(reference.tool_type(), name, settings, policy, artifacts)?;
        return Ok((toolset, DelegatedAuthorizationCatalog::default()));
    }
    if reference.tool_type() == "browser" {
        let toolset = materialize_browser(name, settings, policy, artifacts)?;
        return Ok((toolset, DelegatedAuthorizationCatalog::default()));
    }
    // The provider toolkits (#3992), through the bridge. The literal types
    // are what the Go capability drift check reads; provider_tests pins them
    // to PROVIDER_TOOLKIT_TYPES.
    if reference.tool_type() == "wikis_query"
        || reference.tool_type() == "inventory_search"
        || reference.tool_type() == "wiki_query"
    {
        let toolset =
            materialize_provider(reference, name, settings, policy, artifacts, None).await?;
        return Ok((toolset, DelegatedAuthorizationCatalog::default()));
    }
    if matches!(
        reference.tool_type(),
        "aha"
            | "analyse_jira"
            | "bigquery"
            | "bitbucket"
            | "carrier"
            | "confluence"
            | "figma"
            | "gitlab"
            | "jira"
    ) {
        let toolset = materialize_ported_saas(
            reference.tool_type(),
            name,
            settings,
            policy,
            attachments.as_ref(),
        )?;
        return Ok((toolset, DelegatedAuthorizationCatalog::default()));
    }
    if matches!(
        reference.tool_type(),
        "azure"
            | "azure_search"
            | "delta_lake"
            | "elastic"
            | "gcp"
            | "gitlab_org"
            | "google_places"
            | "k8s"
            | "keycloak"
    ) {
        let toolset = materialize_a_to_k(reference.tool_type(), name, settings, policy)?;
        return Ok((toolset, DelegatedAuthorizationCatalog::default()));
    }
    if reference.tool_type() == "openapi" {
        let remote = openapi::source::load(settings)
            .await
            .map_err(|error| match error {
                openapi::source::SourceError::Invalid => invalid_configuration(),
                openapi::source::SourceError::TooLarge => resource_exhausted(),
                openapi::source::SourceError::Unavailable => ToolsetMaterializationError::new(
                    ToolsetMaterializationErrorCode::DependencyUnavailable,
                ),
            })?;
        let config = match remote.as_ref() {
            Some(spec) => openapi::config::OpenApiToolkitConfig::parse_with_spec(
                name,
                settings,
                delegated_tokens,
                spec,
            ),
            None => openapi::config::OpenApiToolkitConfig::parse(name, settings, delegated_tokens),
        }
        .map_err(|error| openapi_materialization_error(error.code()))?
        .with_toolkit_id(reference.tool_id());
        let materialized = openapi::tools::build_openapi_toolset(name, config, policy)
            .map_err(|error| openapi_toolset_materialization_error(error.code()))?;
        return Ok((
            Arc::new(materialized.toolset),
            materialized.delegated_authorization,
        ));
    }
    if reference.tool_type() == "sharepoint" {
        let config =
            sharepoint::config::SharePointToolkitConfig::parse(name, settings, delegated_tokens)
                .map_err(|error| sharepoint_materialization_error(error.code()))?
                .with_toolkit_id(reference.tool_id());
        // The Office host of the live claim, when this path lends one: it
        // reads artifacts for `upload_file` and turns documents into text.
        let office = artifacts.and_then(ArtifactToolAuthority::office);
        let materialized =
            sharepoint::tools::build_sharepoint_toolset(name, config, policy, office)
                .map_err(|error| sharepoint_toolset_materialization_error(error.code()))?;
        return Ok((
            Arc::new(materialized.toolset),
            materialized.delegated_authorization,
        ));
    }
    if let Some((credential, build)) = materialize_delegated_family(reference.tool_type()) {
        let config = DelegatedToolkitConfig::parse(
            reference.tool_type(),
            name,
            credential,
            settings,
            delegated_tokens,
        )
        .map_err(delegated_config_error)?
        .with_toolkit_id(reference.tool_id());
        let materialized = build(name, config, policy).map_err(delegated_toolset_error)?;
        return Ok((
            Arc::new(materialized.toolset),
            materialized.delegated_authorization,
        ));
    }
    if let Some(toolset) = materialize_zephyr_rest(
        reference.tool_type(),
        name,
        settings,
        policy,
        attachments.as_ref(),
    )? {
        return Ok((toolset, DelegatedAuthorizationCatalog::default()));
    }
    if reference.tool_type().starts_with("ado_") {
        let toolset = materialize_ado(
            reference.tool_type(),
            name,
            settings,
            policy,
            attachments.as_ref(),
        )?;
        return Ok((toolset, DelegatedAuthorizationCatalog::default()));
    }
    if matches!(
        reference.tool_type(),
        "qtest" | "testio" | "testrail" | "xray_cloud"
    ) {
        let toolset = materialize_test_management(
            reference.tool_type(),
            name,
            settings,
            policy,
            attachments.as_ref(),
        )?;
        return Ok((toolset, DelegatedAuthorizationCatalog::default()));
    }
    let toolset = materialize_p_to_z(reference.tool_type(), name, settings, policy)?;
    Ok((toolset, DelegatedAuthorizationCatalog::default()))
}

/// The `web`, `host_intel` and `tavily` families (#1238, #2261). Their meter and egress
/// policy ride on the artifact authority of the live claim; a path that lends
/// none builds them anyway, and every call is then refused
/// (`metering_unavailable`): a host that forgets the meter fails closed.
fn materialize_web(
    tool_type: &str,
    name: &str,
    settings: &serde_json::Map<String, serde_json::Value>,
    policy: &Arc<ToolAdmissionPolicy>,
    artifacts: Option<&ArtifactToolAuthority>,
) -> Result<Arc<dyn Toolset>, ToolsetMaterializationError> {
    let host = artifacts.and_then(ArtifactToolAuthority::web);
    let toolset = match tool_type {
        "web" => web::build_web_toolset(name, settings, policy, host),
        "host_intel" => web::build_host_intel_toolset(name, settings, policy, host),
        "tavily" => web::tavily_toolkit::build_tavily_toolset(name, settings, policy, host),
        _ => return Err(unsupported_toolkit()),
    }
    .map_err(|_| invalid_configuration())?;
    Ok(Arc::new(toolset))
}

/// The `browser` family (#1596). Its session, meter and gate ride on the
/// artifact authority of the live claim; a path that lends none builds it
/// anyway, and every call is then refused (`browser_unavailable`).
fn materialize_browser(
    name: &str,
    settings: &serde_json::Map<String, serde_json::Value>,
    policy: &Arc<ToolAdmissionPolicy>,
    artifacts: Option<&ArtifactToolAuthority>,
) -> Result<Arc<dyn Toolset>, ToolsetMaterializationError> {
    let host = artifacts.and_then(ArtifactToolAuthority::browser);
    let toolset = browser::build_browser_toolset(name, settings, policy, host)
        .map_err(|_| invalid_configuration())?;
    Ok(Arc::new(toolset))
}

/// A provider toolkit (#3992) through the bridge the host lends: the root
/// agent, chat or pipeline and, since #4015, their nested agents and saved
/// pipelines. A host that lends none (no platform channel), a refusal and an
/// unreachable bridge each leave this one toolkit out and name it with the
/// reason; none fails the turn.
async fn materialize_provider(
    reference: &FrozenToolReference<'_>,
    name: &str,
    settings: &serde_json::Map<String, serde_json::Value>,
    policy: &Arc<ToolAdmissionPolicy>,
    artifacts: Option<&ArtifactToolAuthority>,
    governed: Option<&[&str]>,
) -> Result<Arc<dyn Toolset>, ToolsetMaterializationError> {
    let host = artifacts
        .and_then(ArtifactToolAuthority::provider_tools)
        .ok_or(ToolsetMaterializationError::refused(
            UnsupportedSetting::ProviderToolkitNotLent,
        ))?;
    let toolkit_id = reference.tool_id().ok_or_else(invalid_configuration)?;
    // Boxed: the listing RPC's future is large, and inline it would grow
    // every run that materializes toolkits (`clippy::large_futures`).
    let toolset = Box::pin(provider::build_provider_toolset(
        host,
        name,
        reference.tool_type(),
        toolkit_id,
        settings,
        policy,
        governed,
    ))
    .await
    .map_err(|failure| {
        ToolsetMaterializationError::refused(match failure {
            ProviderListingFailure::Refused => UnsupportedSetting::ProviderToolkitRefused,
            ProviderListingFailure::Unavailable | ProviderListingFailure::Invalid => {
                UnsupportedSetting::ProviderToolkitUnavailable
            }
            ProviderListingFailure::NotGoverned => UnsupportedSetting::ProviderToolkitNotGoverned,
        })
    })?;
    Ok(Arc::new(toolset))
}

/// The bearer-token Zephyr REST families (shared `zephyr_rest` transport);
/// `None` for any other type.
fn materialize_zephyr_rest(
    tool_type: &str,
    name: &str,
    settings: &serde_json::Map<String, serde_json::Value>,
    policy: &Arc<ToolAdmissionPolicy>,
    attachments: Option<&AttachmentHost>,
) -> Result<Option<Arc<dyn Toolset>>, ToolsetMaterializationError> {
    use super::families::{zephyr_enterprise, zephyr_essential, zephyr_scale};
    let toolset = match tool_type {
        "zephyr_enterprise" => zephyr_enterprise::tools::build_zephyr_enterprise_toolset(
            name,
            zephyr_enterprise::config::ZephyrEnterpriseToolkitConfig::parse(settings)
                .map_err(|error| family_config_error(error.code()))?,
            policy,
        ),
        "zephyr_essential" => zephyr_essential::tools::build_zephyr_essential_toolset(
            name,
            zephyr_essential::config::ZephyrEssentialToolkitConfig::parse(settings)
                .map_err(|error| family_config_error(error.code()))?,
            policy,
            attachments.cloned(),
        ),
        "zephyr_scale" => zephyr_scale::tools::build_zephyr_scale_toolset(
            name,
            zephyr_scale::config::ZephyrScaleToolkitConfig::parse(settings)
                .map_err(|error| family_config_error(error.code()))?,
            policy,
        ),
        _ => return Ok(None),
    }
    .map_err(|error| family_error(error.code()))?;
    Ok(Some(Arc::new(toolset)))
}

/// The Azure DevOps families, which share one client (`families::ado`).
fn materialize_ado(
    tool_type: &str,
    name: &str,
    settings: &serde_json::Map<String, serde_json::Value>,
    policy: &Arc<ToolAdmissionPolicy>,
    attachments: Option<&AttachmentHost>,
) -> Result<Arc<dyn Toolset>, ToolsetMaterializationError> {
    use super::families::ado_boards;
    use super::families::ado_plans;
    use super::families::ado_repos;
    use super::families::ado_wiki;
    let toolset = match tool_type {
        "ado_boards" => ado_boards::tools::build_ado_boards_toolset(
            name,
            ado_boards::config::AdoBoardsToolkitConfig::parse(settings)
                .map_err(|error| family_config_error(error.code()))?,
            policy,
            attachments.cloned(),
        )
        .map_err(|error| family_error(error.code()))?,
        "ado_plans" => ado_plans::tools::build_ado_plans_toolset(
            name,
            ado_plans::config::AdoPlansToolkitConfig::parse(settings)
                .map_err(|error| family_config_error(error.code()))?,
            policy,
        )
        .map_err(|error| family_error(error.code()))?,
        "ado_repos" => ado_repos::tools::build_ado_repos_toolset(
            name,
            ado_repos::config::AdoReposToolkitConfig::parse(settings)
                .map_err(|error| family_config_error(error.code()))?,
            policy,
        )
        .map_err(|error| family_error(error.code()))?,
        "ado_wiki" => ado_wiki::tools::build_ado_wiki_toolset(
            name,
            ado_wiki::config::AdoWikiToolkitConfig::parse(settings)
                .map_err(|error| family_config_error(error.code()))?,
            policy,
            attachments.cloned(),
        )
        .map_err(|error| family_error(error.code()))?,
        _ => return Err(unsupported_toolkit()),
    };
    scoped(tool_type, settings, Arc::new(toolset))
}

fn materialize_a_to_k(
    tool_type: &str,
    name: &str,
    settings: &serde_json::Map<String, serde_json::Value>,
    policy: &Arc<ToolAdmissionPolicy>,
) -> Result<Arc<dyn Toolset>, ToolsetMaterializationError> {
    let toolset = match tool_type {
        "azure" => azure::tools::build_azure_toolset(
            name,
            azure::config::AzureToolkitConfig::parse(settings).map_err(|_| settings_invalid())?,
            policy,
        )
        .map_err(|_| invalid_configuration())?,
        "azure_search" => azure_search::tools::build_azure_search_read_only_toolset(
            name,
            azure_search::config::AzureSearchToolkitConfig::parse(settings)
                .map_err(|_| settings_invalid())?,
            policy,
        )
        .map_err(|_| invalid_configuration())?,
        // Without `toolkit-delta-lake` a `delta_lake` toolkit falls through to
        // unsupported and is skipped like any family this runtime cannot serve.
        #[cfg(feature = "toolkit-delta-lake")]
        "delta_lake" => delta_lake::tools::build_delta_lake_toolset(
            name,
            &delta_lake::config::DeltaLakeToolkitConfig::parse(settings)
                .map_err(|_| settings_invalid())?,
            policy,
        )
        .map_err(|_| invalid_configuration())?,
        "elastic" => elastic::tools::build_elastic_toolset(
            name,
            elastic::config::ElasticToolkitConfig::parse(settings)
                .map_err(|_| settings_invalid())?,
            policy,
        )
        .map_err(|_| invalid_configuration())?,
        "gcp" => gcp::tools::build_gcp_toolset(
            name,
            gcp::config::GcpToolkitConfig::parse(settings).map_err(|_| settings_invalid())?,
            policy,
        )
        .map_err(|_| invalid_configuration())?,
        "gitlab_org" => gitlab_org::tools::build_gitlab_org_toolset(
            name,
            gitlab_org::config::GitLabOrgToolkitConfig::parse(settings)
                .map_err(|_| settings_invalid())?,
            policy,
        )
        .map_err(|_| invalid_configuration())?,
        "google_places" => google_places::tools::build_google_places_read_only_toolset(
            name,
            google_places::config::GooglePlacesToolkitConfig::parse(settings)
                .map_err(|_| settings_invalid())?,
            policy,
        )
        .map_err(|_| invalid_configuration())?,
        "keycloak" => keycloak::tools::build_keycloak_toolset(
            name,
            keycloak::config::KeycloakToolkitConfig::parse(settings)
                .map_err(|_| settings_invalid())?,
            policy,
        )
        .map_err(|_| invalid_configuration())?,
        "k8s" => kubernetes::tools::build_kubernetes_toolset(
            name,
            kubernetes::config::KubernetesToolkitConfig::parse(settings)
                .map_err(|_| settings_invalid())?,
            policy,
        )
        .map_err(|_| invalid_configuration())?,
        _ => return Err(unsupported_toolkit()),
    };
    Ok(Arc::new(toolset))
}

/// The hosted-service families ported from the Python-only set in one batch
/// (`aha`, `bigquery`, `bitbucket`, `carrier`, `confluence`, `figma`, `gitlab`,
/// `jira`). They live outside
/// `materialize_a_to_k` only to keep each dispatch function under clippy's
/// line limit; the arms stay at the indentation the elitea-main capability
/// gates read.
fn materialize_ported_saas(
    tool_type: &str,
    name: &str,
    settings: &serde_json::Map<String, serde_json::Value>,
    policy: &Arc<ToolAdmissionPolicy>,
    attachments: Option<&AttachmentHost>,
) -> Result<Arc<dyn Toolset>, ToolsetMaterializationError> {
    let toolset = match tool_type {
        "aha" => aha::tools::build_aha_toolset(
            name,
            aha::config::AhaToolkitConfig::parse(settings)
                .map_err(|error| family_config_error(error.code()))?,
            policy,
            attachments.cloned(),
        )
        .map_err(|error| family_error(error.code()))?,
        "analyse_jira" => analyse_jira::tools::build_analyse_jira_toolset(
            name,
            analyse_jira::config::AnalyseJiraConfig::parse(settings)
                .map_err(|error| family_config_error(error.code()))?,
            policy,
            attachments.cloned(),
        )
        .map_err(|error| family_error(error.code()))?,
        "bigquery" => bigquery::tools::build_bigquery_toolset(
            name,
            bigquery::config::BigQueryToolkitConfig::parse(settings)
                .map_err(|error| family_config_error(error.code()))?,
            policy,
        )
        .map_err(|error| family_error(error.code()))?,
        "bitbucket" => bitbucket::tools::build_bitbucket_toolset(
            name,
            bitbucket::config::BitbucketToolkitConfig::parse(settings)
                .map_err(|error| family_config_error(error.code()))?,
            policy,
        )
        .map_err(|error| family_error(error.code()))?,
        "carrier" => carrier::tools::build_carrier_toolset(
            name,
            carrier::config::CarrierToolkitConfig::parse(settings)
                .map_err(|error| family_config_error(error.code()))?,
            policy,
            attachments.cloned(),
        )
        .map_err(|error| family_error(error.code()))?,
        "confluence" => confluence::tools::build_confluence_toolset(
            name,
            confluence::config::ConfluenceToolkitConfig::parse(settings)
                .map_err(|error| family_config_error(error.code()))?,
            policy,
            attachments.cloned(),
        )
        .map_err(|error| family_error(error.code()))?,
        "figma" => figma::tools::build_figma_toolset(
            name,
            figma::config::FigmaToolkitConfig::parse(settings)
                .map_err(|error| family_config_error(error.code()))?,
            policy,
        )
        .map_err(|error| family_error(error.code()))?,
        "gitlab" => gitlab::tools::build_gitlab_toolset(
            name,
            gitlab::config::GitLabToolkitConfig::parse(settings)
                .map_err(|error| family_config_error(error.code()))?,
            policy,
        )
        .map_err(|error| family_error(error.code()))?,
        "jira" => jira::tools::build_jira_toolset(
            name,
            jira::config::JiraToolkitConfig::parse(settings)
                .map_err(|error| family_config_error(error.code()))?,
            policy,
            attachments.cloned(),
        )
        .map_err(|error| family_error(error.code()))?,
        _ => return Err(unsupported_toolkit()),
    };
    scoped(tool_type, settings, Arc::new(toolset))
}

fn materialize_p_to_z(
    tool_type: &str,
    name: &str,
    settings: &serde_json::Map<String, serde_json::Value>,
    policy: &Arc<ToolAdmissionPolicy>,
) -> Result<Arc<dyn Toolset>, ToolsetMaterializationError> {
    let toolset = match tool_type {
        "postman" => postman::tools::build_postman_toolset(
            name,
            postman::config::PostmanToolkitConfig::parse(settings)
                .map_err(|_| settings_invalid())?,
            policy,
        )
        .map_err(|_| invalid_configuration())?,
        "rally" => rally::tools::build_rally_toolset(
            name,
            rally::config::RallyToolkitConfig::parse(settings).map_err(|_| settings_invalid())?,
            policy,
        )
        .map_err(|_| invalid_configuration())?,
        "report_portal" => report_portal::tools::build_report_portal_toolset(
            name,
            report_portal::config::ReportPortalToolkitConfig::parse(settings)
                .map_err(|_| settings_invalid())?,
            policy,
        )
        .map_err(|_| invalid_configuration())?,
        "salesforce" => salesforce::tools::build_salesforce_toolset(
            name,
            salesforce::config::SalesforceToolkitConfig::parse(settings)
                .map_err(|_| settings_invalid())?,
            policy,
        )
        .map_err(|_| invalid_configuration())?,
        "service_now" => service_now::tools::build_service_now_toolset(
            name,
            service_now::config::ServiceNowToolkitConfig::parse(settings)
                .map_err(|_| settings_invalid())?,
            policy,
        )
        .map_err(|_| invalid_configuration())?,
        "slack" => slack::tools::build_slack_toolset(
            name,
            slack::config::SlackToolkitConfig::parse(settings).map_err(|_| settings_invalid())?,
            policy,
        )
        .map_err(|_| invalid_configuration())?,
        "sonar" => sonar::tools::build_sonar_read_only_toolset(
            name,
            sonar::config::SonarToolkitConfig::parse(settings).map_err(|_| settings_invalid())?,
            policy,
        )
        .map_err(|_| invalid_configuration())?,
        // Without `toolkit-sql` a `sql` toolkit falls through to unsupported
        // and is skipped like any family this runtime cannot serve.
        #[cfg(feature = "toolkit-sql")]
        "sql" => sql::tools::build_sql_toolset(
            name,
            sql::config::SqlToolkitConfig::parse(settings).map_err(|_| settings_invalid())?,
            policy,
        )
        .map_err(|_| invalid_configuration())?,
        "yagmail" => yagmail::tools::build_yagmail_toolset(
            name,
            yagmail::config::YagmailToolkitConfig::parse(settings)
                .map_err(|_| settings_invalid())?,
            policy,
        )
        .map_err(|_| invalid_configuration())?,
        "zephyr" => zephyr::tools::build_zephyr_toolset(
            name,
            zephyr::config::ZephyrToolkitConfig::parse(settings).map_err(|_| settings_invalid())?,
            policy,
        )
        .map_err(|_| invalid_configuration())?,
        "zephyr_squad" => zephyr_squad::tools::build_zephyr_squad_toolset(
            name,
            zephyr_squad::config::ZephyrSquadToolkitConfig::parse(settings)
                .map_err(|_| settings_invalid())?,
            policy,
        )
        .map_err(|_| invalid_configuration())?,
        // MCP and nested applications are rejected above by kind.
        _ => return Err(unsupported_toolkit()),
    };
    Ok(Arc::new(toolset))
}

/// The test-management families. A selection that names only tools a
/// partial family does not serve skips the toolkit, as an unsupported family
/// is skipped.
fn materialize_test_management(
    tool_type: &str,
    name: &str,
    settings: &serde_json::Map<String, serde_json::Value>,
    policy: &Arc<ToolAdmissionPolicy>,
    attachments: Option<&AttachmentHost>,
) -> Result<Arc<dyn Toolset>, ToolsetMaterializationError> {
    let toolset = match tool_type {
        "qtest" => qtest::tools::build_qtest_toolset(
            name,
            qtest::config::QtestToolkitConfig::parse(settings)
                .map_err(|error| family_config_error(error.code()))?,
            policy,
            attachments.cloned(),
        )
        .map_err(|error| family_error(error.code()))?,
        "testio" => testio::tools::build_testio_toolset(
            name,
            testio::config::TestIoToolkitConfig::parse(settings)
                .map_err(|error| family_config_error(error.code()))?,
            policy,
        )
        .map_err(|error| family_error(error.code()))?,
        "testrail" => testrail::tools::build_testrail_toolset(
            name,
            testrail::config::TestRailToolkitConfig::parse(settings)
                .map_err(|error| family_config_error(error.code()))?,
            policy,
            attachments.cloned(),
        )
        .map_err(|error| family_error(error.code()))?,
        "xray_cloud" => xray_cloud::tools::build_xray_cloud_toolset(
            name,
            xray_cloud::config::XrayToolkitConfig::parse(settings)
                .map_err(|error| family_config_error(error.code()))?,
            policy,
        )
        .map_err(|error| family_error(error.code()))?,
        _ => return Err(unsupported_toolkit()),
    };
    scoped(tool_type, settings, Arc::new(toolset))
}

/// The family toolset a governed adapter builds for ONE invocation (#1120):
/// the same constructors the claim-time path uses, over settings whose only
/// credential is the envelope's. A failure is reported without detail: the
/// settings carry material.
pub(crate) fn governed_family_toolset(
    tool_type: &str,
    build: &GovernedBuild<'_>,
    settings: &serde_json::Map<String, serde_json::Value>,
    delegated_tokens: &serde_json::Map<String, serde_json::Value>,
) -> Result<Arc<dyn Toolset>, GovernedError> {
    let name = build.toolkit_name();
    let policy = build.policy();
    let attachments = build.attachments();
    let toolset = match tool_type {
        "aha" | "confluence" | "jira" => {
            materialize_ported_saas(tool_type, name, settings, policy, attachments)
        }
        "qtest" => materialize_test_management(tool_type, name, settings, policy, attachments),
        "sharepoint" => {
            sharepoint::config::SharePointToolkitConfig::parse(name, settings, delegated_tokens)
                .map_err(|_| invalid_configuration())
                .and_then(|config| {
                    if config.requires_authorization() {
                        return Err(invalid_configuration());
                    }
                    sharepoint::tools::build_sharepoint_toolset(
                        name,
                        config,
                        policy,
                        build.office(),
                    )
                    .map_err(|_| invalid_configuration())
                })
                .map(|materialized| Arc::new(materialized.toolset) as Arc<dyn Toolset>)
        }
        _ => return Err(GovernedError::ToolkitNotGovernable),
    };
    toolset.map_err(|error| {
        if error.code() == ToolsetMaterializationErrorCode::UnsupportedToolkit
            && error.refusal.is_none()
        {
            GovernedError::ToolNotServed
        } else {
            GovernedError::InvalidConfiguration
        }
    })
}

const fn invalid_configuration() -> ToolsetMaterializationError {
    ToolsetMaterializationError::new(ToolsetMaterializationErrorCode::InvalidConfiguration)
}

/// A toolkit's stored settings or credential that its family cannot parse
/// (#3578): user-fixable configuration, named to the run and left out on
/// the reporting path; still `InvalidConfiguration` for every other caller.
const fn settings_invalid() -> ToolsetMaterializationError {
    ToolsetMaterializationError::refused(UnsupportedSetting::ToolkitSettings)
}

/// [`family_error`] for a family's CONFIG parse: its invalid configuration
/// is the stored settings', so it is a named refusal (`settings_invalid`).
fn family_config_error(
    code: impl super::family_error::FamilyErrorCode,
) -> ToolsetMaterializationError {
    let error = family_error(code);
    if error.refusal.is_none()
        && error.code() == ToolsetMaterializationErrorCode::InvalidConfiguration
    {
        settings_invalid()
    } else {
        error
    }
}

/// The toolset of a toolkit behind its allowed-targets list (ADR-0044
/// amendment 2). A type with no targets is returned as it is; a list the
/// worker cannot read is the toolkit's stored settings being invalid, never
/// "any target".
fn scoped(
    tool_type: &str,
    settings: &serde_json::Map<String, serde_json::Value>,
    toolset: Arc<dyn Toolset>,
) -> Result<Arc<dyn Toolset>, ToolsetMaterializationError> {
    super::target_scope::guard_toolset(tool_type, settings, toolset).map_err(|_| settings_invalid())
}

const fn unsupported_toolkit() -> ToolsetMaterializationError {
    ToolsetMaterializationError::new(ToolsetMaterializationErrorCode::UnsupportedToolkit)
}

const fn resource_exhausted() -> ToolsetMaterializationError {
    ToolsetMaterializationError::new(ToolsetMaterializationErrorCode::ResourceExhausted)
}

/// The `artifact` family. No authority lent means no family: the toolkit is
/// skipped (logged by the caller), not bound to tools that would fail on
/// every call.
fn materialize_artifact(
    name: &str,
    settings: &serde_json::Map<String, serde_json::Value>,
    policy: &Arc<ToolAdmissionPolicy>,
    artifacts: Option<&ArtifactToolAuthority>,
) -> Result<Arc<dyn Toolset>, ToolsetMaterializationError> {
    let authority = artifacts.ok_or_else(unsupported_toolkit)?;
    let config = artifact::config::ArtifactToolkitConfig::parse(settings)
        .map_err(|error| artifact_config_materialization_error(error.code()))?;
    let toolset = artifact::tools::build_artifact_toolset(name, &config, policy, authority)
        .map_err(|error| artifact_toolset_materialization_error(error.code()))?;
    Ok(Arc::new(toolset))
}

/// The `github` family. Like `pptx`, it may lend the platform file store it
/// copies from (`create_file`'s filepath, `apply_git_patch_from_file`); a path
/// that lends none still serves every other tool.
fn materialize_github(
    name: &str,
    toolkit_id: Option<ToolkitId>,
    settings: &serde_json::Map<String, serde_json::Value>,
    policy: &Arc<ToolAdmissionPolicy>,
    artifacts: Option<&ArtifactToolAuthority>,
) -> Result<Arc<dyn Toolset>, ToolsetMaterializationError> {
    let office = artifacts.and_then(|authority| authority.office().cloned());
    // `wait_for_ci` (ADR-0045 Amendment 1) is offered only to a run that lends
    // the wait authority (the cloud chat root): the desktop's direct toolkit
    // runtime, pipeline nodes and nested agents lend none.
    let waits = artifacts
        .and_then(ArtifactToolAuthority::external_waits)
        .zip(toolkit_id)
        .map(|(authority, toolkit_id)| github::tools::WaitBinding {
            toolkit_id,
            authority: authority.clone(),
        });
    let toolset = github::tools::build_github_toolset(
        name,
        github::config::GitHubToolkitConfig::parse(settings)
            .map_err(|error| github_config_materialization_error(error.fault()))?,
        policy,
        office,
        waits.as_ref(),
    )
    .map_err(|error| github_toolset_materialization_error(error.code()))?;
    scoped("github", settings, Arc::new(toolset))
}

/// The Office families (ADR-0032 P3, P4): `pptx`, `docx` and `xlsx`. Like
/// `artifact`, their authority is the live claim: the Office host rides on the
/// artifact authority. A path that lends none (the desktop until P6) skips the
/// toolkit as unsupported.
#[cfg(feature = "toolkit-office")]
fn materialize_office(
    family: &str,
    name: &str,
    settings: &serde_json::Map<String, serde_json::Value>,
    policy: &Arc<ToolAdmissionPolicy>,
    artifacts: Option<&ArtifactToolAuthority>,
) -> Result<Arc<dyn Toolset>, ToolsetMaterializationError> {
    use super::families::office_common::{OfficeConfigError, OfficeToolsetError};
    let authority = artifacts.ok_or_else(unsupported_toolkit)?;
    let config_error = |error: OfficeConfigError| office_config_materialization_error(&error);
    let toolset_error = |error: OfficeToolsetError| office_toolset_materialization_error(&error);
    let built = match family {
        "docx" => {
            let config = docx::config::DocxToolkitConfig::parse(settings).map_err(config_error)?;
            let toolset = docx::tools::build_docx_toolset(name, &config, policy, authority)
                .map_err(toolset_error)?;
            toolset.map(|t| Arc::new(t) as Arc<dyn Toolset>)
        }
        "xlsx" => {
            let config = xlsx::config::XlsxToolkitConfig::parse(settings).map_err(config_error)?;
            let toolset = xlsx::tools::build_xlsx_toolset(name, &config, policy, authority)
                .map_err(toolset_error)?;
            toolset.map(|t| Arc::new(t) as Arc<dyn Toolset>)
        }
        "pptx" => {
            let config = pptx::config::PptxToolkitConfig::parse(settings).map_err(config_error)?;
            let toolset = pptx::tools::build_pptx_toolset(name, &config, policy, authority)
                .map_err(toolset_error)?;
            toolset.map(|t| Arc::new(t) as Arc<dyn Toolset>)
        }
        _ => return Err(unsupported_toolkit()),
    };
    built.ok_or_else(unsupported_toolkit)
}

#[cfg(feature = "toolkit-office")]
fn office_config_materialization_error(
    error: &super::families::office_common::OfficeConfigError,
) -> ToolsetMaterializationError {
    use super::families::office_common::OfficeConfigErrorCode;
    match error.code() {
        OfficeConfigErrorCode::InvalidConfiguration => invalid_configuration(),
        OfficeConfigErrorCode::ResourceExhausted => resource_exhausted(),
        // A toolkit saved without a usable bucket is skipped and named in the
        // run's notice (live 4.45.0: it failed every turn of the agent).
        OfficeConfigErrorCode::BucketName => {
            ToolsetMaterializationError::refused(UnsupportedSetting::BucketName)
        }
    }
}

#[cfg(feature = "toolkit-office")]
fn office_toolset_materialization_error(
    error: &super::families::office_common::OfficeToolsetError,
) -> ToolsetMaterializationError {
    use super::families::office_common::OfficeToolsetErrorCode;
    match error.code() {
        OfficeToolsetErrorCode::ResourceExhausted => resource_exhausted(),
        OfficeToolsetErrorCode::InvalidConfiguration
        | OfficeToolsetErrorCode::InvalidDefinition => invalid_configuration(),
    }
}

/// The `imagegen` family (#864). Like `pptx`, its authority is the live claim:
/// the images API and the object API ride on the Office host of the artifact
/// authority. A path that lends no host that reaches the images API (the
/// desktop until P6) skips the toolkit as unsupported.
fn materialize_imagegen(
    name: &str,
    settings: &serde_json::Map<String, serde_json::Value>,
    policy: &Arc<ToolAdmissionPolicy>,
    artifacts: Option<&ArtifactToolAuthority>,
) -> Result<Arc<dyn Toolset>, ToolsetMaterializationError> {
    use super::families::imagegen::{self, ImageGenConfigErrorCode};
    let authority = artifacts.ok_or_else(unsupported_toolkit)?;
    let config =
        imagegen::ImageGenToolkitConfig::parse(settings).map_err(|error| match error.code() {
            ImageGenConfigErrorCode::InvalidConfiguration => invalid_configuration(),
            ImageGenConfigErrorCode::ResourceExhausted => resource_exhausted(),
        })?;
    let toolset = imagegen::build_imagegen_toolset(name, &config, policy, authority)
        .map_err(|_| invalid_configuration())?
        .ok_or_else(unsupported_toolkit)?;
    Ok(Arc::new(toolset))
}

const fn artifact_config_materialization_error(
    code: artifact::config::ArtifactConfigErrorCode,
) -> ToolsetMaterializationError {
    match code {
        artifact::config::ArtifactConfigErrorCode::InvalidConfiguration => invalid_configuration(),
        artifact::config::ArtifactConfigErrorCode::ResourceExhausted => resource_exhausted(),
        artifact::config::ArtifactConfigErrorCode::BucketName => {
            ToolsetMaterializationError::refused(UnsupportedSetting::BucketName)
        }
    }
}

const fn artifact_toolset_materialization_error(
    code: artifact::tools::ArtifactToolsetErrorCode,
) -> ToolsetMaterializationError {
    match code {
        artifact::tools::ArtifactToolsetErrorCode::InvalidConfiguration
        | artifact::tools::ArtifactToolsetErrorCode::InvalidDefinition => invalid_configuration(),
        artifact::tools::ArtifactToolsetErrorCode::ResourceExhausted => resource_exhausted(),
    }
}

const fn openapi_materialization_error(
    code: openapi::config::OpenApiConfigErrorCode,
) -> ToolsetMaterializationError {
    match code {
        openapi::config::OpenApiConfigErrorCode::InvalidConfiguration => invalid_configuration(),
        openapi::config::OpenApiConfigErrorCode::ResourceExhausted => resource_exhausted(),
        openapi::config::OpenApiConfigErrorCode::UnsupportedCapability => unsupported_toolkit(),
    }
}

/// A GitHub configuration refusal names the setting to edit instead of
/// ending the run as a bare invalid configuration (#1978).
const fn github_config_materialization_error(
    fault: github::config::GitHubConfigFault,
) -> ToolsetMaterializationError {
    use github::config::GitHubConfigFault as Fault;
    match fault {
        Fault::Repository => {
            ToolsetMaterializationError::refused(UnsupportedSetting::GitHubRepository)
        }
        Fault::Credential => {
            ToolsetMaterializationError::refused(UnsupportedSetting::GitHubCredential)
        }
        Fault::BaseUrl => ToolsetMaterializationError::refused(UnsupportedSetting::GitHubBaseUrl),
        Fault::PlainHttpBaseUrl => {
            ToolsetMaterializationError::refused(UnsupportedSetting::PlainHttp)
        }
        Fault::Authentication => {
            ToolsetMaterializationError::refused(UnsupportedSetting::GitHubAuthentication)
        }
        Fault::Limit => {
            ToolsetMaterializationError::new(ToolsetMaterializationErrorCode::ResourceExhausted)
        }
        Fault::Other => ToolsetMaterializationError::refused(UnsupportedSetting::GitHubSettings),
    }
}

const fn github_toolset_materialization_error(
    code: github::tools::GitHubToolsetErrorCode,
) -> ToolsetMaterializationError {
    match code {
        github::tools::GitHubToolsetErrorCode::InvalidConfiguration
        | github::tools::GitHubToolsetErrorCode::Client
        | github::tools::GitHubToolsetErrorCode::InvalidDefinition => invalid_configuration(),
        github::tools::GitHubToolsetErrorCode::UnsupportedSelection => unsupported_toolkit(),
    }
}

const fn openapi_toolset_materialization_error(
    code: openapi::tools::OpenApiToolsetErrorCode,
) -> ToolsetMaterializationError {
    match code {
        openapi::tools::OpenApiToolsetErrorCode::InvalidConfiguration
        | openapi::tools::OpenApiToolsetErrorCode::Client
        | openapi::tools::OpenApiToolsetErrorCode::InvalidDefinition => invalid_configuration(),
        openapi::tools::OpenApiToolsetErrorCode::ResourceExhausted => resource_exhausted(),
        openapi::tools::OpenApiToolsetErrorCode::UnsupportedCapability => unsupported_toolkit(),
    }
}

type BuildDelegatedToolset = fn(
    &str,
    DelegatedToolkitConfig,
    &Arc<ToolAdmissionPolicy>,
) -> Result<MaterializedDelegatedToolset, DelegatedToolsetError>;

/// The types that act as the signed-in Microsoft person: the settings field of
/// the credential, and the builder. Main's tests read the served types from the
/// arms of the `materialize*` functions, hence the name.
fn materialize_delegated_family(
    toolkit_type: &str,
) -> Option<(&'static str, BuildDelegatedToolset)> {
    match toolkit_type {
        "outlook" => Some((
            "outlook_configuration",
            outlook::tools::build_outlook_toolset,
        )),
        "outlook_calendar" => Some((
            "outlook_configuration",
            outlook_calendar::tools::build_outlook_calendar_toolset,
        )),
        _ => None,
    }
}

const fn delegated_config_error(error: DelegatedConfigError) -> ToolsetMaterializationError {
    match error {
        DelegatedConfigError::CredentialMissing => {
            ToolsetMaterializationError::refused(UnsupportedSetting::CredentialMissing)
        }
        DelegatedConfigError::AppUnavailable => {
            ToolsetMaterializationError::refused(UnsupportedSetting::MicrosoftAppUnavailable)
        }
        DelegatedConfigError::Invalid => settings_invalid(),
        DelegatedConfigError::TooLarge => resource_exhausted(),
    }
}

const fn delegated_toolset_error(error: DelegatedToolsetError) -> ToolsetMaterializationError {
    match error {
        DelegatedToolsetError::UnsupportedSelection => unsupported_toolkit(),
        DelegatedToolsetError::Invalid => invalid_configuration(),
    }
}

const fn sharepoint_materialization_error(
    code: sharepoint::config::SharePointConfigErrorCode,
) -> ToolsetMaterializationError {
    match code {
        sharepoint::config::SharePointConfigErrorCode::InvalidConfiguration => settings_invalid(),
        sharepoint::config::SharePointConfigErrorCode::ResourceExhausted => resource_exhausted(),
        // The only unsupported capability of this family is an app-only
        // credential: named, so the user is told why the toolkit is off.
        sharepoint::config::SharePointConfigErrorCode::UnsupportedCapability => {
            ToolsetMaterializationError::refused(UnsupportedSetting::SharePointAppOnly)
        }
    }
}

const fn sharepoint_toolset_materialization_error(
    code: sharepoint::tools::SharePointToolsetErrorCode,
) -> ToolsetMaterializationError {
    match code {
        sharepoint::tools::SharePointToolsetErrorCode::InvalidConfiguration
        | sharepoint::tools::SharePointToolsetErrorCode::Client
        | sharepoint::tools::SharePointToolsetErrorCode::InvalidDefinition => {
            invalid_configuration()
        }
        sharepoint::tools::SharePointToolsetErrorCode::ResourceExhausted => resource_exhausted(),
        sharepoint::tools::SharePointToolsetErrorCode::UnsupportedCapability
        | sharepoint::tools::SharePointToolsetErrorCode::UnsupportedSelection => {
            unsupported_toolkit()
        }
    }
}

#[cfg(test)]
mod notice_helper_tests {
    use super::{family_tool_catalog, omitted_selection, round_robin_take};

    fn names(selected: &[&str]) -> Vec<Box<str>> {
        selected.iter().map(|name| Box::from(*name)).collect()
    }

    /// Review round 2: ONE rule replaces the eight per-family copies.
    #[test]
    fn omitted_selection_is_one_rule_over_a_family_catalog() {
        let catalog = [("read", false), ("attach", true)];
        let selected = names(&["read", "attach", "nope"]);
        assert_eq!(
            omitted_selection(&catalog, &selected, false),
            [("attach".to_owned(), true), ("nope".to_owned(), false)]
        );
        assert_eq!(
            omitted_selection(&catalog, &selected, true),
            [("nope".to_owned(), false)]
        );
        assert_eq!(
            omitted_selection(&catalog, &[], false),
            [] as [(String, bool); 0]
        );
    }

    #[test]
    fn each_reporting_family_states_its_file_store_tools() {
        let needs = |family: &str| -> Vec<&'static str> {
            family_tool_catalog(family)
                .expect(family)
                .into_iter()
                .filter_map(|(name, needs)| needs.then_some(name))
                .collect()
        };
        assert_eq!(needs("aha"), ["attach_file"]);
        assert_ne!(needs("jira"), [] as [&str; 0]);
        assert!(needs("confluence").contains(&"add_file_to_page"));
        for family in ["bigquery", "bitbucket", "figma", "github", "gitlab"] {
            assert!(needs(family).is_empty(), "{family}");
            assert_ne!(
                family_tool_catalog(family).expect(family),
                [] as [(&str, bool); 0]
            );
        }
        assert_eq!(needs("slack"), [] as [&str; 0]);
        // A type with no fixed tool list reports none.
        assert!(family_tool_catalog("openapi").is_none());
    }

    #[test]
    fn round_robin_take_is_fair_and_honours_both_caps() {
        let long: Vec<u32> = (0..10).collect();
        let short = vec![100, 101];
        let lists = [long, short];
        // Item cap: 2 + 2 + then the long list's tail.
        assert_eq!(round_robin_take(&lists, 6, usize::MAX, |_| 0), [4, 2]);
        // Cost cap: three items of cost 2 fit in 7, the fourth does not.
        assert_eq!(round_robin_take(&lists, 100, 7, |_| 2), [2, 1]);
        assert_eq!(round_robin_take(&lists, 100, usize::MAX, |_| 1), [10, 2]);
        let empty: [Vec<u32>; 2] = [Vec::new(), Vec::new()];
        assert_eq!(round_robin_take(&empty, 5, 5, |_| 1), [0, 0]);
    }
}

#[cfg(test)]
mod materialize_tests {
    use std::collections::BTreeMap;

    use serde_json::{Map, Value, json};

    use super::{
        LeftOutReason, LeftOutToolkit, family_tool_catalog, omitted_selection,
        prune_unserved_selection, report_unserved_selected_tools,
    };
    use crate::toolkits::policy::ToolAdmissionPolicy;
    use crate::toolkits::snapshot::FrozenToolSnapshot;

    const CAPABILITY: &str = include_str!(
        "../../../../../services/elitea-main/internal/runtimecomposition/current_rust_worker_toolkit_capability_snapshot.json"
    );
    /// Served types whose tools are not a fixed list: MCP is materialized on
    /// its own path, an `openapi` toolkit's tools are its stored spec's
    /// operations, and a provider toolkit's are the platform's listing of its
    /// provider's descriptor (#3992).
    const NO_FIXED_CATALOG: [&str; 6] = [
        "mcp",
        "mcp_config",
        "openapi",
        "inventory_search",
        "wiki_query",
        "wikis_query",
    ];
    const MADE_UP: &str = "made_up_tool_nobody_serves";

    fn served_types() -> Vec<String> {
        let document: Value = serde_json::from_str(CAPABILITY).expect("capability JSON");
        document["supported_tool_types"]
            .as_array()
            .expect("supported types")
            .iter()
            .map(|name| name.as_str().expect("a type").to_owned())
            .filter(|name| {
                // A family behind a feature this build does not carry.
                (cfg!(feature = "toolkit-office")
                    || !matches!(name.as_str(), "pptx" | "docx" | "xlsx"))
                    && (cfg!(feature = "toolkit-sql") || name != "sql")
                    && (cfg!(feature = "toolkit-delta-lake") || name != "delta_lake")
            })
            .collect()
    }

    /// Live 4.45.0 (D3): the Office families had no catalogue, so a selected
    /// tool they did not serve was dropped with no notice. This walks EVERY
    /// type the worker declares served, so the next family added without a
    /// catalogue fails here, and checks the catalogue is the family's own
    /// served list where the capability file declares one.
    #[test]
    fn every_served_family_reports_an_unknown_selected_tool() {
        let document: Value = serde_json::from_str(CAPABILITY).expect("capability JSON");
        let declared = document["supported_tools"].as_object().expect("tools");
        let policy = ToolAdmissionPolicy::new(&[], &BTreeMap::new()).expect("policy");
        let types = served_types();
        assert!(
            types.len() >= 40,
            "the capability file stopped listing types"
        );
        for tool_type in &types {
            if NO_FIXED_CATALOG.contains(&tool_type.as_str()) {
                continue;
            }
            let catalog = family_tool_catalog(tool_type)
                .unwrap_or_else(|| panic!("{tool_type} has no tool catalogue"));
            assert!(!catalog.is_empty(), "{tool_type}");
            if let Some(names) = declared.get(tool_type) {
                for name in names.as_array().expect("names") {
                    let name = name.as_str().expect("a name");
                    assert!(
                        catalog.iter().any(|(tool, _)| *tool == name),
                        "{tool_type}.{name} is declared served but missing from its catalogue"
                    );
                }
            }
            let served = catalog[0].0;
            let selected: Vec<Box<str>> = vec![served.into(), MADE_UP.into()];
            assert_eq!(
                omitted_selection(&catalog, &selected, true),
                [(MADE_UP.to_owned(), false)],
                "{tool_type}"
            );

            // Through the reporting path itself, as the run sees it.
            let version = json!({"tools": [{
                "id": "00000000-0000-0000-0000-000000000007", "type": tool_type, "toolkit_name": "kit",
                "settings": {"selected_tools": [served, MADE_UP]}
            }]});
            let snapshot =
                FrozenToolSnapshot::from_version_details(version.as_object().expect("version"))
                    .expect("snapshot")
                    .apply_policy(&policy);
            let reference = snapshot.iter().next().expect("reference");
            let mut left_out: Vec<LeftOutToolkit> = Vec::new();
            report_unserved_selected_tools(reference, &policy, None, false, &mut |r, skip| {
                left_out.push(LeftOutToolkit::new(r, skip));
            });
            assert!(
                left_out
                    .iter()
                    .any(|toolkit| toolkit.tool_name() == Some(MADE_UP)
                        && toolkit.cause() == LeftOutReason::ToolNotServed),
                "{tool_type}: {left_out:?}"
            );
        }
    }

    /// The Office families' tools all act on a document in the file store,
    /// so a run that lends none names each selected tool as needing it.
    #[cfg(feature = "toolkit-office")]
    #[test]
    fn office_tools_need_the_file_store() {
        for family in ["pptx", "docx", "xlsx", "imagegen"] {
            let catalog = family_tool_catalog(family).expect(family);
            assert!(catalog.iter().all(|(_, needs)| *needs), "{family}");
        }
    }

    /// A strict family (one that refuses a selection naming any tool it does
    /// not serve) is built with its served tools; the unknown names are
    /// pruned and reported, never widened to "every tool".
    #[test]
    fn unserved_names_are_pruned_but_never_widen_the_selection() {
        let policy = ToolAdmissionPolicy::new(&[], &BTreeMap::new()).expect("policy");
        let version = json!({"tools": [
            {"id": "00000000-0000-0000-0000-000000000001", "type": "slack", "toolkit_name": "a",
             "settings": {"selected_tools": ["send_message", MADE_UP]}},
            {"id": "00000000-0000-0000-0000-000000000002", "type": "slack", "toolkit_name": "b",
             "settings": {"selected_tools": [MADE_UP]}},
            {"id": "00000000-0000-0000-0000-000000000003", "type": "slack", "toolkit_name": "c",
             "settings": {"selected_tools": ["send_message"]}},
            {"id": "00000000-0000-0000-0000-000000000004", "type": "slack", "toolkit_name": "d",
             "settings": {"selected_tools": ["search_index", MADE_UP]}}
        ]});
        let snapshot =
            FrozenToolSnapshot::from_version_details(version.as_object().expect("version"))
                .expect("snapshot")
                .apply_policy(&policy);
        let pruned: Vec<Option<Map<String, Value>>> = snapshot
            .iter()
            .map(|reference| {
                prune_unserved_selection(reference, reference.settings().expect("settings"))
            })
            .collect();
        assert_eq!(
            pruned[0].as_ref().expect("pruned")["selected_tools"],
            json!(["send_message"])
        );
        assert!(
            pruned[1].is_none(),
            "nothing served remains: the family decides"
        );
        assert!(pruned[2].is_none(), "nothing to prune");
        assert!(
            pruned[3].is_none(),
            "an index-only remainder is not widened"
        );
    }
}

/// What the reporting materializer builds and reports for one toolkit, end to
/// end (reviews C2, C6).
#[cfg(test)]
mod materialize_matrix_tests {
    use std::collections::{BTreeMap, BTreeSet};
    use std::sync::Arc;

    use adk_core::ReadonlyContext;
    use serde_json::{Map, Value, json};

    use super::{
        LeftOutReason, family_tool_catalog, materialize,
        materialize_configured_toolsets_reporting_refusals,
    };
    use crate::toolkits::families::index_tools::{IndexToolSupport, IndexToolsWithheld};
    use crate::toolkits::policy::ToolAdmissionPolicy;
    use crate::toolkits::snapshot::FrozenToolSnapshot;

    const MADE_UP: &str = "made_up_tool_nobody_serves";

    /// Settings each family builds from without a network call (its own
    /// test fixtures), keyed by stored type. Every family that refused a
    /// selection naming one tool it does not serve is here.
    #[allow(clippy::too_many_lines, reason = "one fixture row per toolkit family")]
    fn family_settings() -> Vec<(&'static str, Value)> {
        let mut table = vec![
            (
                "slack",
                json!({"slack_configuration": {"name": null, "slack_token": "xoxb-fixture", "channel_id": "C12345678"}}),
            ),
            (
                "postman",
                json!({"postman_configuration": {"base_url": "https://api.postman.example.test", "workspace_id": "workspace/one", "api_key": "fixture"}, "collection_id": "collection/one"}),
            ),
            (
                "rally",
                json!({"rally_configuration": {"server": "rally.example.test", "api_key": "fixture", "username": null, "password": null}, "workspace": null, "project": null}),
            ),
            (
                "salesforce",
                json!({"api_version": "v59.0", "salesforce_configuration": {"client_id": "client", "client_secret": "secret", "base_url": "https://tenant.my.salesforce.com"}}),
            ),
            (
                "service_now",
                json!({"servicenow_configuration": {"base_url": "https://example.service-now.com", "username": "u", "password": "p"}}),
            ),
            (
                "sonar",
                json!({"sonar_configuration": {"configuration_type": "sonar", "url": "https://sonar.example.test/", "sonar_token": "fixture"}, "sonar_project_name": "elitea:runtime"}),
            ),
            (
                "yagmail",
                json!({"host": "smtp.example.test", "username": "bot@example.test", "password": "fixture"}),
            ),
            (
                "zephyr",
                json!({"base_url": "https://zephyr.example.test", "username": "u", "password": "p"}),
            ),
            (
                "zephyr_squad",
                json!({"account_id": "acct", "access_key": "access", "secret_key": "secret"}),
            ),
            (
                "zephyr_scale",
                json!({"zephyr_configuration": {"base_url": "https://jira.example.test", "token": "fixture"}}),
            ),
            (
                "zephyr_enterprise",
                json!({"zephyr_configuration": {"base_url": "https://zephyr.example.test/zephyr/", "token": "fixture"}}),
            ),
            (
                "report_portal",
                json!({"report_portal_configuration": {"configuration_type": "report_portal", "endpoint": "https://reportportal.example.test/", "project": "quality", "api_key": "fixture"}}),
            ),
            (
                "azure",
                json!({"subscription_id": "00000000-1111-2222-3333-444444444444", "tenant_id": "tenant.example", "client_id": "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", "client_secret": "secret"}),
            ),
            (
                "azure_search",
                json!({"azure_search_configuration": {"configuration_type": "azure_search", "endpoint": "https://fixture.search.windows.net", "api_base": null, "api_key": "fixture"}, "index_name": "documents-v1"}),
            ),
            (
                "elastic",
                json!({"url": "https://elastic.example.test", "api_key": "fixture"}),
            ),
            (
                "google_places",
                json!({"google_places_configuration": {"configuration_type": "google_places", "api_key": "fixture"}, "results_count": 5}),
            ),
            (
                "keycloak",
                json!({"base_url": "https://keycloak.example.test", "realm": "tenant", "client_id": "client", "client_secret": "secret"}),
            ),
            (
                "k8s",
                json!({"url": "https://k8s.example.test", "token": "fixture"}),
            ),
            (
                "testio",
                json!({"testio_configuration": {"endpoint": "https://api.test.io/", "api_key": "fixture"}}),
            ),
            (
                "xray_cloud",
                json!({"xray_configuration": {"base_url": "", "client_id": "client", "client_secret": "secret"}}),
            ),
            (
                "carrier",
                json!({"carrier_configuration": {"url": "https://carrier.example.test/", "organization": "perf", "private_token": "fixture"}, "project_id": 7}),
            ),
            (
                "figma",
                json!({"figma_configuration": {"token": "fixture"}}),
            ),
            (
                "aha",
                json!({"aha_configuration": {"base_url": "https://tenant.example.test", "api_key": "fixture"}}),
            ),
            (
                "bitbucket",
                json!({"bitbucket_configuration": {"url": "https://bitbucket.example.test/ctx/", "username": "bot", "password": "fixture"}, "project": "PROJ", "repository": "app", "branch": "main", "cloud": null}),
            ),
            (
                "gitlab",
                json!({"gitlab_configuration": {"url": "https://gitlab.example.test/", "private_token": "fixture"}, "repository": "team/project/", "branch": "main"}),
            ),
            (
                "gitlab_org",
                json!({"gitlab_configuration": {"url": "https://gitlab.example.test", "private_token": "fixture"}, "branch": "main"}),
            ),
            (
                "github",
                json!({"github_configuration": {"configuration_type": "github", "base_url": "https://github.example.test/api/v3/", "access_token": "fixture"}, "repository": "https://github.example.test/EliteaAI/elitea-platform.git", "active_branch": "main", "base_branch": "main"}),
            ),
            (
                "jira",
                json!({"jira_configuration": {"base_url": "https://tenant.atlassian.net/", "hosting": "Auto", "username": "", "api_key": null, "token": "fixture"}, "api_version": "Auto", "verify_ssl": true}),
            ),
            (
                "analyse_jira",
                json!({"jira_configuration": {"base_url": "https://tenant.atlassian.net/", "hosting": "Auto", "username": "", "api_key": null, "token": "fixture"}, "api_version": "Auto", "verify_ssl": true, "artifact_bucket_path": "analyse-jira", "project_keys": "ALP"}),
            ),
            (
                "confluence",
                json!({"confluence_configuration": {"base_url": "https://tenant.atlassian.net/wiki/", "hosting": "Cloud", "username": "bot@example.test", "api_key": "fixture"}, "space": "'DOCS'", "api_version": "1"}),
            ),
            (
                "qtest",
                json!({"qtest_configuration": {"base_url": "https://qtest.example.test/", "qtest_api_token": "fixture"}, "qtest_project_id": 7}),
            ),
            (
                "testrail",
                json!({"testrail_configuration": {"url": "https://tr.example.test/testrail/", "email": "qa@example.test", "password": "fixture"}}),
            ),
            (
                "ado_wiki",
                json!({"ado_configuration": {"organization_url": "https://dev.azure.com/contoso/", "token": "fixture"}, "project": "Fabrikam"}),
            ),
            (
                "ado_repos",
                json!({"ado_configuration": {"organization_url": "https://dev.azure.com/contoso/", "token": "fixture"}, "project": "Fabrikam", "repository_id": "repo", "base_branch": "main", "active_branch": "main"}),
            ),
            (
                // No delegated token: every tool is the authorization guard,
                // and the readers and upload still need the Office host.
                "sharepoint",
                json!({"sharepoint_configuration": {"client_id": "client-id", "client_secret": "secret", "site_url": "https://tenant.sharepoint.com/sites/default", "oauth_discovery_endpoint": "https://login.example.test/.well-known/openid-configuration", "configuration_uuid": "00000000-0000-4000-8000-000000000123", "scopes": ["Sites.Read.All"]}, "site_path": "teams/project"}),
            ),
            (
                "outlook",
                json!({"outlook_configuration": {"client_id": "client-id", "oauth_discovery_endpoint": "https://login.example.test/tenant/v2.0", "configuration_uuid": "00000000-0000-4000-8000-000000000124", "scopes": ["Mail.Read"]}, "access": "read_write"}),
            ),
            (
                "outlook_calendar",
                json!({"outlook_configuration": {"client_id": "client-id", "oauth_discovery_endpoint": "https://login.example.test/tenant/v2.0", "configuration_uuid": "00000000-0000-4000-8000-000000000124", "scopes": ["Calendars.Read"]}, "access": "read_write"}),
            ),
        ];
        if cfg!(feature = "toolkit-delta-lake") {
            table.push((
                "delta_lake",
                json!({"delta_lake_configuration": {"aws_access_key_id": "AKIAFIXTURE", "aws_secret_access_key": "secret", "aws_region": "us-east-1", "s3_path": "s3://fixture-bucket/tables/events"}}),
            ));
        }
        if cfg!(feature = "toolkit-sql") {
            table.push(("sql", json!({"dialect": "postgres", "database_name": "db", "sql_configuration": {"host": "database.example.test", "port": null, "username": "u", "password": "p"}})));
        }
        table
    }

    fn policy() -> Arc<ToolAdmissionPolicy> {
        Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).expect("policy"))
    }

    /// One reporting materialization of `tool_type` with `selected`: the tool
    /// names built, the tool names reported left out, and how many toolkits
    /// were left out whole.
    async fn run(
        tool_type: &str,
        settings: &Value,
        selected: &[&str],
    ) -> Result<(Vec<String>, Vec<(String, LeftOutReason)>, usize), String> {
        run_with(tool_type, settings, selected, None).await
    }

    /// `run` with `artifacts` lent (the file store and Office host).
    async fn run_with(
        tool_type: &str,
        settings: &Value,
        selected: &[&str],
        artifacts: Option<&crate::toolkits::families::artifact::ArtifactToolAuthority>,
    ) -> Result<(Vec<String>, Vec<(String, LeftOutReason)>, usize), String> {
        let mut settings = settings.clone();
        settings["selected_tools"] = json!(selected);
        let version = json!({"tools": [{"id": "00000000-0000-0000-0000-000000000003", "type": tool_type, "toolkit_name": "kit", "settings": settings}]});
        let policy = policy();
        let snapshot =
            FrozenToolSnapshot::from_version_details(version.as_object().expect("version"))
                .expect("snapshot")
                .apply_policy(&policy);
        let materialized = materialize_configured_toolsets_reporting_refusals(
            &snapshot,
            &policy,
            &serde_json::Map::new(),
            artifacts,
            IndexToolSupport::Withheld(IndexToolsWithheld::NoVectorStore),
        )
        .await
        .map_err(|error| format!("{tool_type}: {error:?}"))?;
        let context: Arc<dyn ReadonlyContext> =
            Arc::new(adk_tool::SimpleToolContext::new("matrix"));
        let mut built = Vec::new();
        for toolset in &materialized.toolsets {
            for tool in toolset.tools(Arc::clone(&context)).await.expect("tools") {
                built.push(tool.name().to_owned());
            }
        }
        let reported = materialized
            .left_out
            .iter()
            .filter_map(|toolkit| {
                toolkit
                    .tool_name()
                    .map(|name| (name.to_owned(), toolkit.cause()))
            })
            .collect();
        let whole = materialized
            .left_out
            .iter()
            .filter(|toolkit| toolkit.tool_name().is_none())
            .count();
        Ok((built, reported, whole))
    }

    /// The freeze the main service writes for an agent with blocked tools
    /// (the shared fixture, which the main service's test asserts too), and
    /// what the worker offers from it. A toolkit whose selected tools are all
    /// blocked is not in the frozen list, so it offers nothing; one with an
    /// empty selection offers every tool that is not blocked, which is why an
    /// all-blocked selection is never frozen as an empty one.
    #[tokio::test]
    async fn a_toolkit_whose_selected_tools_are_all_blocked_offers_nothing() {
        let fixture: Value = serde_json::from_str(include_str!(
            "../../tests/fixtures/blocked_selection_freeze.json"
        ))
        .expect("the shared fixture");
        let blocked: BTreeMap<String, Vec<String>> =
            serde_json::from_value(fixture["worker_blocked_tools"].clone())
                .expect("the blocked tools");
        let policy = Arc::new(ToolAdmissionPolicy::new(&[], &blocked).expect("policy"));
        let version = json!({"tools": fixture["frozen_tools"]});
        let offered = offered(&version, &policy).await.expect("the toolkits");
        let expected: BTreeMap<String, BTreeSet<String>> =
            serde_json::from_value(fixture["offered"].clone()).expect("the offered tools");
        assert_eq!(offered, expected);
    }

    /// The tools a frozen version offers under `policy`, by toolkit.
    async fn offered(
        version: &Value,
        policy: &Arc<ToolAdmissionPolicy>,
    ) -> Result<BTreeMap<String, BTreeSet<String>>, String> {
        let snapshot =
            FrozenToolSnapshot::from_version_details(version.as_object().expect("version"))
                .expect("snapshot")
                .apply_policy(policy);
        let context: Arc<dyn ReadonlyContext> =
            Arc::new(adk_tool::SimpleToolContext::new("blocked-selection"));
        let mut offered: BTreeMap<String, BTreeSet<String>> = BTreeMap::new();
        for reference in snapshot.iter() {
            let (toolset, _) = materialize(reference, policy, &Map::new(), None, None)
                .await
                .map_err(|error| format!("{}: {error:?}", reference.tool_type()))?;
            let names = offered
                .entry(reference.toolkit_name().to_owned())
                .or_default();
            for tool in toolset.tools(Arc::clone(&context)).await.expect("tools") {
                names.insert(tool.name().to_owned());
            }
        }
        Ok(offered)
    }

    /// An empty selection is the family's own set of tools. For every family a
    /// blocked tool stays out of it and the other tools stay in. `SharePoint`
    /// has no such set: it is not built without a selected tool.
    #[tokio::test]
    async fn a_blocked_tool_never_comes_back_through_an_empty_selection() {
        let mut families = family_settings();
        families.extend([
            (
                "web",
                json!({"providers": {"tavily": {"api_key": "fixture"}}}),
            ),
            (
                "host_intel",
                json!({"providers": {"shodan": {"api_key": "fixture"}}}),
            ),
            (
                "tavily",
                json!({"tavily_configuration": {"api_key": "fixture"}}),
            ),
            ("browser", json!({})),
        ]);
        let mut failures = Vec::new();
        for (tool_type, mut settings) in families {
            settings["selected_tools"] = json!([]);
            let version = json!({"tools": [{"id": "00000000-0000-0000-0000-000000000003", "type": tool_type, "toolkit_name": "kit", "settings": settings}]});
            let built = offered(&version, &policy()).await;
            if tool_type == "sharepoint" {
                if let Ok(offered) = built {
                    failures.push(format!("{tool_type}: nothing selected, offers {offered:?}"));
                }
                continue;
            }
            let all = match built {
                Ok(mut offered) => offered.remove("kit").unwrap_or_default(),
                Err(error) => {
                    failures.push(error);
                    continue;
                }
            };
            let Some(blocked) = all.first().cloned() else {
                failures.push(format!("{tool_type}: an empty selection offers nothing"));
                continue;
            };
            // The main service writes a rule for Kubernetes under both names
            // of the type (`worker_blocked_tools` of the shared fixture).
            let names = match tool_type {
                "k8s" => vec!["k8s", "kubernetes"],
                other => vec![other],
            };
            let rules = names
                .into_iter()
                .map(|name| (name.to_owned(), vec![blocked.clone()]))
                .collect();
            let policy = Arc::new(ToolAdmissionPolicy::new(&[], &rules).expect("policy"));
            let mut expected = all;
            expected.remove(&blocked);
            match offered(&version, &policy).await {
                Ok(mut offered) => {
                    let left = offered.remove("kit").unwrap_or_default();
                    if left != expected {
                        failures.push(format!("{tool_type}: {blocked} blocked, offers {left:?}"));
                    }
                }
                Err(error) => failures.push(error),
            }
        }
        assert!(failures.is_empty(), "{failures:#?}");
    }

    /// Review C6: every formerly strict family, end to end. `[served,
    /// unknown]` builds the toolkit with exactly the served tool and reports
    /// the unknown one; the toolkit itself is never left out.
    #[tokio::test]
    async fn a_served_and_an_unknown_name_build_the_served_tool_and_report_the_unknown() {
        let mut failures = Vec::new();
        for (tool_type, settings) in family_settings() {
            let catalog = family_tool_catalog(tool_type).expect(tool_type);
            let served = catalog
                .iter()
                .find(|(_, needs_file_store)| !needs_file_store)
                .map_or_else(
                    || panic!("{tool_type} serves a host-free tool"),
                    |(name, _)| *name,
                );
            match run(tool_type, &settings, &[served, MADE_UP]).await {
                Err(error) => failures.push(error),
                Ok((built, reported, whole)) => {
                    if whole != 0
                        || built != [served]
                        || reported != [(MADE_UP.to_owned(), LeftOutReason::ToolNotServed)]
                    {
                        failures.push(format!(
                            "{tool_type}: built={built:?} reported={reported:?} whole={whole}"
                        ));
                    }
                }
            }
        }
        assert!(failures.is_empty(), "{failures:#?}");
    }

    /// Review C2: for every family, what the notice reports left out is
    /// exactly what the build did not serve. Selecting the whole catalogue
    /// (and one unknown name) on a path that lends no file store, each name
    /// is either built or reported, never both and never neither.
    #[tokio::test]
    async fn every_name_is_either_built_or_reported_never_both() {
        let mut failures = Vec::new();
        for (tool_type, settings) in family_settings() {
            let catalog = family_tool_catalog(tool_type).expect(tool_type);
            let mut selected: Vec<&str> = catalog.iter().map(|(name, _)| *name).collect();
            selected.push(MADE_UP);
            let (built, reported, whole) = match run(tool_type, &settings, &selected).await {
                Ok(outcome) => outcome,
                Err(error) => {
                    failures.push(error);
                    continue;
                }
            };
            if whole != 0 {
                failures.push(format!("{tool_type} was left out whole"));
                continue;
            }
            let built: BTreeSet<&str> = built.iter().map(String::as_str).collect();
            let reported: BTreeSet<&str> = reported.iter().map(|(name, _)| name.as_str()).collect();
            let both: Vec<&&str> = built.intersection(&reported).collect();
            if !both.is_empty() {
                failures.push(format!("{tool_type}: built AND reported {both:?}"));
            }
            let selected: BTreeSet<&str> = selected.into_iter().collect();
            let accounted: BTreeSet<&str> = built.union(&reported).copied().collect();
            let lost: Vec<&&str> = selected.difference(&accounted).collect();
            if !lost.is_empty() {
                failures.push(format!("{tool_type}: neither built nor reported {lost:?}"));
            }
            for (name, needs_file_store) in &catalog {
                if super::wait_bound_tools(tool_type).contains(name) {
                    // Reported on a path that lends no wait authority.
                    continue;
                }
                if reported.contains(name) != *needs_file_store {
                    failures.push(format!(
                        "{tool_type}.{name}: needs_file_store={needs_file_store} but reported={}",
                        reported.contains(name)
                    ));
                }
            }
        }
        assert!(failures.is_empty(), "{failures:#?}");
    }

    /// Review round 2: the same agreement with the file store LENT. Every
    /// catalogued tool is then built, the file-store ones included; only the
    /// unknown name is reported. A family that flags a tool as needing the
    /// file store but leaves it out even with one lent is caught here.
    #[tokio::test]
    async fn with_the_file_store_lent_every_catalogued_tool_is_built() {
        let authority = dispatch_authority().with_external_waits(
            crate::toolkits::families::github::external_wait::ExternalWaitAuthority::new(Arc::new(
                crate::toolkits::github_wait_tests::NoWaitHost,
            )),
        );
        let mut failures = Vec::new();
        for (tool_type, settings) in family_settings() {
            let catalog = family_tool_catalog(tool_type).expect(tool_type);
            let mut selected: Vec<&str> = catalog.iter().map(|(name, _)| *name).collect();
            selected.push(MADE_UP);
            match run_with(tool_type, &settings, &selected, Some(&authority)).await {
                Err(error) => failures.push(error),
                Ok((built, reported, whole)) => {
                    let built: BTreeSet<&str> = built.iter().map(String::as_str).collect();
                    let missing: Vec<&str> = catalog
                        .iter()
                        .map(|(name, _)| *name)
                        .filter(|name| !built.contains(name))
                        .collect();
                    if whole != 0
                        || !missing.is_empty()
                        || reported != [(MADE_UP.to_owned(), LeftOutReason::ToolNotServed)]
                    {
                        failures.push(format!(
                            "{tool_type}: missing={missing:?} reported={reported:?} whole={whole}"
                        ));
                    }
                }
            }
        }
        assert!(failures.is_empty(), "{failures:#?}");
    }

    /// #3578: a toolkit saved without its credential is LEFT OUT of the
    /// turn and named, for every served family; it never fails the turn.
    /// Before, a Jira toolkit with no credential answered every message with
    /// "The runtime operation failed.". A served toolkit beside it still
    /// builds, and the notice repeats no setting value.
    #[tokio::test]
    async fn a_toolkit_without_its_credential_is_left_out_never_fatal() {
        let policy = policy();
        let mut failures = Vec::new();
        let mut checked = Vec::new();
        for (tool_type, settings) in family_settings() {
            let Some(object) = settings.as_object() else {
                continue;
            };
            let credentials: Vec<&String> = object
                .keys()
                .filter(|key| key.ends_with("_configuration"))
                .collect();
            if credentials.is_empty() {
                continue;
            }
            // One host-free served tool, so the served twin builds on a path
            // that lends no file store.
            let Some((served_tool, _)) = family_tool_catalog(tool_type)
                .unwrap_or_default()
                .into_iter()
                .find(|(_, needs_file_store)| !needs_file_store)
            else {
                continue;
            };
            let mut served = object.clone();
            served.insert("selected_tools".to_owned(), json!([served_tool]));
            let mut stripped = served.clone();
            for key in credentials {
                stripped.remove(key);
            }
            let version = json!({"tools": [
                {"id": "00000000-0000-0000-0000-000000000003", "type": tool_type, "toolkit_name": "no-credential", "settings": stripped},
                {"id": "00000000-0000-0000-0000-000000000004", "type": tool_type, "toolkit_name": "served", "settings": served}
            ]});
            let snapshot =
                FrozenToolSnapshot::from_version_details(version.as_object().expect("version"))
                    .expect("snapshot")
                    .apply_policy(&policy);
            let materialized = match materialize_configured_toolsets_reporting_refusals(
                &snapshot,
                &policy,
                &serde_json::Map::new(),
                None,
                IndexToolSupport::Withheld(IndexToolsWithheld::NoVectorStore),
            )
            .await
            {
                Ok(materialized) => materialized,
                Err(error) => {
                    failures.push(format!("{tool_type}: the turn failed: {error:?}"));
                    continue;
                }
            };
            let whole: Vec<_> = materialized
                .left_out
                .iter()
                .filter(|toolkit| toolkit.tool_name().is_none())
                .collect();
            if whole
                .iter()
                .any(|toolkit| toolkit.toolkit_name() == "served")
            {
                failures.push(format!("{tool_type}: the served toolkit was left out"));
            }
            if let Some(toolkit) = whole
                .iter()
                .find(|toolkit| toolkit.toolkit_name() == "no-credential")
            {
                if toolkit.reason_code() != "unsupported_setting"
                    || toolkit.toolkit_type() != tool_type
                    || toolkit.reason().contains("fixture")
                {
                    failures.push(format!("{tool_type}: {toolkit:?}"));
                }
                checked.push(tool_type);
            }
        }
        assert!(failures.is_empty(), "{failures:#?}");
        for family in ["jira", "confluence"] {
            assert!(
                checked.contains(&family),
                "{family} without a credential was not left out: {checked:?}"
            );
        }
    }

    /// #3578: the Jira and Confluence toolkits of the report name the
    /// missing credential, in the sentence the opening notice shows; a
    /// caller with no notice (a direct tool run) still refuses the toolkit
    /// as user-fixable configuration.
    #[tokio::test]
    async fn a_missing_atlassian_credential_is_named_and_stays_strict_without_a_notice() {
        use super::{
            ToolsetMaterializationErrorCode, left_out_toolkits_notice_text,
            materialize_configured_toolsets_with_tokens_and_authorization,
        };
        use crate::toolkits::families::UnsupportedSetting;
        let policy = policy();
        let version = json!({"tools": [
            {"id": "00000000-0000-0000-0000-000000000001", "type": "jira", "toolkit_name": "qa-tk-bad", "settings": {
                "jira_configuration": {"base_url": "https://jira.example.test", "hosting": "Server", "username": "svc", "api_key": ""},
                "selected_tools": ["search_using_jql"]}},
            {"id": "00000000-0000-0000-0000-000000000002", "type": "confluence", "toolkit_name": "wiki", "settings": {"space": "ENG"}}
        ]});
        let snapshot =
            FrozenToolSnapshot::from_version_details(version.as_object().expect("version"))
                .expect("snapshot")
                .apply_policy(&policy);
        let materialized = materialize_configured_toolsets_reporting_refusals(
            &snapshot,
            &policy,
            &serde_json::Map::new(),
            None,
            IndexToolSupport::Withheld(IndexToolsWithheld::NoVectorStore),
        )
        .await
        .expect("a toolkit without a credential does not fail the turn");
        assert!(materialized.toolsets.is_empty());
        assert_eq!(materialized.left_out.len(), 2);
        let notice = left_out_toolkits_notice_text(&materialized.left_out).expect("a notice");
        let reason = UnsupportedSetting::CredentialMissing.reason();
        assert_eq!(
            notice,
            format!(
                "toolkit 'qa-tk-bad' (jira) is not enabled on this worker: {reason}\n\
                 toolkit 'wiki' (confluence) is not enabled on this worker: {reason}"
            )
        );
        assert!(!notice.contains("jira.example.test") && !notice.contains("svc"));

        let Err(error) = materialize_configured_toolsets_with_tokens_and_authorization(
            &snapshot,
            &policy,
            &serde_json::Map::new(),
        )
        .await
        else {
            panic!("a caller with no notice must not drop the toolkit silently");
        };
        assert_eq!(
            error.code(),
            ToolsetMaterializationErrorCode::InvalidConfiguration
        );
        assert_eq!(error.refusal_reason(), Some(reason));
    }

    /// #3992: a nested agent or pipeline whose host lends no provider bridge
    /// (#4015 lends it wherever the root has one) leaves its provider
    /// toolkit out, named with the reason, and the rest of the build goes on
    /// (never a failed turn, never a silent drop).
    #[tokio::test]
    async fn a_nested_caller_names_a_provider_toolkit_it_cannot_reach() {
        use super::materialize_configured_toolsets_leaving_out_unusable;
        use crate::toolkits::families::UnsupportedSetting;
        let policy = policy();
        let version = json!({"tools": [
            {"id": "00000000-0000-0000-0000-000000000041", "type": "wikis_query", "toolkit_name": "team-wiki", "settings": {}}
        ]});
        let snapshot =
            FrozenToolSnapshot::from_version_details(version.as_object().expect("version"))
                .expect("snapshot")
                .apply_policy(&policy);
        let materialized = materialize_configured_toolsets_leaving_out_unusable(
            &snapshot,
            &policy,
            &serde_json::Map::new(),
            None,
            IndexToolSupport::Withheld(IndexToolsWithheld::NoVectorStore),
            None,
        )
        .await
        .expect("a provider toolkit without the bridge does not fail a nested build");
        assert!(materialized.toolsets.is_empty());
        assert_eq!(materialized.left_out.len(), 1);
        let toolkit = &materialized.left_out[0];
        assert_eq!(toolkit.toolkit_name(), "team-wiki");
        assert_eq!(toolkit.toolkit_type(), "wikis_query");
        assert_eq!(toolkit.reason_code(), "unsupported_setting");
        assert_eq!(
            toolkit.reason(),
            UnsupportedSetting::ProviderToolkitNotLent.reason()
        );
    }

    /// #3598: a caller with no notice of its own (a nested agent, a saved
    /// pipeline, a pipeline root) leaves a toolkit without its credential out
    /// and gets it back to name, while a deliberately refused setting still
    /// refuses the build.
    #[tokio::test]
    async fn a_nested_caller_leaves_out_a_toolkit_without_a_credential_and_stays_strict_otherwise()
    {
        use super::{
            ToolsetMaterializationErrorCode, materialize_configured_toolsets_leaving_out_unusable,
        };
        use crate::toolkits::families::UnsupportedSetting;
        let policy = policy();
        let build = |version: Value| {
            let policy = Arc::clone(&policy);
            async move {
                let snapshot =
                    FrozenToolSnapshot::from_version_details(version.as_object().expect("version"))
                        .expect("snapshot")
                        .apply_policy(&policy);
                materialize_configured_toolsets_leaving_out_unusable(
                    &snapshot,
                    &policy,
                    &serde_json::Map::new(),
                    None,
                    IndexToolSupport::Withheld(IndexToolsWithheld::NoVectorStore),
                    None,
                )
                .await
            }
        };
        let materialized = build(json!({"tools": [
            {"id": "00000000-0000-0000-0000-000000000001", "type": "jira", "toolkit_name": "qa-tk-bad",
                "settings": {"selected_tools": ["search_using_jql"]}}
        ]}))
        .await
        .expect("a toolkit without a credential does not fail a nested build");
        assert!(materialized.toolsets.is_empty());
        assert_eq!(materialized.left_out.len(), 1);
        let toolkit = &materialized.left_out[0];
        assert_eq!(toolkit.toolkit_name(), "qa-tk-bad");
        assert_eq!(toolkit.toolkit_type(), "jira");
        assert_eq!(toolkit.reason_code(), "unsupported_setting");
        assert_eq!(
            toolkit.reason(),
            UnsupportedSetting::CredentialMissing.reason()
        );

        let Err(error) = build(json!({"tools": [
            {"id": "00000000-0000-0000-0000-000000000002", "type": "jira", "toolkit_name": "tracker", "settings": {
                "jira_configuration": {"base_url": "https://jira.example.test",
                    "hosting": "Server", "username": "svc", "api_key": "kept-secret"},
                "verify_ssl": false, "selected_tools": ["search_using_jql"]}}
        ]}))
        .await
        else {
            panic!("a deliberately refused setting must still refuse a nested build");
        };
        assert_eq!(
            error.code(),
            ToolsetMaterializationErrorCode::UnsupportedToolkit
        );
        assert_eq!(
            error.refusal_reason(),
            Some(UnsupportedSetting::VerifySslDisabled.reason())
        );
    }

    /// #4028: Main leaves a toolkit whose credential was deleted out of the
    /// frozen snapshot, marked with `unavailable_reason`. It is never built
    /// (an MCP one included), the ordinary and the nested paths name it, the
    /// other toolkits are unaffected, and a strict caller refuses it.
    #[tokio::test]
    async fn a_toolkit_main_left_out_for_its_credential_is_named_never_built() {
        use super::{
            left_out_toolkits_notice_text, materialize_configured_toolsets_leaving_out_unusable,
            materialize_configured_toolsets_reporting_refusals,
            materialize_configured_toolsets_with_tokens_and_authorization,
        };
        use crate::toolkits::families::UnsupportedSetting;
        let policy = policy();
        let version = json!({"tools": [
            {"id": "00000000-0000-0000-0000-000000000001", "type": "github", "toolkit_name": "qa5-tk14-broken", "name": "qa5-tk14-broken",
                "settings": {}, "unavailable_reason": "toolkit.credential_unavailable"},
            {"id": "00000000-0000-0000-0000-000000000002", "type": "mcp_github", "toolkit_name": "gone-mcp",
                "settings": {}, "unavailable_reason": "toolkit.credential_unavailable"}
        ]});
        let frozen =
            FrozenToolSnapshot::from_version_details(version.as_object().expect("version"))
                .expect("snapshot");
        assert_eq!(
            frozen.len(),
            0,
            "a left-out toolkit is never a reference to build"
        );
        let snapshot = frozen.apply_policy(&policy);
        assert_eq!(snapshot.left_out().len(), 2);
        let reason = UnsupportedSetting::CredentialUnavailable.reason();

        let materialized = materialize_configured_toolsets_reporting_refusals(
            &snapshot,
            &policy,
            &serde_json::Map::new(),
            None,
            IndexToolSupport::Withheld(IndexToolsWithheld::NoVectorStore),
        )
        .await
        .expect("a toolkit whose credential is gone does not fail the turn");
        assert!(materialized.toolsets.is_empty());
        let named: Vec<_> = materialized
            .left_out
            .iter()
            .map(|toolkit| {
                (
                    toolkit.toolkit_name(),
                    toolkit.toolkit_type(),
                    toolkit.reason(),
                )
            })
            .collect();
        assert_eq!(
            named,
            [
                ("qa5-tk14-broken", "github", reason),
                ("gone-mcp", "mcp_github", reason)
            ]
        );
        let notice = left_out_toolkits_notice_text(&materialized.left_out).expect("a notice");
        assert!(notice.contains(&format!(
            "toolkit 'qa5-tk14-broken' (github) is not available: {reason}"
        )));
        assert!(
            materialized
                .left_out
                .iter()
                .all(|toolkit| toolkit.reason_code() == "toolkit.credential_unavailable")
        );

        let nested = materialize_configured_toolsets_leaving_out_unusable(
            &snapshot,
            &policy,
            &serde_json::Map::new(),
            None,
            IndexToolSupport::Withheld(IndexToolsWithheld::NoVectorStore),
            None,
        )
        .await
        .expect("a nested build leaves it out too");
        assert_eq!(nested.left_out.len(), 2);

        let Err(error) = materialize_configured_toolsets_with_tokens_and_authorization(
            &snapshot,
            &policy,
            &serde_json::Map::new(),
        )
        .await
        else {
            panic!("a caller with no notice must not drop the toolkit silently");
        };
        assert_eq!(error.refusal_reason(), Some(reason));
    }

    /// Review C1: every key of `family_tool_catalog` reaches a family in
    /// `materialize`, never the unsupported fallthrough, so the catalogue and
    /// the dispatch cannot disagree in either direction.
    #[tokio::test]
    async fn every_catalogued_type_is_dispatched() {
        use super::ToolsetMaterializationErrorCode;
        let document: Value = serde_json::from_str(include_str!(
            "../../../../../services/elitea-main/internal/runtimecomposition/current_rust_worker_toolkit_capability_snapshot.json"
        ))
        .expect("capability");
        let settings: BTreeMap<&str, Value> = family_settings().into_iter().collect();
        let authority = dispatch_authority();
        let policy = policy();
        let mut checked = 0;
        for tool_type in document["supported_tool_types"].as_array().expect("types") {
            let tool_type = tool_type.as_str().expect("type");
            // memory dispatches in materialize_all (no family half).
            if tool_type == "memory" || family_tool_catalog(tool_type).is_none() {
                continue;
            }
            let fixture = settings.get(tool_type).cloned();
            let has_fixture = fixture.is_some()
                || matches!(
                    tool_type,
                    "artifact" | "pptx" | "docx" | "xlsx" | "imagegen"
                );
            let mut toolkit = fixture.unwrap_or_else(|| json!({}));
            toolkit["bucket_name"] = json!("bucket");
            toolkit["bucket"] = json!("bucket");
            // One served tool, so a family that refuses an empty selection
            // (SharePoint) builds rather than answering unsupported.
            let first = family_tool_catalog(tool_type).expect(tool_type)[0].0;
            toolkit["selected_tools"] = json!([first]);
            let version = json!({"tools": [{"id": "00000000-0000-0000-0000-000000000003", "type": tool_type, "toolkit_name": "kit", "settings": toolkit}]});
            let snapshot =
                FrozenToolSnapshot::from_version_details(version.as_object().expect("version"))
                    .expect("snapshot")
                    .apply_policy(&policy);
            let reference = snapshot.iter().next().expect("reference");
            let result = materialize(
                reference,
                &policy,
                &serde_json::Map::new(),
                Some(&authority),
                None,
            )
            .await;
            match result {
                // A family with a working fixture must BUILD.
                Err(error) if has_fixture => {
                    panic!("{tool_type} did not build from its fixture: {error:?}")
                }
                // Without one (a credential this test does not carry), its
                // own config refusal proves the dispatch reached it.
                Err(error) => assert_ne!(
                    error.code(),
                    ToolsetMaterializationErrorCode::UnsupportedToolkit,
                    "{tool_type} has a catalogue but no dispatch arm"
                ),
                Ok(_) => {}
            }
            checked += 1;
        }
        assert!(
            checked >= 40,
            "only {checked} catalogued types were checked"
        );
    }

    /// #3992: a provider toolkit on a path that lends no bridge is refused
    /// with a reason that names why, which every leaving-out path reports.
    #[tokio::test]
    async fn a_provider_toolkit_without_the_bridge_is_unsupported() {
        use super::ToolsetMaterializationErrorCode;
        use crate::toolkits::families::UnsupportedSetting;
        let policy = policy();
        for tool_type in ["wikis_query", "inventory_search"] {
            let version = json!({"tools": [{"id": "00000000-0000-0000-0000-000000000041", "type": tool_type, "toolkit_name": "kit", "settings": {}}]});
            let snapshot =
                FrozenToolSnapshot::from_version_details(version.as_object().expect("version"))
                    .expect("snapshot")
                    .apply_policy(&policy);
            let reference = snapshot.iter().next().expect("reference");
            let authority = dispatch_authority();
            let Err(error) = materialize(
                reference,
                &policy,
                &serde_json::Map::new(),
                Some(&authority),
                None,
            )
            .await
            else {
                panic!("{tool_type} built without a bridge");
            };
            assert_eq!(
                error.code(),
                ToolsetMaterializationErrorCode::UnsupportedToolkit,
                "{tool_type}"
            );
            assert_eq!(
                error.refusal_reason(),
                Some(UnsupportedSetting::ProviderToolkitNotLent.reason()),
                "{tool_type}"
            );
        }
    }

    /// A toolkit type with the Access setting: a read only toolkit whose
    /// selection is change tools only is refused with a sentence that says
    /// what to do, and each change tool of a mixed selection is named.
    #[tokio::test]
    async fn read_only_access_is_applied_before_the_family_and_named_in_the_notice() {
        use super::{LeftOutReason, REASON_READ_ONLY, UnsupportedSetting, withheld_by_access};
        let policy = policy();
        for (settings, refused, withheld) in [
            (
                json!({"selected_tools": ["send_mail"]}),
                true,
                vec!["send_mail"],
            ),
            (
                json!({"selected_tools": ["list_messages", "send_mail"], "access": "read_only"}),
                false,
                vec!["send_mail"],
            ),
            (
                json!({"selected_tools": ["send_mail"], "access": "read_write"}),
                false,
                vec![],
            ),
        ] {
            let version = json!({"tools": [{"id": "00000000-0000-0000-0000-000000000042", "type": "outlook", "toolkit_name": "kit", "settings": settings}]});
            let snapshot =
                FrozenToolSnapshot::from_version_details(version.as_object().expect("version"))
                    .expect("snapshot")
                    .apply_policy(&policy);
            let reference = snapshot.iter().next().expect("reference");
            let refusal = materialize(reference, &policy, &serde_json::Map::new(), None, None)
                .await
                .err()
                .and_then(super::ToolsetMaterializationError::refusal_reason);
            assert_eq!(
                refusal == Some(UnsupportedSetting::AccessReadOnly.reason()),
                refused,
                "{settings}"
            );
            let selected: Vec<Box<str>> = settings["selected_tools"]
                .as_array()
                .expect("a selection")
                .iter()
                .map(|name| name.as_str().expect("a name").into())
                .collect();
            let named: Vec<_> = withheld
                .iter()
                .map(|name| {
                    (
                        (*name).to_owned(),
                        LeftOutReason::ToolNotServed,
                        REASON_READ_ONLY,
                    )
                })
                .collect();
            assert_eq!(
                withheld_by_access(reference, &selected),
                named,
                "{settings}"
            );
        }
    }

    /// The artifact authority with an Office host that also serves images:
    /// the families built on a host (Office, imagegen) are unsupported
    /// without one, by design, which is not a missing dispatch arm.
    fn dispatch_authority() -> crate::toolkits::families::artifact::ArtifactToolAuthority {
        use crate::toolkits::families::office_host::SharedOfficeToolHost;
        let host: SharedOfficeToolHost =
            Arc::new(crate::toolkits::imagegen_tests::FakeHost::default());
        crate::toolkits::families::artifact::ArtifactToolAuthority::new(Arc::new(
            crate::toolkits::imagegen_tests::NoPlatform,
        ))
        .with_office(host)
    }
}
