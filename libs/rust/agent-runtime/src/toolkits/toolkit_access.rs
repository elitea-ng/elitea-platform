//! The Access setting of a toolkit: read only, or read and write.
//!
//! A toolkit type that has the setting is listed in the shared contract
//! `libs/proto/contracts/toolkit-access-v1.json` with the tools that read and
//! the tools that change something. A toolkit of such a type is read only
//! unless its settings say `read_write`: an unknown value is read only, never
//! more. What a toolkit without a value may do is the contract's `absent`:
//! read only, but for `SharePoint`, whose toolkits were saved before the
//! setting existed and keep their change tools.
//!
//! The setting holds in the worker and not only in the form, because a sign-in
//! token carries every permission the person ever consented to, also the ones
//! this toolkit must not use. It holds in two places:
//!
//! 1. [`AccessScope::narrow`] removes the withheld tools from the selection
//!    before the family builds, so they are never offered, and
//! 2. [`AccessScope::guard`] wraps the built toolset, so a withheld tool that
//!    a family still built is not listed and is refused when it is called.
//!
//! The contract also lists the tools that always ask a person first
//! ([`always_asks`]): they send to other people, or delete. The approval
//! policy asks for their categories only from the high tier, and a plain model
//! chat is below it, so `ToolAdmissionPolicy` asks for them at every tier.
//!
//! A new toolkit type adds one entry to the contract and its name to
//! [`ACCESS_TYPES`]. The name is what makes a lost entry loud: a named type the
//! contract does not list is refused, never built without a limit. Main
//! reads the same contract in
//! `services/elitea-main/internal/domain/toolkitaccess`.

use std::collections::{HashMap, HashSet};
use std::sync::{Arc, LazyLock};

use adk_core::{AdkError, ErrorCategory, LlmRequest, ReadonlyContext, Tool, ToolContext, Toolset};
use async_trait::async_trait;
use serde_json::{Map, Value};

use super::mcp_error::{McpErrorRedaction, family_visible_error_coded};
use crate::tool_category::canonical_key;

const CONTRACT: &str = include_str!("../../../../proto/contracts/toolkit-access-v1.json");
const CONTRACT_NAME: &str = "elitea.toolkit-access.v1";

/// The toolkit types that must have the setting. Main's `toolkitaccess` test
/// reads this list.
const ACCESS_TYPES: &[&str] = &[
    "onedrive",
    "outlook",
    "outlook_calendar",
    "sharepoint",
    "teams",
];

/// The settings key that holds the choice.
const ACCESS_SETTING: &str = "access";
const READ_ONLY: &str = "read_only";
const READ_WRITE: &str = "read_write";
const SELECTED_TOOLS: &str = "selected_tools";

/// The call is of a tool the toolkit's access withholds.
const ACCESS_REFUSED: &str = "toolkit.access_read_only";

/// The notice's sentence for a selected tool that read only access withholds.
pub(crate) const REASON_READ_ONLY: &str = "the toolkit's Access is Read only and this tool changes something, so it was left out; set Access to Read and write in the toolkit to use it";

/// What a toolkit may do with the account it is signed in to.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
enum Access {
    ReadOnly,
    ReadWrite,
}

impl Access {
    /// The access of a toolkit; `absent` is what no value means for its type.
    fn from_settings(settings: &Map<String, Value>, absent: Self) -> Self {
        match settings.get(ACCESS_SETTING) {
            None | Some(Value::Null) => absent,
            Some(value) => value
                .as_str()
                .and_then(Self::named)
                .unwrap_or(Self::ReadOnly),
        }
    }

    fn named(name: &str) -> Option<Self> {
        match name {
            READ_ONLY => Some(Self::ReadOnly),
            READ_WRITE => Some(Self::ReadWrite),
            _ => None,
        }
    }
}

/// The tools of one toolkit type, as the contract lists them.
#[derive(Debug)]
struct AccessRules {
    /// The access of a toolkit whose settings do not say.
    absent: Access,
    read: Vec<String>,
    change: Vec<String>,
    /// Canonical keys, as the sensitive tool rules compare names.
    always_ask: HashSet<Box<str>>,
}

static RULES: LazyLock<HashMap<String, AccessRules>> =
    LazyLock::new(|| parse_contract(CONTRACT).unwrap_or_default());

/// Read one contract; `None` for a malformed one. A test holds the compiled-in
/// contract well formed. A tool is listed once, and only a change tool can be
/// one that always asks.
fn parse_contract(raw: &str) -> Option<HashMap<String, AccessRules>> {
    let contract: Value = serde_json::from_str(raw).ok()?;
    if contract.get("contract").and_then(Value::as_str) != Some(CONTRACT_NAME) {
        return None;
    }
    let mut parsed = HashMap::new();
    for (toolkit_type, entry) in contract.get("toolkits")?.as_object()? {
        let names = |key: &str| -> Option<Vec<String>> {
            entry
                .get(key)?
                .as_array()?
                .iter()
                .map(|name| name.as_str().map(str::to_owned))
                .collect()
        };
        let (read, change, asks) = (names("read")?, names("change")?, names("always_ask")?);
        let absent = entry
            .get("absent")
            .and_then(Value::as_str)
            .and_then(Access::named)?;
        let mut listed = HashSet::new();
        if !read.iter().chain(&change).all(|name| listed.insert(name))
            || !asks.iter().all(|name| change.contains(name))
        {
            return None;
        }
        let always_ask = asks
            .iter()
            .map(|name| canonical_key(name).map(Into::into))
            .collect::<Option<_>>()?;
        parsed.insert(
            toolkit_type.clone(),
            AccessRules {
                absent,
                read,
                change,
                always_ask,
            },
        );
    }
    Some(parsed)
}

/// The canonical keys of the tools of a toolkit type that always ask a person
/// first, or `None` for a type without the setting.
pub(crate) fn always_asks(tool_type: &str) -> Option<&'static HashSet<Box<str>>> {
    RULES.get(tool_type.trim()).map(|rules| &rules.always_ask)
}

/// No tool of the selection is left: every selected tool changes something and
/// the toolkit is read only.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) struct NothingAllowed;

/// The contract has no entry for a type that must have the setting.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) struct RulesMissing;

/// The access one toolkit was saved with, against the tools of its type.
#[derive(Clone, Copy)]
pub(crate) struct AccessScope {
    access: Access,
    rules: &'static AccessRules,
}

impl AccessScope {
    /// The scope of a toolkit, or `None` for a type without the setting.
    pub(crate) fn of(
        tool_type: &str,
        settings: &Map<String, Value>,
    ) -> Result<Option<Self>, RulesMissing> {
        Self::within(&RULES, tool_type, settings)
    }

    fn within(
        rules: &'static HashMap<String, AccessRules>,
        tool_type: &str,
        settings: &Map<String, Value>,
    ) -> Result<Option<Self>, RulesMissing> {
        match rules.get(tool_type) {
            Some(rules) => Ok(Some(Self {
                access: Access::from_settings(settings, rules.absent),
                rules,
            })),
            None if ACCESS_TYPES.contains(&tool_type) => Err(RulesMissing),
            None => Ok(None),
        }
    }

    /// Whether the toolkit may offer and run the tool. A tool the contract
    /// does not list is refused: it is not known to be a read.
    fn allows(self, tool_name: &str) -> bool {
        let listed = |tools: &[String]| tools.iter().any(|tool| tool == tool_name);
        listed(&self.rules.read) || (self.access == Access::ReadWrite && listed(&self.rules.change))
    }

    /// A tool of the type that the toolkit would have with read and write.
    pub(crate) fn withholds(self, tool_name: &str) -> bool {
        self.access == Access::ReadOnly && self.rules.change.iter().any(|tool| tool == tool_name)
    }

    /// The settings the family builds from: the selection without the withheld
    /// tools. No selection means every tool, so it becomes the list of the
    /// tools the access allows; for a type that is older than the setting it
    /// stays as it was saved, because the setting must not add a tool. A
    /// selection that is not a list of names stays as it is, for the family
    /// to refuse.
    pub(crate) fn narrow(
        self,
        settings: &Map<String, Value>,
    ) -> Result<Map<String, Value>, NothingAllowed> {
        let selected = match settings.get(SELECTED_TOOLS) {
            None | Some(Value::Null) => &[],
            Some(Value::Array(selected)) => selected.as_slice(),
            Some(_) => return Ok(settings.clone()),
        };
        if selected.is_empty() && self.rules.absent == Access::ReadWrite {
            return Ok(settings.clone());
        }
        let kept: Vec<Value> = if selected.is_empty() {
            self.rules
                .read
                .iter()
                .chain(&self.rules.change)
                .filter(|tool| self.allows(tool))
                .map(|tool| Value::String(tool.clone()))
                .collect()
        } else {
            selected
                .iter()
                .filter(|tool| {
                    !tool
                        .as_str()
                        .is_some_and(|tool| self.withholds(tool.trim()))
                })
                .cloned()
                .collect()
        };
        if kept.is_empty() {
            return Err(NothingAllowed);
        }
        let mut narrowed = settings.clone();
        narrowed.insert(SELECTED_TOOLS.to_owned(), Value::Array(kept));
        Ok(narrowed)
    }

    /// The built toolset, which lists and runs only what the access allows.
    pub(crate) fn guard(self, toolset: Arc<dyn Toolset>) -> Arc<dyn Toolset> {
        Arc::new(GuardedToolset {
            inner: toolset,
            scope: self,
        })
    }
}

fn refused(tool_name: &str) -> AdkError {
    family_visible_error_coded(
        ErrorCategory::Forbidden,
        ACCESS_REFUSED,
        &format!(
            "{tool_name} is not available: this toolkit's Access is Read only. To use it, set Access to Read and write in the toolkit."
        ),
        &McpErrorRedaction::default(),
    )
}

struct GuardedToolset {
    inner: Arc<dyn Toolset>,
    scope: AccessScope,
}

#[async_trait]
impl Toolset for GuardedToolset {
    fn name(&self) -> &str {
        self.inner.name()
    }

    async fn tools(&self, ctx: Arc<dyn ReadonlyContext>) -> adk_core::Result<Vec<Arc<dyn Tool>>> {
        Ok(self
            .inner
            .tools(ctx)
            .await?
            .into_iter()
            .filter(|tool| self.scope.allows(tool.name()))
            .map(|inner| {
                Arc::new(GuardedTool {
                    inner,
                    scope: self.scope,
                }) as Arc<dyn Tool>
            })
            .collect())
    }

    async fn process_llm_request(
        &self,
        ctx: Arc<dyn ReadonlyContext>,
        request: &mut LlmRequest,
    ) -> adk_core::Result<()> {
        self.inner.process_llm_request(ctx, request).await
    }
}

/// Forwards every method of `adk_core` 2.3 `Tool`, as `target_scope` does, and
/// judges the call again before it runs.
struct GuardedTool {
    inner: Arc<dyn Tool>,
    scope: AccessScope,
}

#[async_trait]
impl Tool for GuardedTool {
    fn name(&self) -> &str {
        self.inner.name()
    }

    fn description(&self) -> &str {
        self.inner.description()
    }

    fn declaration(&self) -> Value {
        self.inner.declaration()
    }

    fn enhanced_description(&self) -> String {
        self.inner.enhanced_description()
    }

    fn is_long_running(&self) -> bool {
        self.inner.is_long_running()
    }

    fn is_builtin(&self) -> bool {
        self.inner.is_builtin()
    }

    fn parameters_schema(&self) -> Option<Value> {
        self.inner.parameters_schema()
    }

    fn response_schema(&self) -> Option<Value> {
        self.inner.response_schema()
    }

    fn required_scopes(&self) -> &[&str] {
        self.inner.required_scopes()
    }

    fn is_read_only(&self) -> bool {
        self.inner.is_read_only()
    }

    fn is_concurrency_safe(&self) -> bool {
        self.inner.is_concurrency_safe()
    }

    fn is_agent_delegation(&self) -> bool {
        self.inner.is_agent_delegation()
    }

    async fn execute(
        &self,
        context: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_core::Result<Value> {
        if !self.scope.allows(self.inner.name()) {
            return Err(refused(self.inner.name()));
        }
        self.inner.execute(context, arguments).await
    }
}

/// The `access` property of a type's settings schema, for the catalogue entry
/// its family writes (`rust_only_catalogue_document`). The form reads the
/// change tools and the permissions from it. `None` for a type that is not in
/// the contract.
#[cfg(test)]
pub(crate) fn settings_property(tool_type: &str) -> Option<Value> {
    let contract: Value = serde_json::from_str(CONTRACT).ok()?;
    let entry = contract.get("toolkits")?.get(tool_type)?;
    Some(serde_json::json!({
        "title": "Access",
        "type": "string",
        "enum": [READ_ONLY, READ_WRITE],
        "default": READ_ONLY,
        "ui_component": "toolkit_access",
        "absent": entry.get("absent")?,
        "change_tools": entry.get("change")?,
        "permissions": entry.get("permissions")?,
    }))
}

#[cfg(test)]
#[path = "toolkit_access_tests.rs"]
mod tests;
