//! Immutable runtime-policy projection into ADK's native tool confirmation.
//!
//! Main/runtime administration owns the toolkit-keyed policy dictionaries.
//! This module joins one immutable policy generation to the already
//! materialized toolsets, producing only the concrete ADK names that require
//! confirmation. Tool groups such as `read` and `write` are never authority.

#![allow(dead_code)] // Production activation waits for the durable resume ledger.

use std::collections::{BTreeMap, BTreeSet};
use std::sync::Arc;
use std::time::Duration;

use adk_rust::tool::SimpleToolContext;
use adk_rust::{ReadonlyContext, Toolset};
use serde_json::{Map, Value};

use super::runtime::{NativeAgentAssemblyError, NativeAgentAssemblyErrorCode};
use super::unattended::{GrantedApproval, UnattendedGrant};
use crate::toolkits::{
    AdmittedToolSnapshot, FrozenToolKind, SensitiveToolPolicy, ToolAdmissionPolicy, ToolBindingPlan,
};

const TOOL_ENUMERATION_TIMEOUT: Duration = Duration::from_secs(1);
const MAX_CONFIRMED_TOOLS: usize = 1_024;

/// Select one immutable guardrail generation for exactly one admitted run.
///
/// Commands produced before protocol field 38 retain the startup fallback.
/// An explicit object is authoritative even when empty, so a policy change can
/// take effect on the next run without mutating process-global state.
///
/// The generation is bound to the execution's public egress policy (#1490),
/// so every tool it admits and every client built under it uses that policy,
/// to the security signal sink bound to that ledger (ADR-0058 E3.14), and to
/// its content controls (ADR-0043): the disclosure marker, the
/// preamble and the run's untrusted reads.
pub(crate) fn policy_for_guardrails(
    guardrails: Option<&Map<String, Value>>,
    fallback: &Arc<ToolAdmissionPolicy>,
    egress: &Arc<elitea_agent_runtime::egress::RunEgress>,
    approval: &Arc<elitea_agent_runtime::approval_policy::ApprovalPolicy>,
    run_caps: &Arc<elitea_agent_runtime::run_caps::RunCapsMeter>,
    content: &Arc<elitea_agent_runtime::preamble::ContentControls>,
) -> Result<Arc<ToolAdmissionPolicy>, NativeAgentAssemblyError> {
    let Some(guardrails) = guardrails else {
        return Ok(Arc::new(
            fallback
                .as_ref()
                .clone()
                .with_egress(Arc::clone(egress))
                .with_signals(egress.signals())
                .with_approval_policy(Arc::clone(approval))
                .with_run_caps(Arc::clone(run_caps))
                .with_content_controls(Arc::clone(content)),
        ));
    };
    let runtime = Map::from_iter([(
        "toolkit_security".to_owned(),
        Value::Object(guardrails.clone()),
    )]);
    ToolAdmissionPolicy::from_runtime_config(&runtime)
        .map(|policy| {
            Arc::new(
                policy
                    .with_egress(Arc::clone(egress))
                    .with_signals(egress.signals())
                    .with_db_egress_permits(Arc::clone(fallback.db_egress_permits()))
                    .with_approval_policy(Arc::clone(approval))
                    .with_run_caps(Arc::clone(run_caps))
                    .with_content_controls(Arc::clone(content)),
            )
        })
        .map_err(|error| match error.code() {
            crate::toolkits::ToolAdmissionPolicyErrorCode::InvalidConfiguration => {
                invalid_configuration()
            }
            crate::toolkits::ToolAdmissionPolicyErrorCode::ResourceExhausted => {
                resource_exhausted()
            }
        })
}

/// Record the earlier untrusted reads of a continued turn (ADR-0043
/// decision 4): a resumed approval, an answered question or an output
/// continuation carries the turn's earlier tool results in its history, so
/// the "read untrusted, then act" rule treats the turn as having read
/// untrusted content from its first call.
pub(crate) fn seed_continued_turn(
    payload: &elitea_agent_runtime::request::AgentExecutionPayload,
    content: &elitea_agent_runtime::preamble::ContentControls,
) {
    if payload.should_continue
        || payload.hitl_resume
        || payload.hitl_action.is_some()
        || payload.hitl_value.is_some()
        || !payload.hitl_decisions.is_empty()
    {
        content.untrusted().record_read();
    }
}

/// Sensitive concrete tools attached to one direct `LlmAgent` invocation.
///
/// Keys are the exact model-visible ADK function names. Values contain only
/// bounded public policy presentation; raw call arguments and interrupt
/// authority do not exist until the model emits a call.
#[derive(Clone, Default)]
pub(crate) struct SensitiveToolCatalog {
    scoped_entries: BTreeMap<SensitiveToolIdentity, SensitiveToolEntry>,
    provider_entries: BTreeMap<Box<str>, SensitiveToolEntry>,
    /// Every other enumerated tool and whether it is read-only. A dispatched
    /// sibling that is read-only re-runs (no effect to repeat).
    other_tools: BTreeMap<SensitiveToolIdentity, bool>,
    /// Provider names of read-only `other_tools`, each naming exactly one tool.
    read_only_provider_names: BTreeSet<Box<str>>,
    /// Provider names of every `other_tools` entry, read-only or not.
    other_provider_names: BTreeSet<Box<str>>,
    /// The run's untrusted reads (ADR-0043 decision 4), when the catalog
    /// holds "read untrusted, then act" candidates.
    untrusted: Option<Arc<elitea_agent_runtime::untrusted::UntrustedReads>>,
    /// The run's unattended grant, kept so that tools added after it was
    /// applied (the cloud workspace's `git_push` and `open_pull_request`)
    /// are granted too.
    unattended_grant: Option<Arc<UnattendedGrant>>,
    /// The check of a webhook grant with Main (ADR-0069 decision 14.2a). A
    /// granted entry of a webhook grant lifts its pause only while this is
    /// set: a catalog without it keeps the pause, so a grant that nothing
    /// checks never lets a call through.
    live_checker: Option<Arc<dyn super::webhook_grant_gate::GrantUseChecker>>,
    /// The target resolver of each toolkit that has targets, by toolkit name:
    /// a card names where the call goes, also when the model sent no target
    /// (ADR-0044 amendment 2). A record for a person, never a permission.
    call_targets: Option<Arc<BTreeMap<Box<str>, elitea_agent_runtime::toolkits::CallTargets>>>,
    /// Untrusted skill packages whose scripts require HITL confirmation with
    /// publisher, script path, SHA-256, and input artifact details.
    untrusted_skill_scripts: Option<super::skills_runtime::UntrustedSkillScriptCatalog>,
    /// Test-only: how often the unqualified names were rebuilt (budget test).
    #[cfg(test)]
    rebuilds: usize,
}

/// The approval a grant gives one tool: the grant of a webhook is checked with
/// Main at each call, any other is applied by the worker.
fn granted_approval(
    grant: &UnattendedGrant,
    toolkit_name: &str,
    tool_name: &str,
) -> GrantedApproval {
    let grant_id = Arc::clone(grant.grant_id());
    if grant.is_webhook() {
        GrantedApproval::new_live(grant_id, toolkit_name, tool_name)
    } else {
        GrantedApproval::new(grant_id, toolkit_name, tool_name)
    }
}

#[derive(Clone, Eq, Ord, PartialEq, PartialOrd)]
struct SensitiveToolIdentity {
    toolkit_name: Box<str>,
    tool_name: Box<str>,
}

#[derive(Clone, Eq, PartialEq)]
struct SensitiveToolEntry {
    policy: SensitiveToolPolicy,
    read_only: bool,
    /// Confirmed only when an argument check asks (the cloud workspace's
    /// `run_command`, ADR-0034): not a name-wide confirmation, and an
    /// approved call replays, because its effect is confined to the
    /// workspace the continuation hydrates from the published commit.
    conditional: bool,
    /// The run's unattended grant names this tool (ADR-0045): a call does
    /// not pause, it runs after one approval event.
    granted: Option<GrantedApproval>,
}

impl SensitiveToolEntry {
    /// An administrator's sensitive-tool list names the tool. A webhook grant
    /// lifts only the pause of the approval policy (ADR-0069), never this one,
    /// also when the approval policy names the same tool.
    const fn names_platform_rule(&self) -> bool {
        matches!(
            self.policy.rule(),
            elitea_agent_runtime::approval_policy::ApprovalRule::Platform
        )
    }

    /// The grant lifts this entry's own pause: a grant a person gave always
    /// does, the grant of a webhook only when a check with Main is attached.
    fn grant_lifts_pause(&self, checker_attached: bool) -> bool {
        self.granted
            .as_ref()
            .is_some_and(|granted| !granted.is_live() || checker_attached)
    }

    /// The tool is in `external_send` or `payment`: the categories the grant
    /// admission withholds or gates behind a `hitl` node, by the agent's tier.
    fn is_withholdable_category(&self, tool_name: &str) -> bool {
        use elitea_agent_runtime::approval_policy::ApprovalRule;
        use elitea_agent_runtime::tool_category::{ToolCategory, declared_category};
        let category = match self.policy.rule() {
            ApprovalRule::Policy { category, .. }
            | ApprovalRule::UntrustedReadThenAct { category }
            | ApprovalRule::DiscoveryFloor { category } => Some(category),
            ApprovalRule::Platform | ApprovalRule::Builtin => {
                declared_category(self.policy.toolkit_type(), tool_name)
            }
        };
        matches!(
            category,
            Some(ToolCategory::ExternalSend | ToolCategory::Payment)
        )
    }
}

impl SensitiveToolEntry {
    /// A "read untrusted, then act" candidate (ADR-0043 decision 4): a
    /// conditional entry whose call has an effect outside the run, so an
    /// approved call that may have started is never run again.
    const fn is_untrusted_act(&self) -> bool {
        matches!(
            self.policy.rule(),
            elitea_agent_runtime::approval_policy::ApprovalRule::UntrustedReadThenAct { .. }
        )
    }
}

impl SensitiveToolEntry {
    /// A tool the discovery floor asks for on every call.
    const fn floored(policy: SensitiveToolPolicy) -> Self {
        Self {
            policy,
            read_only: false,
            conditional: false,
            granted: None,
        }
    }

    /// A cloud browser tool (ADR-0049): its effect is on a page outside the
    /// run, so an approved call that may have started is never run again (a
    /// second submit).
    fn is_browser(&self) -> bool {
        self.policy.toolkit_type() == elitea_agent_runtime::toolkits::BROWSER_TOOLKIT_TYPE
    }

    /// Main answers each call of the tool before the person is asked
    /// (ADR-0080), so the tool is not confirmed by its name.
    fn is_checked(&self) -> bool {
        self.policy.clearance().is_some()
    }
}

impl SensitiveToolCatalog {
    /// The provider names of the tools that a gate answers call by call: the
    /// "read untrusted, then act" candidates, and the tools under the
    /// discovery floor that Main answers for.
    pub(crate) fn gated_tool_names(&self) -> impl Iterator<Item = &str> {
        self.provider_entries
            .iter()
            .filter(|(_, entry)| entry.is_untrusted_act() || entry.is_checked())
            .map(|(name, _)| name.as_ref())
    }

    /// `next` composed with the check of the tools under the discovery floor
    /// (ADR-0080, [`super::discovery_clearance`]); `next` itself when no tool
    /// of the catalog has one. Around it only a gate that passes the id of the
    /// call and the last check on.
    pub(crate) fn discovery_gate(
        &self,
        next: Option<Arc<dyn adk_rust::agent::ToolCallConfirmation>>,
    ) -> Option<Arc<dyn adk_rust::agent::ToolCallConfirmation>> {
        super::discovery_clearance::DiscoveryClearanceGate::compose(
            self.provider_entries
                .iter()
                .map(|(name, entry)| (name.as_ref(), &entry.policy)),
            super::discovery_clearance::agent_card_digest,
            next,
        )
    }

    /// `next` composed with the "read untrusted, then act" gate of this
    /// catalog's candidates (ADR-0043 decision 4); `next` itself when the
    /// catalog has none.
    pub(crate) fn untrusted_act_gate(
        &self,
        next: Option<Arc<dyn adk_rust::agent::ToolCallConfirmation>>,
    ) -> Option<Arc<dyn adk_rust::agent::ToolCallConfirmation>> {
        match &self.untrusted {
            Some(reads) => super::untrusted_gate::UntrustedActGate::compose(
                self.provider_entries
                    .iter()
                    .filter(|(_, entry)| entry.is_untrusted_act())
                    .map(|(name, entry)| {
                        (
                            name.as_ref(),
                            super::untrusted_gate::ActCandidate::of(&entry.policy),
                        )
                    }),
                reads,
                next,
            ),
            None => next,
        }
    }

    #[must_use]
    pub(crate) fn is_empty(&self) -> bool {
        self.scoped_entries.is_empty()
    }

    /// Compare policy entries and grant identity without inspecting trait-object
    /// checkers or test-only counters.
    #[must_use]
    pub(crate) fn same_policy_entries(&self, other: &Self) -> bool {
        self.scoped_entries == other.scoped_entries
            && self.provider_entries == other.provider_entries
            && self.other_tools == other.other_tools
            && self.read_only_provider_names == other.read_only_provider_names
            && self.other_provider_names == other.other_provider_names
            && self.live_checker.is_some() == other.live_checker.is_some()
            && self.unattended_grant.as_ref().map(|g| g.grant_id())
                == other.unattended_grant.as_ref().map(|g| g.grant_id())
    }

    /// The names confirmed on every call (conditional entries, the entries of
    /// the run's unattended grant and the tools Main answers for excluded).
    pub(crate) fn tool_names(&self) -> impl Iterator<Item = &str> {
        self.confirmed_entries()
            .filter(|(_, entry)| !entry.is_checked())
            .map(|(name, _)| name.as_ref())
    }

    /// The names a call of which can need a person by its name alone,
    /// whoever answers first: what a run without a person does not offer.
    pub(crate) fn asking_tool_names(&self) -> impl Iterator<Item = &str> {
        self.confirmed_entries()
            .filter(|(_, entry)| !entry.policy.is_checked_read())
            .map(|(name, _)| name.as_ref())
    }

    fn confirmed_entries(&self) -> impl Iterator<Item = (&Box<str>, &SensitiveToolEntry)> {
        self.provider_entries.iter().filter(|(_, entry)| {
            !entry.conditional && !entry.grant_lifts_pause(self.live_checker.is_some())
        })
    }

    /// Attach the target resolvers of the run's toolkits, so that a card
    /// shows the target a call goes to.
    #[must_use]
    pub(crate) fn with_call_targets(
        mut self,
        targets: BTreeMap<Box<str>, elitea_agent_runtime::toolkits::CallTargets>,
    ) -> Self {
        self.call_targets = (!targets.is_empty()).then(|| Arc::new(targets));
        self
    }

    /// The target of one call as a card shows it, for example
    /// `github: acme/widgets`: the target the guard of the same toolkit
    /// resolves, the argument or else the default. `None` for a tool with no
    /// target and for a toolkit of a family with no targets.
    #[must_use]
    pub(crate) fn resolved_target(
        &self,
        policy: &SensitiveToolPolicy,
        arguments: &Value,
    ) -> Option<String> {
        resolved_target_text(
            self.call_targets.as_ref()?.get(policy.toolkit_name()),
            policy,
            arguments,
        )
    }

    /// Attach the check of a webhook grant with Main. Until it is attached a
    /// webhook grant lifts nothing (see `live_checker`).
    #[must_use]
    pub(crate) fn with_live_grant_checker(
        mut self,
        checker: Arc<dyn super::webhook_grant_gate::GrantUseChecker>,
    ) -> Self {
        self.live_checker = Some(checker);
        self
    }

    /// `next` composed with the check of the webhook grant's tools: each call
    /// of a granted tool asks Main (ADR-0069 decision 14.2a), and anything but
    /// a yes asks a person. The outermost gate: it needs the id of the call,
    /// which a gate that wraps it would not pass on. `next` itself when the
    /// catalog holds no webhook grant or no check is attached.
    pub(crate) fn webhook_grant_gate(
        &self,
        next: Option<Arc<dyn adk_rust::agent::ToolCallConfirmation>>,
    ) -> Option<Arc<dyn adk_rust::agent::ToolCallConfirmation>> {
        let Some(checker) = self.live_checker.as_ref() else {
            return next;
        };
        super::webhook_grant_gate::WebhookGrantGate::compose(
            self.provider_entries
                .iter()
                .filter(|(_, entry)| !entry.conditional)
                .filter_map(|(name, entry)| {
                    entry
                        .granted
                        .as_ref()
                        .filter(|granted| granted.is_live())
                        .map(|granted| (&**name, entry.policy.toolkit_type(), granted.clone()))
                }),
            checker,
            next,
        )
    }

    /// Mark each sensitive tool that the run's unattended grant names
    /// (ADR-0045 decision 2). A conditional entry ("read untrusted, then
    /// act", the workspace command) stays as it is: the grant does not apply
    /// to it. Call this before `bind_provider_names`, because the provider
    /// names copy the scoped entries.
    #[must_use]
    pub(crate) fn with_unattended_grant(self, grant: Option<&UnattendedGrant>) -> Self {
        self.apply_unattended_grant(grant, false)
    }

    /// `with_unattended_grant` for a nested agent. Main admitted the grant
    /// against the ROOT agent's toolkits: the withheld categories (default
    /// `payment`) and the tier rule that requires a `hitl` node for
    /// `external_send` and `payment` tools were checked for the root's tool
    /// of that name. A nested agent's tool of the same name is another
    /// toolkit, and the worker holds neither setting, so the nested agent
    /// does not take the grant for a tool in those two categories (fail
    /// closed): the call pauses for the person as before (ADR-0045
    /// decisions 1 and 2). Its other limits already hold: the run's tier,
    /// caps and delegation depth are the root's and are enforced run-wide.
    #[must_use]
    pub(crate) fn with_nested_unattended_grant(self, grant: Option<&UnattendedGrant>) -> Self {
        self.apply_unattended_grant(grant, true)
    }

    fn apply_unattended_grant(mut self, grant: Option<&UnattendedGrant>, nested: bool) -> Self {
        let Some(grant) = grant.filter(|grant| grant.has_sensitive_tools()) else {
            return self;
        };
        // The grant of a webhook is for the root agent only: a nested agent
        // has its own toolkits, which Main did not admit against the grant,
        // so its calls pause as before (fail closed).
        if nested && grant.is_webhook() {
            return self;
        }
        self.unattended_grant = Some(Arc::new(grant.clone()));
        for (identity, entry) in &mut self.scoped_entries {
            if nested && entry.is_withholdable_category(&identity.tool_name) {
                continue;
            }
            if grant.is_webhook() && entry.names_platform_rule() {
                continue;
            }
            // Under the floor only a person answers (ADR-0080), whichever
            // rule names the tool.
            if entry.policy.under_discovery_floor() {
                continue;
            }
            if !entry.conditional && grant.names_tool(&identity.toolkit_name, &identity.tool_name) {
                entry.granted = Some(granted_approval(
                    grant,
                    &identity.toolkit_name,
                    &identity.tool_name,
                ));
            }
        }
        self.rebuild_unqualified_provider_entries();
        self
    }

    /// The grant approval of one model-visible tool name, if the run's
    /// unattended grant names that tool.
    #[must_use]
    /// A webhook grant is not answered here: its calls are checked with Main
    /// when they are made, and Main writes the record (`webhook_grant_gate`).
    pub(crate) fn granted_for(&self, tool_name: &str) -> Option<&GrantedApproval> {
        self.provider_entries
            .get(tool_name)
            .and_then(|entry| entry.granted.as_ref())
            .filter(|granted| !granted.is_live())
    }

    /// Every name the catalog may confirm, conditional entries included: what
    /// a sub-agent, which has no way to ask, is never offered (#1226). A
    /// declared read is not one of them: it asks only when Main says so, and a
    /// sub-agent's own catalog has the same check.
    pub(crate) fn every_tool_name(&self) -> impl Iterator<Item = &str> {
        self.provider_entries
            .iter()
            .filter(|(_, entry)| !entry.policy.is_checked_read())
            .map(|(name, _)| name.as_ref())
    }

    /// Whether an approved call of this tool that an earlier continuation
    /// dispatched without a recorded outcome may run again: a read-only tool
    /// has no effect to repeat, and the workspace command's own run ledger
    /// (ADR-0034 decision 9) serves its earlier result instead of re-running.
    /// Every other tool is refused as "may have started".
    #[must_use]
    pub(crate) fn reruns_after_dispatch(&self, tool_name: &str) -> Option<bool> {
        self.provider_entries
            .get(tool_name)
            .map(|entry| {
                entry.read_only
                    || (entry.conditional && !entry.is_untrusted_act() && !entry.is_browser())
            })
            .or_else(|| {
                self.read_only_provider_names
                    .contains(tool_name)
                    .then_some(true)
            })
    }

    /// Add the discovery floor's question for the platform tools of a run
    /// under the floor (ADR-0080): every tool of `bindings` (toolset, tool,
    /// provider name) that no toolkit and no MCP server enumerated, unless it
    /// only reads or coordinates. `applications` is the toolset of the
    /// nested agents and pipelines: a call of one runs under the floor
    /// itself. Nothing changes without the floor. Call this before
    /// `bind_provider_names`.
    pub(crate) fn with_discovery_floor<'a>(
        mut self,
        policy: &ToolAdmissionPolicy,
        bindings: impl IntoIterator<Item = (&'a str, &'a str, &'a str)>,
        applications: Option<&str>,
    ) -> Self {
        for (toolset, tool, _) in bindings {
            if applications == Some(toolset) {
                continue;
            }
            let identity = SensitiveToolIdentity {
                toolkit_name: toolset.into(),
                tool_name: tool.into(),
            };
            if self.scoped_entries.contains_key(&identity)
                || self.other_tools.contains_key(&identity)
            {
                continue;
            }
            if let Some(policy) = policy.floor_platform_tool(toolset, tool) {
                self.scoped_entries
                    .insert(identity, SensitiveToolEntry::floored(policy));
            }
        }
        self
    }

    /// The catalog of the sub-agents `spawn_agent` starts in a run whose
    /// started runs are under the floor: this run's catalog, and the floor's
    /// question for every other tool of `tools` (toolset, provider name).
    /// `started` is the catalog of the same toolkits and MCP servers under
    /// the floor, bound to the same provider names. A tool neither catalog
    /// knows is judged as a platform tool.
    ///
    /// The whole catalog is under the floor: it drops the grant of this run
    /// and every approval the grant gave, so only a person answers.
    pub(crate) fn for_started_subagents<'a>(
        mut self,
        started: &Self,
        policy: &ToolAdmissionPolicy,
        tools: impl IntoIterator<Item = (&'a str, &'a str)>,
    ) -> Self {
        for (toolset, tool) in tools {
            // The question of the floor comes first: it has the check that
            // belongs to it.
            let entry = if let Some(entry) = started.provider_entries.get(tool) {
                entry.clone()
            } else if started.other_provider_names.contains(tool)
                || self
                    .provider_entries
                    .get(tool)
                    .is_some_and(|entry| !entry.conditional && entry.granted.is_none())
            {
                continue;
            } else if let Some(policy) = policy.floor_platform_tool(toolset, tool) {
                SensitiveToolEntry::floored(policy)
            } else {
                continue;
            };
            self.read_only_provider_names.remove(tool);
            self.other_provider_names.remove(tool);
            self.scoped_entries.insert(
                SensitiveToolIdentity {
                    toolkit_name: entry.policy.toolkit_name().into(),
                    tool_name: tool.into(),
                },
                entry.clone(),
            );
            self.provider_entries.insert(tool.into(), entry);
        }
        self.unattended_grant = None;
        self.live_checker = None;
        for entry in self
            .scoped_entries
            .values_mut()
            .chain(self.provider_entries.values_mut())
        {
            entry.granted = None;
            entry.policy = entry.policy.clone().with_discovery_floor();
        }
        self
    }

    /// Add the cloud workspace's conditional `run_command` (ADR-0034).
    ///
    /// # Errors
    ///
    /// The catalog already holds a `local.run_command` entry.
    /// The catalog's provider names are kept as they are: it is added after
    /// `bind_provider_names`, and rebuilding the unqualified names here would
    /// drop every renamed tool's binding. A provider name already taken by
    /// another tool is ambiguous and refused.
    pub(crate) fn with_workspace_command(mut self) -> Result<Self, NativeAgentAssemblyError> {
        const TOOLKIT: &str = "local";
        const TOOL: &str = "run_command";
        let entry = SensitiveToolEntry {
            policy: SensitiveToolPolicy::workspace_command(),
            read_only: false,
            conditional: true,
            granted: None,
        };
        let identity = SensitiveToolIdentity {
            toolkit_name: TOOLKIT.into(),
            tool_name: TOOL.into(),
        };
        if self.scoped_entries.contains_key(&identity)
            || self.provider_entries.contains_key(TOOL)
            || self.other_provider_names.contains(TOOL)
        {
            return Err(invalid_configuration());
        }
        self.scoped_entries.insert(identity, entry.clone());
        self.provider_entries.insert(TOOL.into(), entry);
        Ok(self)
    }

    /// Add the run's cloud browser tools (ADR-0049 decision 3) as
    /// conditional entries: the browser gate asks for a call by its
    /// arguments and the page, never by name alone. `tools` is each
    /// `(toolkit_name, model-visible name)`. A name the catalog already holds
    /// (a sensitive tool an administrator named) keeps its entry, so it stays
    /// confirmed on every call.
    ///
    /// The run's unattended grant answers a submit through the browser's own
    /// `browser_submits`, never through `sensitive_tools`: these entries are
    /// conditional, and a grant does not mark them.
    ///
    /// # Errors
    ///
    /// A name is not a valid tool identity.
    pub(crate) fn with_browser_tools<'a>(
        mut self,
        tools: impl IntoIterator<Item = (&'a str, &'a str)>,
    ) -> Result<Self, NativeAgentAssemblyError> {
        for (toolkit, tool) in tools {
            if !valid_identity(toolkit) || !valid_identity(tool) {
                return Err(invalid_configuration());
            }
            if self.provider_entries.contains_key(tool) {
                continue;
            }
            let entry = SensitiveToolEntry {
                policy: SensitiveToolPolicy::browser_act(toolkit, tool),
                read_only: false,
                conditional: true,
                granted: None,
            };
            self.scoped_entries.insert(
                SensitiveToolIdentity {
                    toolkit_name: toolkit.into(),
                    tool_name: tool.into(),
                },
                entry.clone(),
            );
            self.provider_entries.insert(tool.into(), entry);
        }
        Ok(self)
    }

    /// Add `run_skill_script` as a conditional sensitive entry when any admitted
    /// skill with Python scripts is `untrusted`. Never auto-granted by unattended runs.
    #[must_use]
    pub(crate) fn with_untrusted_skill_script(
        mut self,
        catalog: super::skills_runtime::UntrustedSkillScriptCatalog,
    ) -> Self {
        let tool = super::skills_runtime::RUN_SKILL_SCRIPT_TOOL_NAME;
        let toolkit = super::skills_runtime::SKILL_RUNTIME_TOOLSET_NAME;
        if !self.provider_entries.contains_key(tool) {
            let entry = SensitiveToolEntry {
                policy: SensitiveToolPolicy::untrusted_skill_script(),
                read_only: false,
                conditional: true,
                granted: None,
            };
            self.scoped_entries.insert(
                SensitiveToolIdentity {
                    toolkit_name: toolkit.into(),
                    tool_name: tool.into(),
                },
                entry.clone(),
            );
            self.provider_entries.insert(tool.into(), entry);
        }
        self.untrusted_skill_scripts = Some(catalog);
        self
    }

    /// Confirmation display fields `(skill_name, publisher_project_id, script_path,
    /// script_sha256, input_artifacts)` when `run_skill_script` pauses on an untrusted skill.
    #[must_use]
    pub(crate) fn skill_script_confirmation_detail(
        &self,
        tool_name: &str,
        args: &Value,
    ) -> Option<Value> {
        if tool_name != super::skills_runtime::RUN_SKILL_SCRIPT_TOOL_NAME {
            return None;
        }
        self.untrusted_skill_scripts
            .as_ref()
            .and_then(|catalog| catalog.confirmation_detail(args))
    }

    /// Add the cloud executor's `open_pull_request` and `git_push` (ADR-0034
    /// decision 10, amendment 2026-10-26) as name-wide confirmations: every
    /// call is a HITL interrupt, and an approved call that an earlier
    /// continuation dispatched without a recorded outcome is never run again
    /// (a second branch or pull request), like any other writing tool.
    ///
    /// # Errors
    ///
    /// Another tool already has either name (as for the workspace command).
    pub(crate) fn with_workspace_pull_request(mut self) -> Result<Self, NativeAgentAssemblyError> {
        use elitea_agent_runtime::toolkits::workspace_pull_request::{GIT_PUSH, OPEN_PULL_REQUEST};
        const TOOLKIT: &str = "workspace";
        let tools = [
            (
                OPEN_PULL_REQUEST,
                SensitiveToolPolicy::workspace_pull_request(),
            ),
            (GIT_PUSH, SensitiveToolPolicy::workspace_git_push()),
        ];
        for (tool, _) in &tools {
            let identity = SensitiveToolIdentity {
                toolkit_name: TOOLKIT.into(),
                tool_name: (*tool).into(),
            };
            if self.scoped_entries.contains_key(&identity)
                || self.provider_entries.contains_key(*tool)
                || self.other_provider_names.contains(*tool)
            {
                return Err(invalid_configuration());
            }
        }
        for (tool, policy) in tools {
            // ADR-0045: a grant names these as `workspace/git_push` and
            // `workspace/open_pull_request`, the toolkit name their pauses
            // and the grant approval event carry.
            let granted = self
                .unattended_grant
                .as_ref()
                .filter(|grant| grant.names_tool(TOOLKIT, tool))
                .filter(|_| !policy.under_discovery_floor())
                .filter(|grant| {
                    !(grant.is_webhook()
                        && matches!(
                            policy.rule(),
                            elitea_agent_runtime::approval_policy::ApprovalRule::Platform
                        ))
                })
                .map(|grant| granted_approval(grant, TOOLKIT, tool));
            let entry = SensitiveToolEntry {
                policy,
                read_only: false,
                conditional: false,
                granted,
            };
            let identity = SensitiveToolIdentity {
                toolkit_name: TOOLKIT.into(),
                tool_name: tool.into(),
            };
            self.scoped_entries.insert(identity, entry.clone());
            self.provider_entries.insert(tool.into(), entry);
        }
        Ok(self)
    }

    #[must_use]
    pub(crate) fn policy_for(&self, tool_name: &str) -> Option<&SensitiveToolPolicy> {
        self.provider_entries
            .get(tool_name)
            .map(|entry| &entry.policy)
    }

    pub(crate) fn policy_for_scoped(
        &self,
        toolkit_name: &str,
        tool_name: &str,
    ) -> Option<&SensitiveToolPolicy> {
        self.scoped_entries
            .get(&SensitiveToolIdentity {
                toolkit_name: toolkit_name.into(),
                tool_name: tool_name.into(),
            })
            .map(|entry| &entry.policy)
    }

    /// Return whether one exact sensitive tool was admitted as read-only.
    ///
    /// This is execution metadata, not authorization.
    #[must_use]
    pub(crate) fn is_read_only(&self, tool_name: &str) -> Option<bool> {
        self.provider_entries
            .get(tool_name)
            .map(|entry| entry.read_only)
    }

    pub(crate) fn merge(&mut self, other: Self) -> Result<(), NativeAgentAssemblyError> {
        if self
            .scoped_entries
            .len()
            .checked_add(other.scoped_entries.len())
            .is_none_or(|count| count > MAX_CONFIRMED_TOOLS)
        {
            return Err(resource_exhausted());
        }
        for (identity, policy) in other.scoped_entries {
            if self.scoped_entries.insert(identity, policy).is_some() {
                return Err(invalid_configuration());
            }
        }
        for (identity, read_only) in other.other_tools {
            self.insert_other_identity(identity, read_only);
        }
        if self.untrusted.is_none() {
            self.untrusted = other.untrusted;
        }
        self.rebuild_unqualified_provider_entries();
        Ok(())
    }

    pub(crate) fn bind_provider_names(
        mut self,
        binding: &ToolBindingPlan,
    ) -> Result<Self, NativeAgentAssemblyError> {
        let mut provider_entries = BTreeMap::new();
        for (identity, entry) in &self.scoped_entries {
            let provider_name = binding
                .provider_name(&identity.toolkit_name, &identity.tool_name)
                .ok_or_else(invalid_configuration)?;
            if provider_entries
                .insert(provider_name.into(), entry.clone())
                .is_some()
            {
                return Err(invalid_configuration());
            }
        }
        self.provider_entries = provider_entries;
        let mut read_only = BTreeMap::<Box<str>, bool>::new();
        for (identity, is_read_only) in &self.other_tools {
            // A tool this binding does not offer the model cannot be a replayed call.
            let Some(provider_name) =
                binding.provider_name(&identity.toolkit_name, &identity.tool_name)
            else {
                continue;
            };
            if let Some(entry) = self.provider_entries.get_mut(provider_name) {
                // A sensitive and a non-sensitive tool behind one identity (two
                // kinds sharing a toolkit name): the name stays confirmed and,
                // being ambiguous, is never re-run after a dispatch.
                entry.read_only = false;
                continue;
            }
            // A name two tools share is ambiguous: never re-run after a dispatch.
            read_only
                .entry(provider_name.into())
                .and_modify(|shared| *shared = false)
                .or_insert(*is_read_only);
        }
        self.other_provider_names = read_only.keys().cloned().collect();
        self.read_only_provider_names = read_only
            .into_iter()
            .filter_map(|(name, is_read_only)| is_read_only.then_some(name))
            .collect();
        Ok(self)
    }

    fn insert_other(
        &mut self,
        toolkit_name: &str,
        tool_name: &str,
        read_only: bool,
    ) -> Result<(), NativeAgentAssemblyError> {
        if !valid_identity(toolkit_name) || !valid_identity(tool_name) {
            return Err(invalid_configuration());
        }
        self.insert_other_identity(
            SensitiveToolIdentity {
                toolkit_name: toolkit_name.into(),
                tool_name: tool_name.into(),
            },
            read_only,
        );
        Ok(())
    }

    /// Record one non-sensitive tool. A second tool with the same identity
    /// (one MCP server listing a name twice, or two kinds sharing a toolkit
    /// name) is not a configuration error: the identity is just ambiguous, so
    /// it is never treated as read-only.
    fn insert_other_identity(&mut self, identity: SensitiveToolIdentity, read_only: bool) {
        self.other_tools
            .entry(identity)
            .and_modify(|shared| *shared = false)
            .or_insert(read_only);
    }

    fn insert_scoped(
        &mut self,
        toolkit_name: &str,
        tool_name: &str,
        entry: SensitiveToolEntry,
    ) -> Result<(), NativeAgentAssemblyError> {
        if !valid_identity(toolkit_name) || !valid_identity(tool_name) {
            return Err(invalid_configuration());
        }
        let identity = SensitiveToolIdentity {
            toolkit_name: toolkit_name.into(),
            tool_name: tool_name.into(),
        };
        if self.scoped_entries.insert(identity, entry).is_some() {
            return Err(invalid_configuration());
        }
        Ok(())
    }

    /// Derive the unqualified provider names from every scoped and other tool.
    /// Callers insert first and rebuild once (O(N) per catalog, not per tool).
    fn rebuild_unqualified_provider_entries(&mut self) {
        #[cfg(test)]
        {
            self.rebuilds += 1;
        }
        let mut counts = BTreeMap::<&str, usize>::new();
        for identity in self.scoped_entries.keys() {
            *counts.entry(&identity.tool_name).or_default() += 1;
        }
        self.provider_entries = self
            .scoped_entries
            .iter()
            .filter(|(identity, _)| counts.get(identity.tool_name.as_ref()) == Some(&1))
            .map(|(identity, entry)| (identity.tool_name.clone(), entry.clone()))
            .collect();
        // A name shared with any other tool, sensitive or not, is ambiguous.
        for identity in self.other_tools.keys() {
            *counts.entry(&identity.tool_name).or_default() += 1;
        }
        self.other_provider_names = self
            .other_tools
            .keys()
            .map(|identity| identity.tool_name.clone())
            .collect();
        self.read_only_provider_names = self
            .other_tools
            .iter()
            .filter(|(identity, read_only)| {
                **read_only && counts.get(identity.tool_name.as_ref()) == Some(&1)
            })
            .map(|(identity, _)| identity.tool_name.clone())
            .collect();
    }

    /// Test-only: record one non-sensitive enumerated tool.
    #[cfg(test)]
    pub(crate) fn with_other_tool(
        mut self,
        toolkit_name: &str,
        tool_name: &str,
        read_only: bool,
    ) -> Self {
        self.insert_other(toolkit_name, tool_name, read_only)
            .expect("fixture tool identity");
        self.rebuild_unqualified_provider_entries();
        self
    }

    #[cfg(test)]
    pub(crate) fn fixture(
        tool_name: &str,
        policy: SensitiveToolPolicy,
        read_only: bool,
    ) -> Result<Self, NativeAgentAssemblyError> {
        if tool_name.is_empty() || tool_name.len() > 512 || tool_name.chars().any(char::is_control)
        {
            return Err(invalid_configuration());
        }
        let mut catalog = Self::default();
        catalog.insert_scoped(
            "fixture",
            tool_name,
            SensitiveToolEntry {
                policy,
                read_only,
                conditional: false,
                granted: None,
            },
        )?;
        catalog.rebuild_unqualified_provider_entries();
        Ok(catalog)
    }
}

/// The target resolver of each toolkit that has targets, by the name the grant
/// gives the toolkit: the record of a webhook grant names the target of the
/// call, as the guard of the same toolkit resolves it (ADR-0044 amendment 2).
pub(crate) fn call_targets(
    tool_snapshot: &AdmittedToolSnapshot<'_>,
) -> std::collections::BTreeMap<Box<str>, elitea_agent_runtime::toolkits::CallTargets> {
    let mut targets = std::collections::BTreeMap::new();
    let mut seen: BTreeSet<(&str, &str)> = BTreeSet::new();
    // Two toolkits of one type and one name are ambiguous: neither is shown,
    // so a card never names the target of the other.
    let mut ambiguous: BTreeSet<&str> = BTreeSet::new();
    for reference in tool_snapshot
        .iter()
        .filter(|reference| reference.kind() != FrozenToolKind::Application)
    {
        if !seen.insert((reference.toolkit_name(), reference.tool_type())) {
            ambiguous.insert(reference.toolkit_name());
            continue;
        }
        let Some(settings) = reference.settings() else {
            continue;
        };
        if let Some(resolver) = elitea_agent_runtime::toolkits::CallTargets::for_toolkit(
            reference.tool_type(),
            settings,
        ) {
            targets.insert(Box::from(reference.toolkit_name()), resolver);
        }
    }
    targets.retain(|name, _| !ambiguous.contains(&**name));
    targets
}

/// The text of a card's target, for example `github: acme/widgets`, from the
/// resolver of the call's toolkit. One function for the ordinary pause, the
/// card of a parallel branch and the pause of a pipeline toolkit node, so the
/// three show the same words. `None` without a resolver, for a tool with no
/// target, and for a target longer than 256 bytes.
#[must_use]
pub(crate) fn resolved_target_text(
    targets: Option<&elitea_agent_runtime::toolkits::CallTargets>,
    policy: &SensitiveToolPolicy,
    arguments: &Value,
) -> Option<String> {
    // A resolver is found by the name of the toolkit; one of another type
    // (an MCP server or a Jira toolkit of the same name) is not this call's.
    let target = targets
        .filter(|targets| targets.is_of_type(policy.toolkit_type()))?
        .of(policy.tool_name(), arguments)
        .filter(|target| target.len() <= 256 && is_plain_text(target))?;
    Some(format!("{}: {target}", policy.toolkit_type()))
}

/// The database a `db` node goes to, in the form of [`resolved_target_text`],
/// for example `postgres: warehouse`. The host is not named: it is part of
/// the credential, which no card, log or error shows.
#[must_use]
pub(crate) fn database_target_text(
    rule: &elitea_agent_runtime::graph::db_action::DbActionFrozenRuleV1,
) -> String {
    // The snapshot admits a short name of letters, digits, `_`, `-` and `$`.
    format!("{}: {}", rule.dialect().as_str(), rule.database_name())
}

/// Whether a target is text a person can read as it is written: no control
/// character, no line or paragraph separator, and no format character that
/// reorders or hides text (bidirectional marks and overrides, zero-width
/// characters, the soft hyphen, the byte order mark). A name the model sent is
/// not trusted to be one; a card that cannot show it shows no target.
fn is_plain_text(text: &str) -> bool {
    !text.chars().any(|character| {
        character.is_control()
            || matches!(
                character,
                '\u{00AD}'
                    | '\u{061C}'
                    | '\u{180E}'
                    | '\u{200B}'..='\u{200F}'
                    | '\u{2028}'..='\u{202E}'
                    | '\u{2060}'..='\u{2064}'
                    | '\u{2066}'..='\u{2069}'
                    | '\u{FEFF}'
            )
    })
}

/// Enumerate static, already-materialized toolsets and bind runtime sensitivity.
///
/// The configured and MCP materializers both return one bounded `BasicToolset`
/// per admitted frozen reference in source order. This helper verifies that
/// invariant instead of guessing an identity from a model-visible name.
pub(crate) async fn sensitive_tools_for_kind(
    snapshot: &AdmittedToolSnapshot<'_>,
    kind: FrozenToolKind,
    toolsets: &[Arc<dyn Toolset>],
    policy: &ToolAdmissionPolicy,
) -> Result<SensitiveToolCatalog, NativeAgentAssemblyError> {
    let mut toolsets_by_name = BTreeMap::new();
    for toolset in toolsets {
        if toolsets_by_name.insert(toolset.name(), toolset).is_some() {
            return Err(invalid_configuration());
        }
    }
    let mut reference_names = BTreeSet::new();
    let context: Arc<dyn ReadonlyContext> =
        Arc::new(SimpleToolContext::new("elitea_sensitive_policy"));
    let mut catalog = SensitiveToolCatalog::default();
    for reference in snapshot.iter().filter(|reference| reference.kind() == kind) {
        if !reference_names.insert(reference.toolkit_name()) {
            return Err(invalid_configuration());
        }
        let Some(toolset) = toolsets_by_name.remove(reference.toolkit_name()) else {
            // Configured toolkit families can be intentionally unavailable in this
            // runtime. Their materializer omits them before this catalogue is built.
            // Do not shift the next materialized toolset onto the omitted identity.
            continue;
        };
        let tools = tokio::time::timeout(
            TOOL_ENUMERATION_TIMEOUT,
            toolset.tools(Arc::clone(&context)),
        )
        .await
        .map_err(|_| dependency_unavailable())?
        .map_err(|_| dependency_unavailable())?;
        if tools.len() > MAX_CONFIRMED_TOOLS {
            return Err(resource_exhausted());
        }
        for tool in tools {
            let sensitive = policy.sensitive_tool_in(
                reference.tool_type(),
                reference.toolkit_name(),
                reference.settings(),
                tool.name(),
            );
            let (sensitive, conditional) = if let Some(sensitive) = sensitive {
                (sensitive, false)
            } else if let Some(candidate) = policy.untrusted_act_tool_in(
                reference.tool_type(),
                reference.toolkit_name(),
                reference.settings(),
                tool.name(),
            ) {
                // ADR-0043 decision 4: asks only after an untrusted read.
                catalog.untrusted = Some(Arc::clone(policy.content_controls().untrusted()));
                (candidate, true)
            } else if let Some(read) = policy.checked_read_in(
                reference.tool_type(),
                reference.toolkit_name(),
                reference.settings(),
                tool.name(),
            ) {
                // ADR-0080: Main answers a read under the floor too.
                (read, false)
            } else {
                catalog.insert_other(reference.toolkit_name(), tool.name(), tool.is_read_only())?;
                continue;
            };
            catalog.insert_scoped(
                reference.toolkit_name(),
                tool.name(),
                SensitiveToolEntry {
                    policy: sensitive,
                    read_only: tool.is_read_only(),
                    conditional,
                    granted: None,
                },
            )?;
        }
    }
    if !toolsets_by_name.is_empty() {
        return Err(invalid_configuration());
    }
    catalog.rebuild_unqualified_provider_entries();
    Ok(catalog)
}

fn valid_identity(value: &str) -> bool {
    !value.is_empty() && value.len() <= 1_024 && !value.chars().any(char::is_control)
}

const fn invalid_configuration() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::InvalidConfiguration,
        "the sensitive-tool runtime policy does not match the materialized toolsets",
    )
}

const fn resource_exhausted() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::ResourceExhausted,
        "the sensitive-tool runtime policy exceeds its approved limit",
    )
}

const fn dependency_unavailable() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::DependencyUnavailable,
        "the sensitive-tool catalog could not be enumerated",
    )
}

#[cfg(test)]
mod tests {
    use std::collections::BTreeSet;
    use std::sync::Arc;

    use super::super::unattended::{GrantedApproval, UnattendedGrant};
    use adk_rust::tool::{BasicToolset, FunctionTool};
    use adk_rust::{Tool, Toolset};
    use elitea_agent_runtime::approval_policy::ApprovalPolicy;
    use elitea_agent_runtime::run_caps::{RunCapLimits, RunCapsMeter};
    use serde_json::{Map, Value, json};

    use super::{
        SensitiveToolCatalog, SensitiveToolEntry, policy_for_guardrails, sensitive_tools_for_kind,
    };
    use crate::toolkits::{
        FrozenToolKind, FrozenToolSnapshot, SensitiveToolPolicy, ToolAdmissionPolicy, bind_toolsets,
    };

    fn policy(security: Value) -> Arc<ToolAdmissionPolicy> {
        let runtime = Map::from_iter([("toolkit_security".to_owned(), security)]);
        Arc::new(ToolAdmissionPolicy::from_runtime_config(&runtime).expect("valid toolkit policy"))
    }

    /// The shipped default (`deploy/runtime/worker-toolkit-security.json`,
    /// the chart's `worker.runtime.sensitiveTools`): `delete_file` AND the
    /// indexing families' `remove_index` need a human's approval, under the
    /// wildcard toolkit so no family's index tools escape it (ADR-0030 I1,
    /// review round 1).
    #[test]
    fn the_shipped_default_marks_remove_index_sensitive_for_every_index_family() {
        let shipped: Value = serde_json::from_str(include_str!(
            "../../../../deploy/runtime/worker-toolkit-security.json"
        ))
        .expect("the shipped toolkit-security document is JSON");
        let policy = Arc::new(
            ToolAdmissionPolicy::from_runtime_config(
                shipped.as_object().expect("a document object"),
            )
            .expect("the shipped document is a valid policy"),
        );
        for family in ["artifact", "github", "gitlab", "bitbucket", "ado_repos"] {
            assert!(
                policy
                    .sensitive_tool(family, "kit", "remove_index")
                    .is_some(),
                "{family}/remove_index must need approval by default"
            );
            assert!(
                policy
                    .sensitive_tool(family, "kit", "search_index")
                    .is_none(),
                "{family}/search_index is a read and needs none"
            );
        }
        assert!(
            policy
                .sensitive_tool("artifact", "files", "delete_file")
                .is_some()
        );
    }

    #[test]
    fn browser_tools_are_conditional_and_never_rerun() {
        let catalog = SensitiveToolCatalog::default()
            .with_browser_tools([("browser", "browser_click"), ("browser", "browser_open")])
            .expect("valid names");
        // Conditional: the browser gate asks by the arguments, never by name.
        assert_eq!(catalog.tool_names().count(), 0);
        assert!(
            catalog
                .every_tool_name()
                .any(|name| name == "browser_click")
        );
        // An approved call that may have started is not run again.
        assert_eq!(catalog.reruns_after_dispatch("browser_click"), Some(false));
        assert!(
            SensitiveToolCatalog::default()
                .with_browser_tools([("browser", "")])
                .is_err()
        );
    }

    #[test]
    fn absent_guardrails_keep_the_fallback_rules_but_explicit_empty_clears_them() {
        let fallback = policy(json!({"sensitive_tools": {"*": ["delete_file"]}}));

        let open = crate::protocol::egress::open_for_local_fixtures();
        let absent = policy_for_guardrails(
            None,
            &fallback,
            &open,
            &ApprovalPolicy::none(),
            &RunCapsMeter::unlimited(),
            &elitea_agent_runtime::preamble::ContentControls::worker_default(),
        )
        .expect("absent policy");
        assert!(Arc::ptr_eq(absent.egress(), &open), "bound to the run");
        assert!(
            absent
                .sensitive_tool("artifact", "files", "delete_file")
                .is_some()
        );

        let empty = Map::new();
        let resolved = policy_for_guardrails(
            Some(&empty),
            &fallback,
            &open,
            &ApprovalPolicy::none(),
            &RunCapsMeter::unlimited(),
            &elitea_agent_runtime::preamble::ContentControls::worker_default(),
        )
        .expect("empty policy");
        assert!(!Arc::ptr_eq(&resolved, &fallback));
        assert!(
            resolved
                .sensitive_tool("artifact", "files", "delete_file")
                .is_none()
        );
    }

    #[test]
    fn command_guardrails_override_fallback_with_one_immutable_generation() {
        let fallback = policy(json!({}));
        let guardrails = json!({
            "blocked_toolkits": ["sharepoint"],
            "sensitive_tools": {"openapi": ["create_item"]}
        })
        .as_object()
        .expect("guardrails object")
        .clone();

        let egress = elitea_agent_runtime::egress::RunEgress::new(
            elitea_agent_runtime::egress::PublicPolicy::allowlist(["api.example.com"])
                .expect("policy"),
        );
        let meter = RunCapsMeter::new(RunCapLimits::worker_default());
        let resolved = policy_for_guardrails(
            Some(&guardrails),
            &fallback,
            &egress,
            &ApprovalPolicy::none(),
            &meter,
            &elitea_agent_runtime::preamble::ContentControls::worker_default(),
        )
        .expect("command policy");
        assert!(Arc::ptr_eq(resolved.run_caps(), &meter), "bound to the run");
        assert!(Arc::ptr_eq(resolved.egress(), &egress), "bound to the run");
        assert_ne!(
            resolved.toolkit_decision("sharepoint"),
            crate::toolkits::ToolAdmissionDecision::Allowed
        );
        assert!(
            resolved
                .sensitive_tool("openapi", "customer_api", "create_item")
                .is_some()
        );
    }

    /// Under the discovery floor (ADR-0080) every platform tool that is not a
    /// read or a coordination tool asks, and a saved grant does not answer
    /// for the person. Without the floor nothing is added.
    #[test]
    fn the_floor_asks_for_platform_tools_and_no_grant_answers_it() {
        let bindings = [
            ("elitea_attachments", "read_attachment", "read_attachment"),
            ("ask_user", "ask_user", "ask_user"),
            ("agent_memory", "remember", "remember"),
            ("added_later", "do_it", "do_it"),
            ("nested", "agent_61", "agent_61"),
        ];
        let plain = ToolAdmissionPolicy::new(&[], &std::collections::BTreeMap::new())
            .expect("an empty policy");
        let grant = UnattendedGrant::fixture(&[("agent_memory", "remember")], true);
        let floored = SensitiveToolCatalog::default()
            .with_discovery_floor(
                &plain.clone().with_discovery_floor(),
                bindings,
                Some("nested"),
            )
            .with_nested_unattended_grant(Some(&grant));
        let asked: Vec<&str> = floored
            .scoped_entries
            .iter()
            .filter(|(_, entry)| entry.granted.is_none())
            .map(|(identity, _)| identity.tool_name.as_ref())
            .collect();
        assert_eq!(asked, ["do_it", "remember"].as_slice());
        let without =
            SensitiveToolCatalog::default().with_discovery_floor(&plain, bindings, Some("nested"));
        assert!(without.scoped_entries.is_empty());
    }

    /// Under the floor a grant answers for no tool, also when the policy or
    /// the administrator's list names it: that rule only gives the text of the
    /// card. Without the floor the same grant answers.
    #[test]
    fn no_grant_answers_under_the_floor_whichever_rule_names_the_tool() {
        let grant = UnattendedGrant::fixture(&[("fixture", "create_issue")], false);
        for (named_by, source) in [
            (NamedBy::PolicyOnly, "policy"),
            (NamedBy::PlatformOnly, "platform"),
            (NamedBy::Both, "platform"),
        ] {
            for floor in [false, true] {
                let catalog = || webhook_catalog_under(named_by, floor);
                assert_eq!(
                    catalog()
                        .policy_for("create_issue")
                        .expect("a named tool")
                        .rule()
                        .to_json()["source"],
                    source
                );
                for (nested, catalog) in [
                    (false, catalog().with_unattended_grant(Some(&grant))),
                    (true, catalog().with_nested_unattended_grant(Some(&grant))),
                ] {
                    assert_eq!(
                        catalog.tool_names().any(|name| name == "create_issue"),
                        floor,
                        "{source} floor: {floor} nested: {nested}"
                    );
                    assert_eq!(
                        catalog.granted_for("create_issue").is_none(),
                        floor,
                        "{source} floor: {floor} nested: {nested}"
                    );
                }
            }
        }
    }

    /// A webhook grant with its check attached answers nothing under the
    /// floor either.
    #[test]
    fn a_webhook_grant_answers_nothing_under_the_floor() {
        let (_, grant) = webhook_catalog();
        for floor in [false, true] {
            let catalog = webhook_catalog_under(NamedBy::PolicyOnly, floor)
                .with_unattended_grant(Some(&grant))
                .with_live_grant_checker(Arc::new(AlwaysYes));
            assert_eq!(catalog.webhook_grant_gate(None).is_none(), floor);
            assert_eq!(catalog.tool_names().count(), usize::from(floor));
        }
    }

    /// The sub-agents of a run with a grant: the grant answers for the run
    /// itself and for none of its sub-agents, for an entry the run's own
    /// catalog holds, one it does not know, and one that is added later.
    #[test]
    fn the_grant_of_a_run_does_not_reach_its_floored_sub_agents() {
        let grant = UnattendedGrant::fixture(
            &[
                ("fixture", "create_issue"),
                ("workspace", "git_push"),
                ("workspace", "open_pull_request"),
            ],
            false,
        );
        let started = ToolAdmissionPolicy::new(&[], &std::collections::BTreeMap::new())
            .expect("an empty policy")
            .with_discovery_floor();
        for named_by in [NamedBy::PolicyOnly, NamedBy::PlatformOnly] {
            let own = webhook_catalog_under(named_by, false).with_unattended_grant(Some(&grant));
            assert!(own.granted_for("create_issue").is_some());
            let children = own
                .for_started_subagents(
                    &webhook_catalog_under(named_by, true),
                    &started,
                    [("fixture", "create_issue")],
                )
                .with_workspace_pull_request()
                .expect("the workspace tools");
            let mut asked: Vec<&str> = children.tool_names().collect();
            asked.sort_unstable();
            assert_eq!(
                asked,
                ["create_issue", "git_push", "open_pull_request"].as_slice()
            );
        }
    }

    /// A pipeline node never takes a grant: neither the graph code nor the
    /// pipeline code reads one, so the question of a node has no other answer
    /// than a person's. Code that starts to read one there must first keep it
    /// out of a run under the floor.
    #[test]
    fn the_pipeline_code_reads_no_grant() {
        fn walk(directory: &std::path::Path, found: &mut Vec<std::path::PathBuf>) {
            for entry in std::fs::read_dir(directory).expect("a directory") {
                let path = entry.expect("an entry").path();
                if path.is_dir() {
                    walk(&path, found);
                } else if path.extension().is_some_and(|extension| extension == "rs") {
                    found.push(path);
                }
            }
        }
        let agents = std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("src/agents");
        let mut files = vec![
            agents.join("application_pipeline.rs"),
            agents.join("pipeline.rs"),
        ];
        walk(&agents.join("graph"), &mut files);
        walk(&agents.join("pipeline"), &mut files);
        assert!(files.len() > 50, "{} files", files.len());
        for path in files {
            let text = std::fs::read_to_string(&path).expect("a source file");
            for name in ["UnattendedGrant", "unattended_grant(", "GrantedApproval"] {
                assert!(!text.contains(name), "{} reads {name}", path.display());
            }
        }
    }

    /// The sub-agents of a run whose started runs are under the floor ask for
    /// every tool of the run that is no read, though the run itself does not.
    #[test]
    fn a_started_sub_agent_asks_where_the_run_itself_does_not() {
        let started = ToolAdmissionPolicy::new(&[], &std::collections::BTreeMap::new())
            .expect("an empty policy")
            .with_discovery_floor();
        let own = SensitiveToolCatalog::default();
        assert_eq!(own.tool_names().count(), 0);
        let child = own.for_started_subagents(
            &SensitiveToolCatalog::default(),
            &started,
            [
                ("elitea_attachments", "read_attachment"),
                ("elitea_subagents_added_later", "do_it"),
                ("agent_memory", "remember"),
            ],
        );
        let mut asked: Vec<&str> = child.tool_names().collect();
        asked.sort_unstable();
        assert_eq!(asked, ["do_it", "remember"].as_slice());
    }

    #[tokio::test]
    async fn provider_aliases_retain_exact_sensitive_toolkit_identity() {
        let policy = policy(json!({
            "sensitive_tools": {"mcp": ["lookup"]},
            "sensitive_action_company_name": "Example Org"
        }));
        let mut catalog = SensitiveToolCatalog::default();
        let mut toolsets = Vec::new();
        for toolkit_name in ["release intelligence", "audit intelligence"] {
            let sensitive = policy
                .sensitive_tool("mcp", toolkit_name, "lookup")
                .expect("sensitive fixture policy");
            catalog
                .insert_scoped(
                    toolkit_name,
                    "lookup",
                    SensitiveToolEntry {
                        policy: sensitive,
                        read_only: true,
                        conditional: false,
                        granted: None,
                    },
                )
                .expect("scoped sensitive tool");
            let tool: Arc<dyn Tool> = Arc::new(FunctionTool::new(
                "lookup",
                "Read one exact source",
                |_context, _arguments| async { Ok(json!({})) },
            ));
            toolsets
                .push(Arc::new(BasicToolset::new(toolkit_name, vec![tool])) as Arc<dyn Toolset>);
        }
        let binding = bind_toolsets(toolsets, &BTreeSet::new(), "sensitive_alias_test")
            .await
            .expect("provider binding");
        let catalog = catalog
            .bind_provider_names(&binding)
            .expect("bound sensitive catalog");
        assert_eq!(
            catalog
                .policy_for("release_intelligence__lookup")
                .map(SensitiveToolPolicy::toolkit_name),
            Some("release intelligence")
        );
        assert_eq!(
            catalog
                .policy_for("audit_intelligence__lookup")
                .map(SensitiveToolPolicy::toolkit_name),
            Some("audit intelligence")
        );
        assert!(catalog.policy_for("lookup").is_none());
    }

    /// #1321 review round 2 item 4: the workspace command joins a catalog that
    /// is already bound, and must not reset the bound (renamed) provider names.
    #[tokio::test]
    async fn the_workspace_command_keeps_bound_aliased_names() {
        let policy = policy(json!({"sensitive_tools": {"mcp": ["lookup"]}}));
        let mut catalog = SensitiveToolCatalog::default();
        let mut toolsets = Vec::new();
        for toolkit_name in ["release intelligence", "audit intelligence"] {
            catalog
                .insert_scoped(
                    toolkit_name,
                    "lookup",
                    SensitiveToolEntry {
                        policy: policy
                            .sensitive_tool("mcp", toolkit_name, "lookup")
                            .expect("sensitive fixture policy"),
                        read_only: false,
                        conditional: false,
                        granted: None,
                    },
                )
                .expect("scoped sensitive tool");
            catalog
                .insert_other(toolkit_name, "search", true)
                .expect("read-only sibling");
            let tools: Vec<Arc<dyn Tool>> = ["lookup", "search"]
                .into_iter()
                .map(|name| {
                    Arc::new(FunctionTool::new(
                        name,
                        "fixture",
                        |_context, _arguments| async { Ok(json!({})) },
                    )) as Arc<dyn Tool>
                })
                .collect();
            toolsets.push(Arc::new(BasicToolset::new(toolkit_name, tools)) as Arc<dyn Toolset>);
        }
        catalog.rebuild_unqualified_provider_entries();
        let binding = bind_toolsets(toolsets, &BTreeSet::new(), "sensitive_alias_test")
            .await
            .expect("provider binding");
        let catalog = catalog
            .bind_provider_names(&binding)
            .expect("bound sensitive catalog")
            .with_workspace_command()
            .expect("workspace command");
        for aliased in ["release_intelligence__lookup", "audit_intelligence__lookup"] {
            assert!(
                catalog.policy_for(aliased).is_some(),
                "{aliased} stays sensitive"
            );
            assert_eq!(catalog.reruns_after_dispatch(aliased), Some(false));
        }
        for aliased in ["release_intelligence__search", "audit_intelligence__search"] {
            assert_eq!(
                catalog.reruns_after_dispatch(aliased),
                Some(true),
                "the aliased read-only sibling {aliased} re-runs"
            );
        }
        assert_eq!(catalog.reruns_after_dispatch("run_command"), Some(true));
        assert!(catalog.policy_for("run_command").is_some());
        assert!(
            catalog.with_workspace_command().is_err(),
            "a second workspace command is refused"
        );
        // A data-changing, non-sensitive tool already named `run_command` is not
        // taken over by the workspace's conditional entry.
        assert!(
            SensitiveToolCatalog::default()
                .with_other_tool("kit", "run_command", false)
                .with_workspace_command()
                .is_err()
        );
    }

    /// #1560 review: a nested agent takes the run's grant for an ordinary
    /// tool but not for an `external_send` one, whose withheld-category and
    /// tier checks Main ran against the root agent's toolkits. The root agent
    /// itself keeps both.
    #[test]
    fn a_nested_agent_never_takes_the_grant_for_a_send_or_payment_tool() {
        let runtime = json!({"toolkit_security": {"sensitive_tools": {
            "slack": ["send_message"], "jira": ["create_issue"]}}});
        let policy =
            super::ToolAdmissionPolicy::from_runtime_config(runtime.as_object().expect("object"))
                .expect("policy");
        for (toolkit_type, tool, nested_granted) in [
            ("slack", "send_message", false),
            ("jira", "create_issue", true),
        ] {
            let grant = UnattendedGrant::fixture(&[("fixture", tool)], false);
            let entry = || {
                SensitiveToolCatalog::fixture(
                    tool,
                    policy
                        .sensitive_tool(toolkit_type, "Kit", tool)
                        .expect("policy"),
                    false,
                )
                .expect("catalog")
            };
            assert!(
                entry()
                    .with_unattended_grant(Some(&grant))
                    .granted_for(tool)
                    .is_some(),
                "{tool}: the root agent takes the grant"
            );
            assert_eq!(
                entry()
                    .with_nested_unattended_grant(Some(&grant))
                    .granted_for(tool)
                    .is_some(),
                nested_granted,
                "{tool}: nested"
            );
        }
    }

    /// A checker that always says yes, for the catalog tests.
    struct AlwaysYes;

    #[async_trait::async_trait]
    impl super::super::webhook_grant_gate::GrantUseChecker for AlwaysYes {
        async fn allows(&self, _: &super::super::webhook_grant_gate::GrantUseAsk<'_>) -> bool {
            true
        }
    }

    /// Which rule names `create_issue` in the catalog of the webhook tests.
    #[derive(Clone, Copy)]
    enum NamedBy {
        /// Only the approval policy (category `write`).
        PolicyOnly,
        /// Only the administrator's sensitive-tool list.
        PlatformOnly,
        /// Both; the platform rule wins.
        Both,
    }

    fn webhook_catalog_by(named_by: NamedBy) -> (SensitiveToolCatalog, UnattendedGrant) {
        (
            webhook_catalog_under(named_by, false),
            UnattendedGrant::fixture(&[("fixture", "create_issue")], false).into_webhook(),
        )
    }

    fn webhook_catalog_under(named_by: NamedBy, floor: bool) -> SensitiveToolCatalog {
        use elitea_agent_runtime::approval_policy::{ApprovalPolicy, RiskTier};
        use elitea_agent_runtime::tool_category::ToolCategory;
        let runtime = match named_by {
            NamedBy::PolicyOnly => json!({}),
            NamedBy::PlatformOnly | NamedBy::Both => {
                json!({"toolkit_security": {"sensitive_tools": {"jira": ["create_issue"]}}})
            }
        };
        let mut policy =
            super::ToolAdmissionPolicy::from_runtime_config(runtime.as_object().expect("object"))
                .expect("policy");
        if !matches!(named_by, NamedBy::PlatformOnly) {
            policy = policy.with_approval_policy(Arc::new(ApprovalPolicy::new(
                RiskTier::High,
                [ToolCategory::Write],
            )));
        }
        if floor {
            policy = policy.with_discovery_floor();
        }
        SensitiveToolCatalog::fixture(
            "create_issue",
            policy
                .sensitive_tool("jira", "Kit", "create_issue")
                .expect("policy"),
            false,
        )
        .expect("catalog")
    }

    /// The tool is named by the approval policy only: the grant may lift it.
    fn webhook_catalog() -> (SensitiveToolCatalog, UnattendedGrant) {
        webhook_catalog_by(NamedBy::PolicyOnly)
    }

    /// A webhook grant never lifts the pause of a tool the administrator's
    /// sensitive-tool list names, also when the approval policy names it too.
    /// Without the platform-rule check in `apply_unattended_grant` the
    /// catalog drops the pause and the gate is composed, and this fails.
    #[test]
    fn a_webhook_grant_never_lifts_a_tool_the_administrator_marked_sensitive() {
        for named_by in [NamedBy::PlatformOnly, NamedBy::Both] {
            let (catalog, grant) = webhook_catalog_by(named_by);
            let catalog = catalog
                .with_unattended_grant(Some(&grant))
                .with_live_grant_checker(Arc::new(AlwaysYes));
            assert!(
                catalog.tool_names().any(|name| name == "create_issue"),
                "the call still pauses for a person"
            );
            assert!(catalog.webhook_grant_gate(None).is_none());
        }
    }

    /// ADR-0069 decision 14.2a: the grant of a webhook lifts a pause only when
    /// the check with Main is attached. A catalog without it keeps the pause,
    /// so a grant nothing checks never lets a call through.
    #[test]
    fn a_webhook_grant_without_its_check_lifts_no_pause() {
        let (catalog, grant) = webhook_catalog();
        let catalog = catalog.with_unattended_grant(Some(&grant));
        assert!(
            catalog.tool_names().any(|name| name == "create_issue"),
            "the call still pauses"
        );
        assert!(catalog.webhook_grant_gate(None).is_none());
    }

    #[test]
    fn a_webhook_grant_with_its_check_is_asked_at_each_call_and_not_projected() {
        let (catalog, grant) = webhook_catalog();
        let catalog = catalog
            .with_unattended_grant(Some(&grant))
            .with_live_grant_checker(Arc::new(AlwaysYes));
        assert!(
            !catalog.tool_names().any(|name| name == "create_issue"),
            "the static pause is replaced by the check"
        );
        assert!(
            catalog.granted_for("create_issue").is_none(),
            "the worker writes no approval event; Main writes the row"
        );
        assert!(catalog.webhook_grant_gate(None).is_some());
    }

    /// A grant a person gave is applied as before, even with a check attached.
    #[test]
    fn a_grant_of_a_person_is_not_a_live_grant() {
        let (catalog, _) = webhook_catalog();
        let grant = UnattendedGrant::fixture(&[("fixture", "create_issue")], false);
        let catalog = catalog
            .with_unattended_grant(Some(&grant))
            .with_live_grant_checker(Arc::new(AlwaysYes));
        assert!(catalog.granted_for("create_issue").is_some());
        assert!(catalog.webhook_grant_gate(None).is_none());
    }

    /// A nested agent never takes the grant of a webhook, whatever the tool.
    #[test]
    fn a_nested_agent_never_takes_the_grant_of_a_webhook() {
        let (catalog, grant) = webhook_catalog();
        let catalog = catalog
            .with_nested_unattended_grant(Some(&grant))
            .with_live_grant_checker(Arc::new(AlwaysYes));
        assert!(
            catalog.tool_names().any(|name| name == "create_issue"),
            "the nested call pauses as before"
        );
        assert!(catalog.webhook_grant_gate(None).is_none());
    }

    /// ADR-0034 decision 10 (amended 2026-10-26): `open_pull_request` is
    /// confirmed on every call, never re-run after a dispatch, and never
    /// takes over another tool's name.
    #[test]
    fn the_cloud_pull_request_is_confirmed_on_every_call() {
        let catalog = SensitiveToolCatalog::default()
            .with_workspace_command()
            .expect("workspace command")
            .with_workspace_pull_request()
            .expect("pull request");
        assert!(catalog.tool_names().any(|name| name == "open_pull_request"));
        assert!(
            !catalog.tool_names().any(|name| name == "run_command"),
            "the command stays conditional"
        );
        assert_eq!(
            catalog.reruns_after_dispatch("open_pull_request"),
            Some(false)
        );
        let policy = catalog.policy_for("open_pull_request").expect("policy");
        assert_eq!(policy.action_name(), "open_pull_request");
        assert_eq!(catalog.reruns_after_dispatch("git_push"), Some(false));
        assert_eq!(
            catalog
                .policy_for("git_push")
                .expect("policy")
                .action_name(),
            "git_push"
        );
        assert!(catalog.with_workspace_pull_request().is_err());
        assert!(
            SensitiveToolCatalog::default()
                .with_other_tool("kit", "git_push", false)
                .with_workspace_pull_request()
                .is_err()
        );
        assert!(
            SensitiveToolCatalog::default()
                .with_other_tool("kit", "open_pull_request", false)
                .with_workspace_pull_request()
                .is_err()
        );
    }

    /// ADR-0045: the workspace `git_push` and `open_pull_request` are added
    /// after the grant is applied; a grant that names them as
    /// `workspace/<tool>` still approves them, and one that does not leaves
    /// them paused.
    #[test]
    fn a_grant_applied_before_the_workspace_tools_approves_them() {
        let grant = UnattendedGrant::fixture(&[("workspace", "git_push")], false);
        let catalog = SensitiveToolCatalog::default()
            .with_unattended_grant(Some(&grant))
            .with_workspace_pull_request()
            .expect("pull request");
        let granted = catalog.granted_for("git_push").expect("git_push granted");
        assert_eq!(
            granted,
            &GrantedApproval::new(Arc::clone(grant.grant_id()), "workspace", "git_push")
        );
        assert!(catalog.granted_for("open_pull_request").is_none());
        assert!(catalog.policy_for("open_pull_request").is_some());

        let other = UnattendedGrant::fixture(&[("github", "open_pull_request")], false);
        let catalog = SensitiveToolCatalog::default()
            .with_unattended_grant(Some(&other))
            .with_workspace_pull_request()
            .expect("pull request");
        assert!(catalog.granted_for("open_pull_request").is_none());
        assert!(
            SensitiveToolCatalog::default()
                .with_workspace_pull_request()
                .expect("pull request")
                .granted_for("git_push")
                .is_none()
        );
    }

    /// #1321 code review round 3: a sensitive and a non-sensitive tool behind one
    /// identity (two kinds sharing a toolkit name) bind; the name stays confirmed
    /// and is never re-run after a dispatch.
    #[tokio::test]
    async fn a_sensitive_and_a_plain_tool_sharing_an_identity_bind_conservatively() {
        let policy = policy(json!({"sensitive_tools": {"mcp": ["lookup"]}}));
        let mut catalog = SensitiveToolCatalog::default();
        catalog
            .insert_scoped(
                "kit",
                "lookup",
                SensitiveToolEntry {
                    policy: policy
                        .sensitive_tool("mcp", "kit", "lookup")
                        .expect("sensitive fixture policy"),
                    read_only: true,
                    conditional: false,
                    granted: None,
                },
            )
            .expect("sensitive tool");
        catalog
            .insert_other("kit", "lookup", true)
            .expect("plain tool");
        catalog.rebuild_unqualified_provider_entries();
        let tool: Arc<dyn Tool> = Arc::new(FunctionTool::new(
            "lookup",
            "fixture",
            |_context, _arguments| async { Ok(json!({})) },
        ));
        let binding = bind_toolsets(
            vec![Arc::new(BasicToolset::new("kit", vec![tool])) as Arc<dyn Toolset>],
            &BTreeSet::new(),
            "shared_identity_test",
        )
        .await
        .expect("provider binding");
        let catalog = catalog
            .bind_provider_names(&binding)
            .expect("a shared identity binds");
        assert!(catalog.policy_for("lookup").is_some(), "still confirmed");
        assert_eq!(catalog.reruns_after_dispatch("lookup"), Some(false));
    }

    /// #1321 code review round 3: a non-sensitive tool listed twice (or two kinds
    /// sharing a toolkit name) is ambiguous, not a configuration error.
    #[test]
    fn a_duplicate_non_sensitive_tool_is_ambiguous_not_fatal() {
        let mut catalog = SensitiveToolCatalog::default()
            .with_other_tool("kit", "search", true)
            .with_other_tool("kit", "search", true);
        assert_eq!(catalog.reruns_after_dispatch("search"), None);
        let other = SensitiveToolCatalog::default().with_other_tool("kit", "lookup", true);
        catalog
            .merge(SensitiveToolCatalog::default().with_other_tool("kit", "lookup", true))
            .expect("first kind");
        catalog
            .merge(other)
            .expect("a second kind with the same toolkit name");
        assert_eq!(catalog.reruns_after_dispatch("lookup"), None);
    }

    /// #1321 review round 2 item 6 (budget): enumerating N tools derives the
    /// unqualified names once, not once per tool.
    #[tokio::test]
    async fn enumeration_rebuilds_the_unqualified_names_once() {
        const TOOLS: usize = 256;
        let policy = policy(json!({"sensitive_tools": {"mcp": ["tool_0"]}}));
        let version = json!({
            "tools": [{"id": "00000000-0000-0000-0000-000000000001", "type": "mcp", "toolkit_name": "kit", "settings": {}}]
        });
        let snapshot =
            FrozenToolSnapshot::from_version_details(version.as_object().expect("version object"))
                .expect("frozen tools")
                .apply_policy(policy.as_ref());
        let tools = (0..TOOLS)
            .map(|index| {
                Arc::new(FunctionTool::new(
                    format!("tool_{index}"),
                    "fixture",
                    |_context, _arguments| async { Ok(json!({})) },
                )) as Arc<dyn Tool>
            })
            .collect();
        let toolsets = vec![Arc::new(BasicToolset::new("kit", tools)) as Arc<dyn Toolset>];
        let catalog =
            sensitive_tools_for_kind(&snapshot, FrozenToolKind::Mcp, &toolsets, policy.as_ref())
                .await
                .expect("catalog");
        assert_eq!(catalog.rebuilds, 1);
        assert!(catalog.policy_for("tool_0").is_some());
        assert_eq!(catalog.other_tools.len(), TOOLS - 1);
    }

    #[tokio::test]
    async fn omitted_unsupported_toolkit_does_not_shift_sensitive_identity() {
        let policy = policy(json!({
            "sensitive_tools": {
                "artifact": ["lookup"],
                "github": ["lookup"]
            }
        }));
        let version = json!({
            "tools": [
                {"id": "00000000-0000-0000-0000-000000000001", "type": "artifact", "toolkit_name": "attachments", "settings": {}},
                {"id": "00000000-0000-0000-0000-000000000002", "type": "github", "toolkit_name": "repository", "settings": {}}
            ]
        });
        let snapshot =
            FrozenToolSnapshot::from_version_details(version.as_object().expect("version object"))
                .expect("frozen tools")
                .apply_policy(policy.as_ref());
        let tool: Arc<dyn Tool> = Arc::new(FunctionTool::new(
            "lookup",
            "Read one exact source",
            |_context, _arguments| async { Ok(json!({})) },
        ));
        let toolsets =
            vec![Arc::new(BasicToolset::new("repository", vec![tool])) as Arc<dyn Toolset>];

        let catalog = sensitive_tools_for_kind(
            &snapshot,
            FrozenToolKind::Configured,
            &toolsets,
            policy.as_ref(),
        )
        .await
        .expect("omitted unsupported toolkit");

        assert!(catalog.policy_for_scoped("attachments", "lookup").is_none());
        assert!(catalog.policy_for_scoped("repository", "lookup").is_some());
    }

    #[test]
    fn guardrails_policy_preserves_deployment_db_egress_permits() {
        let permits = Arc::new(
            elitea_agent_runtime::toolkits::DbEgressAllowlist::parse_csv("10.0.1.5:5432")
                .expect("db allowlist")
                .private_permits(),
        );
        let fallback = Arc::new(
            policy(json!({}))
                .as_ref()
                .clone()
                .with_db_egress_permits(Arc::clone(&permits)),
        );
        let guardrails = json!({ "blocked_toolkits": ["github"] });
        let built = policy_for_guardrails(
            guardrails.as_object(),
            &fallback,
            &elitea_agent_runtime::egress::RunEgress::open(),
            &elitea_agent_runtime::approval_policy::ApprovalPolicy::none(),
            &elitea_agent_runtime::run_caps::RunCapsMeter::unlimited(),
            &elitea_agent_runtime::preamble::ContentControls::worker_default(),
        )
        .expect("guardrails policy");
        let ip: std::net::IpAddr = "10.0.1.5".parse().expect("ip");
        assert!(built.db_egress_permits().admits(ip, 5432));
        assert!(!built.db_egress_permits().admits(ip, 3306));
    }

    /// The shipped default's policy of `tool` of the toolkit `kit` of `family`.
    fn shipped_policy(family: &str, tool: &str) -> SensitiveToolPolicy {
        let shipped: Value = serde_json::from_str(include_str!(
            "../../../../deploy/runtime/worker-toolkit-security.json"
        ))
        .expect("the shipped toolkit-security document is JSON");
        ToolAdmissionPolicy::from_runtime_config(shipped.as_object().expect("a document object"))
            .expect("the shipped document is a valid policy")
            .sensitive_tool(family, "kit", tool)
            .expect("the tool needs approval by default")
    }

    /// A catalog that resolves the targets of the GitHub toolkit `kit`.
    fn github_targets(settings: &Value) -> SensitiveToolCatalog {
        let targets = elitea_agent_runtime::toolkits::CallTargets::for_toolkit(
            "github",
            settings.as_object().expect("settings object"),
        )
        .expect("github has targets");
        SensitiveToolCatalog::default().with_call_targets(std::collections::BTreeMap::from([(
            Box::from("kit"),
            targets,
        )]))
    }

    #[test]
    fn the_card_names_the_default_target_when_the_call_names_none() {
        let catalog = github_targets(&json!({"repository": "acme/widgets"}));
        let policy = shipped_policy("github", "remove_index");
        assert_eq!(
            catalog.resolved_target(&policy, &json!({})).as_deref(),
            Some("github: acme/widgets")
        );
    }

    #[test]
    fn the_card_names_the_target_the_call_names() {
        let catalog = github_targets(&json!({"repository": "acme/widgets"}));
        let policy = shipped_policy("github", "remove_index");
        assert_eq!(
            catalog
                .resolved_target(&policy, &json!({"repo_name": "acme/other"}))
                .as_deref(),
            Some("github: acme/other")
        );
    }

    #[test]
    fn with_a_list_of_several_targets_the_card_names_the_one_of_the_call() {
        let catalog = github_targets(&json!({
            "repository": "acme/widgets",
            "allowed_targets": ["acme/widgets", "acme/other"]
        }));
        let policy = shipped_policy("github", "remove_index");
        assert_eq!(
            catalog
                .resolved_target(&policy, &json!({"repo_name": "acme/other"}))
                .as_deref(),
            Some("github: acme/other")
        );
        assert_eq!(
            catalog.resolved_target(&policy, &json!({})).as_deref(),
            Some("github: acme/widgets"),
            "a call that names none goes to the default of the toolkit"
        );
    }

    #[test]
    fn a_toolkit_without_targets_shows_no_target() {
        let policy = shipped_policy("jira", "delete_file");
        // No resolver at all, and a catalog whose resolvers are of other toolkits.
        assert_eq!(
            SensitiveToolCatalog::default().resolved_target(&policy, &json!({})),
            None
        );
        let catalog = github_targets(&json!({"repository": "acme/widgets"}));
        assert_eq!(catalog.resolved_target(&policy, &json!({})), None);
    }

    #[test]
    fn a_toolkit_of_another_type_with_the_same_name_shows_no_target() {
        // The resolver is the GitHub toolkit `kit`; an MCP server and a Jira
        // toolkit are also called `kit`, and their calls get no target.
        let catalog = github_targets(&json!({"repository": "acme/widgets"}));
        let mcp = shipped_policy("mcp", "delete_file");
        assert_eq!(catalog.resolved_target(&mcp, &json!({})), None);
        let jira = shipped_policy("jira", "delete_file");
        assert_eq!(catalog.resolved_target(&jira, &json!({})), None);
        let github = shipped_policy("github", "remove_index");
        assert_eq!(
            catalog.resolved_target(&github, &json!({})).as_deref(),
            Some("github: acme/widgets")
        );
    }

    /// The policy of `tool` of the toolkit `kit` of `family`, with `tool`
    /// marked sensitive for every family.
    fn marked_policy(family: &str, tool: &str) -> SensitiveToolPolicy {
        policy(json!({"sensitive_tools": {"*": [tool]}}))
            .sensitive_tool(family, "kit", tool)
            .expect("the tool is marked sensitive")
    }

    /// A catalog that resolves the targets of the toolkit `kit` of `family`.
    fn family_targets(family: &str, settings: &Value) -> SensitiveToolCatalog {
        let targets = elitea_agent_runtime::toolkits::CallTargets::for_toolkit(
            family,
            settings.as_object().expect("settings object"),
        )
        .expect("the family has targets");
        SensitiveToolCatalog::default().with_call_targets(std::collections::BTreeMap::from([(
            Box::from("kit"),
            targets,
        )]))
    }

    #[test]
    fn the_card_reads_the_rule_of_the_tool_by_its_bare_name() {
        // The list tool of each family acts on no target, and the rule is
        // read by the tool's own name: the action name is "kit.<tool>".
        // `(family, settings, tool that names a target, list tool)`.
        let families = [
            (
                "github",
                json!({"repository": "acme/widgets"}),
                "list_branches_in_repo",
                "list_repositories",
            ),
            (
                "bitbucket",
                json!({"project": "PRJ", "repository": "app"}),
                "list_branches",
                "list_repositories",
            ),
            (
                "ado_repos",
                json!({"project": "Proj", "repository_id": "Repo"}),
                "list_branches_in_repo",
                "list_repositories",
            ),
            (
                "ado_boards",
                json!({"project": "Proj"}),
                "search_work_items",
                "list_projects",
            ),
            (
                "qtest",
                json!({"qtest_project_id": 7}),
                "find_test_cases_by_requirement_id",
                "list_projects",
            ),
        ];
        for (family, settings, tool, list_tool) in families {
            let catalog = family_targets(family, &settings);
            let shown = catalog.resolved_target(&marked_policy(family, tool), &json!({}));
            assert!(
                shown.is_some_and(|text| text.starts_with(&format!("{family}: "))),
                "{family}: a tool that acts on the default target shows it"
            );
            assert_eq!(
                catalog.resolved_target(&marked_policy(family, list_tool), &json!({})),
                None,
                "{family}: {list_tool} acts on no target"
            );
        }
    }

    #[test]
    fn a_github_tool_that_acts_on_no_repository_shows_no_target() {
        let catalog = family_targets("github", &json!({"repository": "acme/widgets"}));
        assert_eq!(
            catalog.resolved_target(&marked_policy("github", "get_me"), &json!({})),
            None
        );
        // A code search that names its own scope is judged by the scope.
        assert_eq!(
            catalog.resolved_target(
                &marked_policy("github", "search_code"),
                &json!({"query": "fn main repo:acme/other"})
            ),
            None
        );
    }

    #[test]
    fn a_github_tool_that_names_its_target_in_another_field_shows_that_one() {
        let catalog = family_targets("github", &json!({"repository": "acme/widgets"}));
        assert_eq!(
            catalog
                .resolved_target(
                    &marked_policy("github", "create_issue_on_project"),
                    &json!({"board_repo": "acme/board"})
                )
                .as_deref(),
            Some("github: acme/board")
        );
        assert_eq!(
            catalog
                .resolved_target(
                    &marked_policy("github", "wait_for_ci"),
                    &json!({"repository": "acme/ci"})
                )
                .as_deref(),
            Some("github: acme/ci")
        );
    }

    #[test]
    fn a_toolkit_name_with_a_dot_does_not_change_the_rule_of_the_tool() {
        let targets = elitea_agent_runtime::toolkits::CallTargets::for_toolkit(
            "github",
            json!({"repository": "acme/widgets"})
                .as_object()
                .expect("settings object"),
        )
        .expect("github has targets");
        let catalog =
            SensitiveToolCatalog::default().with_call_targets(std::collections::BTreeMap::from([
                (Box::from("kit.get"), targets),
            ]));
        let marked = policy(json!({"sensitive_tools": {"*": ["get_me", "list_branches_in_repo"]}}));
        let get_me = marked
            .sensitive_tool("github", "kit.get", "get_me")
            .expect("marked");
        assert_eq!(get_me.tool_name(), "get_me");
        assert_eq!(catalog.resolved_target(&get_me, &json!({})), None);
        let branches = marked
            .sensitive_tool("github", "kit.get", "list_branches_in_repo")
            .expect("marked");
        assert_eq!(
            catalog.resolved_target(&branches, &json!({})).as_deref(),
            Some("github: acme/widgets")
        );
    }

    #[test]
    fn a_target_the_guard_refuses_is_not_shown() {
        let catalog = github_targets(&json!({
            "repository": "acme/widgets",
            "allowed_targets": ["acme/widgets"]
        }));
        let policy = shipped_policy("github", "remove_index");
        assert_eq!(
            catalog.resolved_target(&policy, &json!({"repo_name": "evil/repo"})),
            None,
            "the guard refuses the call; the card is a record, never a permission"
        );
    }
}

#[cfg(test)]
#[path = "discovery_floor_coverage_tests.rs"]
mod discovery_floor_coverage_tests;
