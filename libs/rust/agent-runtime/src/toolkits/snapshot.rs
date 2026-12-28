use std::collections::HashSet;
use std::fmt;
use std::str::FromStr;

use elitea_object_ids::{
    ApplicationId, ApplicationVersionId, ParticipantId, ProjectId, ToolkitId, UserId,
};
use serde_json::{Map, Value};

use crate::request::{AgentExecutionKind, AgentExecutionRequest};

use super::policy::{ToolAdmissionDecision, ToolAdmissionPolicy};

const MAX_FROZEN_TOOL_REFERENCES: usize = 1_024;
const MAX_TOOL_IDENTIFIER_BYTES: usize = 1_024;
const MAX_SELECTED_TOOLS: usize = 1_024;

/// Stable, data-free failure categories for a frozen tool snapshot.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum FrozenToolSnapshotErrorCode {
    InvalidInput,
    ResourceExhausted,
}

/// A malformed or over-limit tool snapshot.
///
/// Raw settings can contain secret references and endpoint metadata. Debug and
/// display output therefore expose only a stable category and message.
#[derive(Clone, Copy)]
pub struct FrozenToolSnapshotError {
    code: FrozenToolSnapshotErrorCode,
    message: &'static str,
}

impl FrozenToolSnapshotError {
    #[must_use]
    pub const fn code(self) -> FrozenToolSnapshotErrorCode {
        self.code
    }
}

impl fmt::Debug for FrozenToolSnapshotError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("FrozenToolSnapshotError")
            .field("code", &self.code)
            .finish_non_exhaustive()
    }
}

impl fmt::Display for FrozenToolSnapshotError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str(self.message)
    }
}

impl std::error::Error for FrozenToolSnapshotError {}

/// The materialization family selected by Main's frozen toolkit type.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum FrozenToolKind {
    Configured,
    Mcp,
    Application,
}

/// A validated view over the immutable tool documents owned by one request.
///
/// This view borrows settings rather than copying them. It has no `Debug` or
/// `Clone` implementation and cannot outlive the admitted request.
pub struct FrozenToolSnapshot<'a> {
    references: Vec<FrozenToolReference<'a>>,
    /// Toolkits Main froze as left out (#4028, `unavailable_reason`): never
    /// materialized, only named on the run's notice.
    left_out: Vec<FrozenToolReference<'a>>,
}

/// Frozen references after whole-toolkit deployment policy is applied.
///
/// Specific tool-name restrictions are evaluated again after materialization,
/// when concrete ADK tool identities exist.
pub struct AdmittedToolSnapshot<'a> {
    references: Vec<FrozenToolReference<'a>>,
    left_out: Vec<FrozenToolReference<'a>>,
}

impl<'a> FrozenToolSnapshot<'a> {
    /// Validate one exact toolkit frozen for direct external-MCP execution.
    /// Nested applications are a separate external capability and cannot be
    /// smuggled through the direct toolkit command.
    pub fn from_toolkit(toolkit: &'a Value) -> Result<Self, FrozenToolSnapshotError> {
        // A direct run names one toolkit to run: Main never sends one it
        // left out, and there is nothing to run without it.
        if left_out_reason(toolkit)?.is_some() {
            return Err(invalid_input());
        }
        let reference = parse_reference(toolkit)?;
        if reference.kind() == FrozenToolKind::Application {
            return Err(invalid_input());
        }
        Ok(Self {
            references: vec![reference],
            left_out: Vec::new(),
        })
    }

    /// Select and validate the authoritative tool list for this request kind.
    ///
    /// Application turns use `application.version_details.tools`; ad-hoc turns
    /// use the top-level `tools` list. Supplying tools through both paths fails
    /// closed rather than creating an ambiguous materialization source.
    pub fn from_request(
        request: &'a AgentExecutionRequest,
    ) -> Result<Self, FrozenToolSnapshotError> {
        Self::from_values(authoritative_tools(request)?)
    }

    /// Validate a nested application's already-frozen tool list.
    pub fn from_version_details(
        version: &'a Map<String, Value>,
    ) -> Result<Self, FrozenToolSnapshotError> {
        let source = version
            .get("tools")
            .and_then(Value::as_array)
            .ok_or_else(invalid_input)?;
        Self::from_values(source)
    }

    /// Parse a frozen tool list: the first entry of a toolkit id wins, and an
    /// entry Main marked as left out is kept apart from the ones to build.
    fn from_values(source: &'a [Value]) -> Result<Self, FrozenToolSnapshotError> {
        if source.len() > MAX_FROZEN_TOOL_REFERENCES {
            return Err(resource_exhausted());
        }
        let mut toolkit_ids = HashSet::with_capacity(source.len());
        let mut references = Vec::with_capacity(source.len());
        let mut left_out = Vec::new();
        for value in source {
            let marked = left_out_reason(value)?.is_some();
            let reference = parse_reference(value)?;
            if marked && reference.kind() == FrozenToolKind::Application {
                return Err(invalid_input());
            }
            if reference
                .tool_id()
                .is_some_and(|tool_id| !toolkit_ids.insert(tool_id))
            {
                continue;
            }
            if marked {
                left_out.push(reference);
            } else {
                references.push(reference);
            }
        }
        Ok(Self {
            references,
            left_out,
        })
    }

    #[must_use]
    pub fn len(&self) -> usize {
        self.references.len()
    }

    #[must_use]
    pub fn is_empty(&self) -> bool {
        self.references.is_empty()
    }

    /// Remove blocked toolkit families before credentials or clients exist.
    #[must_use]
    pub fn apply_policy(mut self, policy: &ToolAdmissionPolicy) -> AdmittedToolSnapshot<'a> {
        let allowed = |reference: &FrozenToolReference<'_>| {
            policy.toolkit_decision(reference.tool_type()) == ToolAdmissionDecision::Allowed
        };
        self.references.retain(allowed);
        // A blocked family is not named either: it was never offered.
        self.left_out.retain(allowed);
        AdmittedToolSnapshot {
            references: self.references,
            left_out: self.left_out,
        }
    }

    pub fn iter(&self) -> impl ExactSizeIterator<Item = &FrozenToolReference<'a>> {
        self.references.iter()
    }

    /// Whether Main left the toolkit stored under `alias` out of the run
    /// (#4028). A pipeline node may still select it: the node runs without
    /// it (an LLM node) or is refused at assembly (a Toolkit node), as for a
    /// toolkit the materializer leaves out.
    #[must_use]
    pub fn leaves_out(&self, alias: &str) -> bool {
        self.left_out
            .iter()
            .any(|reference| reference.toolkit_name() == alias)
    }
}

impl<'a> AdmittedToolSnapshot<'a> {
    #[must_use]
    pub fn len(&self) -> usize {
        self.references.len()
    }

    #[must_use]
    pub fn is_empty(&self) -> bool {
        self.references.is_empty()
    }

    pub fn iter(&self) -> impl ExactSizeIterator<Item = &FrozenToolReference<'a>> {
        self.references.iter()
    }

    /// The toolkits Main left out of the run (#4028): their credential was
    /// deleted or is not shared with the person running it. They are never
    /// built; the materializer names them on the run's notice.
    pub fn left_out(&self) -> impl ExactSizeIterator<Item = &FrozenToolReference<'a>> {
        self.left_out.iter()
    }

    /// Retain only the toolkits the run principal may use (ADR-0044
    /// Amendment 1, `own ∩ P` at the root): a toolkit row the principal may
    /// not use, or whose credential reference it may not use, never reaches
    /// credentials or family materialization. A nested application and a
    /// built-in toolkit with no row are not bounded here: delegation governs
    /// the first, and a built-in has no row to hold access on.
    #[must_use]
    pub fn retain_principal(mut self, principal: &crate::delegation::PrincipalBound) -> Self {
        self.references.retain(|reference| {
            reference.kind() == FrozenToolKind::Application
                || principal.admits_reference(reference.tool_id(), reference.settings())
        });
        self.left_out.retain(|reference| {
            principal.admits_reference(reference.tool_id(), reference.settings())
        });
        self
    }

    /// Retain only toolkit aliases selected by an admitted pipeline node.
    ///
    /// This is an authority reduction: unconnected toolkit credentials never
    /// reach family materialization merely because they exist on the frozen
    /// application version.
    #[must_use]
    pub fn retain_toolkit_names(mut self, aliases: &std::collections::BTreeSet<String>) -> Self {
        self.references
            .retain(|reference| aliases.contains(reference.toolkit_name()));
        self.left_out
            .retain(|reference| aliases.contains(reference.toolkit_name()));
        self
    }
}

/// One frozen configured, MCP, or nested-application reference.
pub enum FrozenToolReference<'a> {
    Configured(FrozenConfiguredToolReference<'a>),
    Mcp(FrozenConfiguredToolReference<'a>),
    Application(FrozenApplicationReference<'a>),
}

impl FrozenToolReference<'_> {
    #[must_use]
    pub const fn kind(&self) -> FrozenToolKind {
        match self {
            Self::Configured(_) => FrozenToolKind::Configured,
            Self::Mcp(_) => FrozenToolKind::Mcp,
            Self::Application(_) => FrozenToolKind::Application,
        }
    }

    #[must_use]
    pub const fn tool_id(&self) -> Option<ToolkitId> {
        match self {
            Self::Configured(reference) | Self::Mcp(reference) => reference.tool_id,
            Self::Application(reference) => reference.tool_id,
        }
    }

    /// Main owns automatic built-in identities; they have no toolkit row.
    #[must_use]
    pub(crate) fn is_internal_builder(&self) -> bool {
        self.tool_id().is_none() && internal_builder_name(self.tool_type()).is_some()
    }

    #[must_use]
    pub const fn tool_type(&self) -> &str {
        match self {
            Self::Configured(reference) | Self::Mcp(reference) => reference.tool_type,
            Self::Application(_) => "application",
        }
    }

    #[must_use]
    pub const fn toolkit_name(&self) -> &str {
        match self {
            Self::Configured(reference) | Self::Mcp(reference) => reference.toolkit_name,
            Self::Application(reference) => reference.toolkit_name,
        }
    }

    #[must_use]
    pub const fn settings(&self) -> Option<&Map<String, Value>> {
        match self {
            Self::Configured(reference) | Self::Mcp(reference) => Some(reference.settings),
            Self::Application(_) => None,
        }
    }

    /// The index catalog elitea-main froze into a configured toolkit under
    /// the Rust indexing runtime (`indexes`, ADR-0030 I1), unparsed. Absent
    /// on the Python indexing path, and for every other reference kind.
    #[must_use]
    pub const fn indexes(&self) -> Option<&Value> {
        match self {
            Self::Configured(reference) => reference.indexes,
            Self::Mcp(_) | Self::Application(_) => None,
        }
    }

    #[must_use]
    pub const fn application_identity(&self) -> Option<(ApplicationId, ApplicationVersionId)> {
        match self {
            Self::Application(reference) => {
                Some((reference.application_id, reference.application_version_id))
            }
            Self::Configured(_) | Self::Mcp(_) => None,
        }
    }

    #[must_use]
    pub const fn application_description(&self) -> Option<&str> {
        match self {
            Self::Application(reference) => reference.description,
            Self::Configured(_) | Self::Mcp(_) => None,
        }
    }

    #[must_use]
    pub const fn application_agent_type(&self) -> Option<&str> {
        match self {
            Self::Application(reference) => Some(reference.agent_type),
            Self::Configured(_) | Self::Mcp(_) => None,
        }
    }

    #[must_use]
    pub const fn application_project_id(&self) -> Option<ProjectId> {
        match self {
            Self::Application(reference) => reference.project_id,
            Self::Configured(_) | Self::Mcp(_) => None,
        }
    }
}

pub struct FrozenConfiguredToolReference<'a> {
    tool_id: Option<ToolkitId>,
    tool_type: &'a str,
    toolkit_name: &'a str,
    settings: &'a Map<String, Value>,
    /// The frozen `indexes` value, when Main wrote one.
    indexes: Option<&'a Value>,
}

pub struct FrozenApplicationReference<'a> {
    tool_id: Option<ToolkitId>,
    toolkit_name: &'a str,
    description: Option<&'a str>,
    agent_type: &'a str,
    application_id: ApplicationId,
    application_version_id: ApplicationVersionId,
    project_id: Option<ProjectId>,
}

fn authoritative_tools(
    request: &AgentExecutionRequest,
) -> Result<&[Value], FrozenToolSnapshotError> {
    match request.kind {
        AgentExecutionKind::Application => {
            if !request.payload.tools.is_empty() {
                return Err(invalid_input());
            }
            request
                .payload
                .application
                .get("version_details")
                .and_then(Value::as_object)
                .and_then(|version| version.get("tools"))
                .and_then(Value::as_array)
                .map(Vec::as_slice)
                .ok_or_else(invalid_input)
        }
        AgentExecutionKind::Adhoc => {
            let nested_tools = request
                .payload
                .application
                .get("version_details")
                .and_then(Value::as_object)
                .and_then(|version| version.get("tools"))
                .and_then(Value::as_array);
            if nested_tools.is_some_and(|tools| !tools.is_empty()) {
                return Err(invalid_input());
            }
            Ok(&request.payload.tools)
        }
    }
}

/// The frozen-entry key Main writes on a toolkit it left out (#4028); keep it
/// aligned with elitea-main's `agentexecution.FrozenToolkitUnavailableReasonKey`.
const UNAVAILABLE_REASON_KEY: &str = "unavailable_reason";

/// Main's reason for a toolkit whose credential was deleted or is not shared
/// with the person running the turn (#4028): the registered fault code
/// `toolkit.credential_unavailable` (libs/go/faults/registry/main.json), which
/// the left-out toolkit also reports as its `reason_code`.
pub(crate) const CREDENTIAL_UNAVAILABLE_CODE: &str = "toolkit.credential_unavailable";

/// Why Main left a frozen toolkit out of the run.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum FrozenLeftOutReason {
    /// The toolkit's credential was deleted or is not shared with the
    /// person running the turn.
    CredentialUnavailable,
}

/// The reason Main marked a frozen entry with, if any. An unknown reason
/// fails closed: Main and the worker ship together.
fn left_out_reason(value: &Value) -> Result<Option<FrozenLeftOutReason>, FrozenToolSnapshotError> {
    match value
        .as_object()
        .and_then(|tool| tool.get(UNAVAILABLE_REASON_KEY))
    {
        None | Some(Value::Null) => Ok(None),
        Some(Value::String(reason)) if reason == CREDENTIAL_UNAVAILABLE_CODE => {
            Ok(Some(FrozenLeftOutReason::CredentialUnavailable))
        }
        Some(_) => Err(invalid_input()),
    }
}

fn parse_reference(value: &Value) -> Result<FrozenToolReference<'_>, FrozenToolSnapshotError> {
    let tool = value.as_object().ok_or_else(invalid_input)?;
    let tool_type = required_identifier(tool, "type")?;
    if tool_type == "application" {
        return parse_application_reference(tool).map(FrozenToolReference::Application);
    }

    let toolkit_name = required_identifier(tool, "toolkit_name")?;
    let settings = tool
        .get("settings")
        .and_then(Value::as_object)
        .ok_or_else(invalid_input)?;
    let tool_id = match tool.get("id") {
        None | Some(Value::Null) => {
            validate_internal_builder(tool, tool_type, toolkit_name, settings)?;
            None
        }
        value => Some(guid(value, ToolkitId::is_valid).ok_or_else(invalid_input)?),
    };
    validate_optional_tool_names(settings, "selected_tools")?;
    validate_optional_tool_names(settings, "excluded_tools")?;
    let indexes = match tool.get(super::families::index_tools::INDEXES_KEY) {
        None | Some(Value::Null) => None,
        Some(value @ Value::Array(_)) => Some(value),
        Some(_) => return Err(invalid_input()),
    };
    let reference = FrozenConfiguredToolReference {
        tool_id,
        tool_type,
        toolkit_name,
        settings,
        indexes,
    };
    if is_mcp_type(tool_type) {
        Ok(FrozenToolReference::Mcp(reference))
    } else {
        Ok(FrozenToolReference::Configured(reference))
    }
}

fn validate_internal_builder(
    tool: &Map<String, Value>,
    tool_type: &str,
    toolkit_name: &str,
    settings: &Map<String, Value>,
) -> Result<(), FrozenToolSnapshotError> {
    let name = internal_builder_name(tool_type).ok_or_else(invalid_input)?;
    let metadata = tool
        .get("meta")
        .and_then(Value::as_object)
        .ok_or_else(invalid_input)?;
    if toolkit_name != name
        || tool.get("name").and_then(Value::as_str) != Some(name)
        || metadata.get("mcp") != Some(&Value::Bool(true))
        || metadata.get("internal_builder") != Some(&Value::Bool(true))
        || settings.get("server_name").and_then(Value::as_str) != Some(tool_type)
    {
        return Err(invalid_input());
    }
    Ok(())
}

// Keep these identities aligned with Main's mcpregistry/internal_builders.go.
fn internal_builder_name(tool_type: &str) -> Option<&'static str> {
    match tool_type {
        "mcp_elitea_internal_applications" => Some("Elitea Applications"),
        "mcp_elitea_internal_chat" => Some("Elitea Chat"),
        "mcp_elitea_internal_toolkits" => Some("Elitea Toolkits"),
        "mcp_elitea_internal_configurations" => Some("Elitea Configurations"),
        "mcp_elitea_internal_secrets" => Some("Elitea Secrets"),
        "mcp_elitea_internal_discovery" => Some("Elitea Discovery"),
        "mcp_elitea_internal_notifications" => Some("Elitea Notifications"),
        "mcp_elitea_internal_skills" => Some("Elitea Skills"),
        "mcp_elitea_internal_project_context" => Some("Elitea Project Context"),
        "mcp_elitea_internal_builder" => Some("Elitea Builder"),
        _ => None,
    }
}

fn parse_application_reference(
    tool: &Map<String, Value>,
) -> Result<FrozenApplicationReference<'_>, FrozenToolSnapshotError> {
    match tool.get("id") {
        Some(Value::Null) => parse_adhoc_application_reference(tool),
        Some(value) => parse_stored_application_reference(tool, value),
        None => Err(invalid_input()),
    }
}

/// The optional third settings key of a saved child link: the project that
/// owns the linked agent.
const STORED_PROJECT_KEY: &str = "application_project_id";

fn parse_stored_application_reference<'a>(
    tool: &'a Map<String, Value>,
    id: &Value,
) -> Result<FrozenApplicationReference<'a>, FrozenToolSnapshotError> {
    let tool_id = guid(Some(id), ToolkitId::is_valid).ok_or_else(invalid_input)?;
    let name = required_identifier(tool, "name")?;
    let toolkit_name = required_identifier(tool, "toolkit_name")?;
    let description = tool.get("description").and_then(Value::as_str);
    let agent_type = required_identifier(tool, "agent_type")?;
    if name != toolkit_name
        || !optional_identifier(tool.get("description"))
        || guid(tool.get("author_id"), UserId::is_valid).is_none()
        || required_identifier(tool, "created_at").is_err()
        || !tool.get("meta").is_some_and(Value::is_object)
        || !empty_array(tool.get("variables"))
        || tool.get("is_pinned") != Some(&Value::Bool(false))
        || !null_or_absent(tool, "author")
        || !null_or_absent(tool, "online")
        || !null_or_absent(tool, "icon_meta")
        || !null_or_absent(tool, "indexes_count")
    {
        return Err(invalid_input());
    }
    // The two ids, and optionally `application_project_id`, the project that
    // owns the linked agent (#4690). Main leaves the key out when it names the
    // project of the run, which is also what a missing key means; it is sent
    // only for another project.
    let settings = tool
        .get("settings")
        .and_then(Value::as_object)
        .ok_or_else(invalid_input)?;
    let linked_project = settings.get(STORED_PROJECT_KEY);
    if settings.len() != 2 + usize::from(linked_project.is_some()) {
        return Err(invalid_input());
    }
    let project_id = linked_project
        .map(|value| guid(Some(value), ProjectId::is_valid).ok_or_else(invalid_input))
        .transpose()?;
    let application_id =
        guid(settings.get("application_id"), ApplicationId::is_valid).ok_or_else(invalid_input)?;
    let application_version_id = guid(
        settings.get("application_version_id"),
        ApplicationVersionId::is_valid,
    )
    .ok_or_else(invalid_input)?;
    Ok(FrozenApplicationReference {
        tool_id: Some(tool_id),
        toolkit_name,
        description,
        agent_type,
        application_id,
        application_version_id,
        project_id,
    })
}

fn parse_adhoc_application_reference(
    tool: &Map<String, Value>,
) -> Result<FrozenApplicationReference<'_>, FrozenToolSnapshotError> {
    let name = required_identifier(tool, "name")?;
    let toolkit_name = required_identifier(tool, "toolkit_name")?;
    let description = tool.get("description").and_then(Value::as_str);
    let agent_type = required_identifier(tool, "agent_type")?;
    let settings = tool
        .get("settings")
        .and_then(Value::as_object)
        .filter(|settings| settings.len() == 4)
        .ok_or_else(invalid_input)?;
    if tool.len() != 11
        || name != toolkit_name
        || !tool.get("description").is_some_and(|value| {
            value
                .as_str()
                .is_some_and(|text| valid_identifier(text, true))
        })
        || guid(tool.get("author_id"), UserId::is_valid).is_none()
        || required_identifier(tool, "created_at").is_err()
        || !empty_array(settings.get("variables"))
        || !empty_array(settings.get("selected_tools"))
    {
        return Err(invalid_input());
    }
    // Required and validated, but not carried: nothing reads it.
    guid(tool.get("participant_id"), ParticipantId::is_valid).ok_or_else(invalid_input)?;
    let project_id = guid(tool.get("project_id"), ProjectId::is_valid).ok_or_else(invalid_input)?;
    let application_id =
        guid(settings.get("application_id"), ApplicationId::is_valid).ok_or_else(invalid_input)?;
    let application_version_id = guid(
        settings.get("application_version_id"),
        ApplicationVersionId::is_valid,
    )
    .ok_or_else(invalid_input)?;
    Ok(FrozenApplicationReference {
        tool_id: None,
        toolkit_name,
        description,
        agent_type,
        application_id,
        application_version_id,
        project_id: Some(project_id),
    })
}

fn validate_optional_tool_names(
    settings: &Map<String, Value>,
    key: &str,
) -> Result<(), FrozenToolSnapshotError> {
    let Some(value) = settings.get(key) else {
        return Ok(());
    };
    let names = value.as_array().ok_or_else(invalid_input)?;
    if names.len() > MAX_SELECTED_TOOLS {
        return Err(resource_exhausted());
    }
    for name in names {
        let name = name.as_str().ok_or_else(invalid_input)?;
        if name.len() > MAX_TOOL_IDENTIFIER_BYTES {
            return Err(resource_exhausted());
        }
        if !valid_identifier(name, false) {
            return Err(invalid_input());
        }
    }
    Ok(())
}

fn required_identifier<'a>(
    object: &'a Map<String, Value>,
    key: &str,
) -> Result<&'a str, FrozenToolSnapshotError> {
    object
        .get(key)
        .and_then(Value::as_str)
        .filter(|value| valid_identifier(value, false))
        .ok_or_else(invalid_input)
}

fn optional_identifier(value: Option<&Value>) -> bool {
    match value {
        None | Some(Value::Null) => true,
        Some(Value::String(value)) => valid_identifier(value, true),
        Some(_) => false,
    }
}

fn valid_identifier(value: &str, allow_empty: bool) -> bool {
    (allow_empty || !value.is_empty())
        && value.len() <= MAX_TOOL_IDENTIFIER_BYTES
        && !value.bytes().any(|byte| matches!(byte, 0 | b'\r' | b'\n'))
}

/// An id of a frozen entry: a JSON string in the canonical GUID form that is
/// not the nil GUID. A number, other text or the nil GUID is no id.
fn guid<T: FromStr + Copy>(value: Option<&Value>, is_valid: fn(T) -> bool) -> Option<T> {
    value?
        .as_str()?
        .parse::<T>()
        .ok()
        .filter(|id| is_valid(*id))
}

fn empty_array(value: Option<&Value>) -> bool {
    value.and_then(Value::as_array).is_some_and(Vec::is_empty)
}

fn null_or_absent(object: &Map<String, Value>, key: &str) -> bool {
    object.get(key).is_none_or(Value::is_null)
}

fn is_mcp_type(tool_type: &str) -> bool {
    matches!(tool_type, "mcp" | "mcp_config") || tool_type.starts_with("mcp_")
}

const fn invalid_input() -> FrozenToolSnapshotError {
    FrozenToolSnapshotError {
        code: FrozenToolSnapshotErrorCode::InvalidInput,
        message: "the frozen agent tool snapshot is malformed",
    }
}

const fn resource_exhausted() -> FrozenToolSnapshotError {
    FrozenToolSnapshotError {
        code: FrozenToolSnapshotErrorCode::ResourceExhausted,
        message: "the frozen agent tool snapshot exceeds its approved limit",
    }
}

#[cfg(test)]
mod builder_name_tests {
    use super::internal_builder_name;

    #[test]
    fn recognizes_unified_elitea_builder_type() {
        assert_eq!(
            internal_builder_name("mcp_elitea_internal_builder"),
            Some("Elitea Builder")
        );
    }
}
