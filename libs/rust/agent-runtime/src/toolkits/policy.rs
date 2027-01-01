use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet};
use std::fmt;
use std::sync::Arc;

use elitea_object_ids::ApplicationVersionId;
use serde_json::{Map, Value};

use crate::approval_policy::{ApprovalPolicy, ApprovalRule};
use crate::call_clearance::{AttachedCheck, CallClearanceCheck};
use crate::discovery_floor::{pipeline_node_asks_as, platform_tool_asks_as, toolkit_tool_asks_as};
use crate::egress::{PermitSet, RunEgress};
use crate::preamble::ContentControls;
use crate::run_caps::RunCapsMeter;
use crate::security_signals::{DeniedControl, SecuritySignalSink};
use crate::tool_category::{ToolCategory, tool_category};

const MAX_POLICY_IDENTIFIERS: usize = 16_384;
const MAX_POLICY_IDENTIFIER_BYTES: usize = 1_024;
const MAX_POLICY_COMPANY_BYTES: usize = 1_024;
const MAX_POLICY_TEMPLATE_BYTES: usize = 8 * 1_024;
const MAX_POLICY_MESSAGE_BYTES: usize = 16 * 1_024;
const DEFAULT_COMPANY_NAME: &str = "Your organization";
const DEFAULT_MESSAGE_TEMPLATE: &str =
    "{company_name} requires approval before running the sensitive action '{action_name}'.";

/// Stable result of evaluating one toolkit or concrete tool.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum ToolAdmissionDecision {
    Allowed,
    BlockedToolkit,
    BlockedTool,
    /// An administrator suspended the toolkit type (ADR-0041 decision 1, the
    /// `toolkit_type` kill switch scope). It refuses like a blocked toolkit,
    /// and the call-time refusal names `execution_suspended`.
    SuspendedToolkit,
}

/// Stable, data-free configuration failure for one policy generation.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum ToolAdmissionPolicyErrorCode {
    InvalidConfiguration,
    ResourceExhausted,
}

/// An over-limit immutable toolkit policy.
pub struct ToolAdmissionPolicyError {
    code: ToolAdmissionPolicyErrorCode,
}

impl ToolAdmissionPolicyError {
    #[must_use]
    pub const fn code(&self) -> ToolAdmissionPolicyErrorCode {
        self.code
    }
}

impl fmt::Debug for ToolAdmissionPolicyError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("ToolAdmissionPolicyError")
            .field("code", &self.code)
            .finish_non_exhaustive()
    }
}

impl fmt::Display for ToolAdmissionPolicyError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str(match self.code {
            ToolAdmissionPolicyErrorCode::InvalidConfiguration => {
                "the toolkit security policy is malformed"
            }
            ToolAdmissionPolicyErrorCode::ResourceExhausted => {
                "the toolkit admission policy exceeds its approved limit"
            }
        })
    }
}

impl std::error::Error for ToolAdmissionPolicyError {}

/// One immutable generation of platform toolkit restrictions.
///
/// The outer worker runtime may replace an `Arc<ToolAdmissionPolicy>` when its
/// trusted deployment configuration changes. An in-flight invocation retains
/// the exact generation it admitted, avoiding mutable process-global policy.
///
/// It also carries the run's public egress policy and ledger
/// ([`crate::egress::RunEgress`], #1490): every tool the policy admits runs
/// under it, and every client a family builds while materializing under this
/// policy is bound to it. Open unless the host lends one.
///
/// It also carries the run's approval policy ([`ApprovalPolicy`], ADR-0041
/// decision 5): a tool whose category the policy names for the run's tier is
/// sensitive like a tool the platform's sensitive tools name. None unless the
/// host lends one.
///
/// It also carries the run's content controls ([`ContentControls`], ADR-0043
/// decisions 3 and 4): every outbound tool it admits writes the disclosure
/// marker, every result it returns counts as an untrusted read, and a
/// `delete`, `external_send` or `payment` tool is a conditional approval
/// candidate under the "read untrusted, then act" rule. The worker defaults
/// unless the host lends the run's.
///
/// It also carries the discovery floor ([`crate::discovery_floor`]): in a run
/// Auto-discovery started, every tool that is not a declared `read` tool is
/// sensitive, whatever the approval policy says. Off unless the host sets it.
#[derive(Clone)]
pub struct ToolAdmissionPolicy {
    blocked_toolkits: HashSet<Box<str>>,
    /// Toolkit types under an active `toolkit_type` suspension, canonical
    /// keys. Main writes them into the run's frozen `toolkit_guardrails`
    /// (`suspended_toolkit_types`) at admission.
    suspended_toolkits: HashSet<Box<str>>,
    blocked_tools: HashMap<Box<str>, HashSet<Box<str>>>,
    sensitive_tools: HashMap<Box<str>, HashSet<Box<str>>>,
    sensitive_company_name: Box<str>,
    sensitive_message_template: Box<str>,
    egress: Arc<RunEgress>,
    db_egress_permits: Arc<PermitSet>,
    approval: Arc<ApprovalPolicy>,
    run_caps: Arc<RunCapsMeter>,
    content: Arc<ContentControls>,
    /// The run's security signal sink (ADR-0058 E3.14): every tool call the
    /// policy admits runs inside its scope. None when the host lent none:
    /// the run's sink in scope is used then.
    signals: Option<Arc<dyn SecuritySignalSink>>,
    discovery_floor: DiscoveryFloorScope,
    /// The toolkits of this run, by name, whose calls are under the floor
    /// although the run is not: Auto-discovery attached them to the chat.
    floored_toolkits: Arc<BTreeSet<Box<str>>>,
    /// Who answers a call under the floor before the person is asked
    /// ([`crate::call_clearance`]).
    clearance: Option<Arc<dyn CallClearanceCheck>>,
}

/// Which calls the discovery floor covers. It only ever widens.
#[derive(Clone, Copy, Debug, Default, Eq, PartialEq)]
enum DiscoveryFloorScope {
    #[default]
    Off,
    /// The runs this run starts, not the run's own tools: a person attached
    /// those.
    StartedRuns,
    /// This run and everything it starts.
    Run,
}

/// Model/UI-safe presentation for one sensitive concrete tool.
///
/// This value deliberately contains no raw arguments, secret, endpoint, or
/// approval identity. The call-bound interrupt owner adds those identities
/// only after the model emits one concrete function call.
#[derive(Clone, Eq, PartialEq)]
pub struct SensitiveToolPolicy {
    toolkit_type: Box<str>,
    toolkit_name: Box<str>,
    action_name: Box<str>,
    /// The tool's own name, as the toolkit names it. `action_name` is
    /// `<toolkit>.<tool>` for the person who reads it, and a toolkit name may
    /// hold a dot: a rule that depends on the tool reads this field.
    tool_name: Box<str>,
    policy_message: Box<str>,
    rule: ApprovalRule,
    /// The run that asks is under the discovery floor. A property of the
    /// question, not of its rule: the platform and the policy rule name a
    /// tool first, and the floor holds for that tool too.
    discovery_floor: bool,
    /// Who answers the call before the person is asked. Only a question under
    /// the floor has one.
    clearance: Option<AttachedCheck>,
    /// The tool belongs to the platform and not to a toolkit.
    platform_tool: bool,
}

impl SensitiveToolPolicy {
    #[must_use]
    pub const fn toolkit_type(&self) -> &str {
        &self.toolkit_type
    }

    #[must_use]
    pub const fn toolkit_name(&self) -> &str {
        &self.toolkit_name
    }

    #[must_use]
    pub const fn action_name(&self) -> &str {
        &self.action_name
    }

    /// The tool's own name, with no toolkit in front of it.
    #[must_use]
    pub const fn tool_name(&self) -> &str {
        &self.tool_name
    }

    #[must_use]
    pub const fn policy_message(&self) -> &str {
        &self.policy_message
    }

    /// The rule that makes the tool sensitive (ADR-0041 decision 5). The
    /// interrupt payload carries it as `approval_rule`.
    #[must_use]
    pub const fn rule(&self) -> ApprovalRule {
        self.rule
    }

    /// Whether only a person may answer this question, because the run is
    /// under the discovery floor ([`crate::discovery_floor`]): no saved grant
    /// lifts it, whichever [`Self::rule`] it names.
    #[must_use]
    pub const fn under_discovery_floor(&self) -> bool {
        self.discovery_floor
    }

    /// The check that answers a call of this tool before the person is asked
    /// ([`crate::call_clearance`]). `None`: the person is asked every time.
    #[must_use]
    pub fn clearance(&self) -> Option<&Arc<dyn CallClearanceCheck>> {
        self.clearance.as_ref().map(|check| &check.0)
    }

    /// The tool belongs to the platform and not to a toolkit.
    #[must_use]
    pub const fn is_platform_tool(&self) -> bool {
        self.platform_tool
    }

    /// A rule beside the floor asks for this tool: no answer that a person
    /// gave for the chat lifts that.
    #[must_use]
    pub const fn always_asks(&self) -> bool {
        !matches!(self.rule, ApprovalRule::DiscoveryFloor { .. })
    }

    /// The question exists only for the check: the tool is a declared read,
    /// which asks when the platform says so, for example for the use of a
    /// personal sign-in.
    #[must_use]
    pub const fn is_checked_read(&self) -> bool {
        matches!(
            self.rule,
            ApprovalRule::DiscoveryFloor {
                category: ToolCategory::Read
            }
        )
    }

    /// This question asked in a run under the discovery floor. There is no
    /// way back.
    #[must_use]
    pub const fn with_discovery_floor(mut self) -> Self {
        self.discovery_floor = true;
        self
    }

    /// The cloud workspace's `run_command` when its command is destructive
    /// or escaping (ADR-0034 decision 9, ADR-0029 addendum item 3): asked
    /// as a server HITL interrupt before it runs.
    #[must_use]
    pub fn workspace_command() -> Self {
        Self {
            toolkit_type: "local".into(),
            toolkit_name: "local".into(),
            action_name: "run_command".into(),
            tool_name: "run_command".into(),
            policy_message: "This command is destructive or reaches outside the workspace (a recursive delete, a history rewrite or push, a publish, privilege, or a write outside the workspace). Approve it to run it in the cloud workspace.".into(),
            rule: ApprovalRule::Builtin,
            discovery_floor: false,
            clearance: None,
            platform_tool: false,
        }
    }

    /// The cloud executor's `open_pull_request` (ADR-0034 decision 10,
    /// amendment 2026-10-26): it pushes a new branch and opens a pull (merge)
    /// request on the user's forge, so it is asked as a server HITL interrupt
    /// on every call unless the policy lets them open without an approval.
    #[must_use]
    pub fn workspace_pull_request() -> Self {
        Self {
            toolkit_type: "forge".into(),
            toolkit_name: "workspace".into(),
            action_name: "open_pull_request".into(),
            tool_name: "open_pull_request".into(),
            policy_message: "The agent wants to push a new branch with this thread's commits to the folder's GitHub or GitLab repository and open a pull request (a merge request on GitLab). Approve it to push and open it.".into(),
            rule: ApprovalRule::Builtin,
            discovery_floor: false,
            clearance: None,
            platform_tool: false,
        }
    }

    /// The cloud executor's `git_push` (same amendment): a new branch on the
    /// user's forge, asked like `open_pull_request`.
    #[must_use]
    pub fn workspace_git_push() -> Self {
        Self {
            toolkit_type: "forge".into(),
            toolkit_name: "workspace".into(),
            action_name: "git_push".into(),
            tool_name: "git_push".into(),
            policy_message: "The agent wants to push this thread's commits to the folder's GitHub or GitLab repository as a new branch. Nothing existing is overwritten. Approve it to push.".into(),
            rule: ApprovalRule::Builtin,
            discovery_floor: false,
            clearance: None,
            platform_tool: false,
        }
    }
}

impl SensitiveToolPolicy {
    /// One cloud browser tool (ADR-0049 decision 3) when its call is a
    /// submit, an upload, a consequential or a payment control, or a call of
    /// a category the run's approval policy names: asked as a server HITL
    /// interrupt before it runs. `toolkit_name` is the run's browser toolkit.
    #[must_use]
    pub fn browser_act(toolkit_name: &str, tool_name: &str) -> Self {
        Self {
            toolkit_type: "browser".into(),
            toolkit_name: toolkit_name.into(),
            action_name: tool_name.into(),
            tool_name: tool_name.into(),
            policy_message: "The agent wants the cloud browser to submit a form, upload a file, or use a control that sends, deletes, signs, buys or pays on the page it shows. Approve it to let the browser do it.".into(),
            rule: ApprovalRule::Builtin,
            discovery_floor: false,
            clearance: None,
            platform_tool: false,
        }
    }

    /// Conditional HITL confirmation for executing a script belonging to an
    /// untrusted cross-project skill package.
    #[must_use]
    pub fn untrusted_skill_script() -> Self {
        Self {
            toolkit_type: "skill".into(),
            toolkit_name: "elitea_skills_runtime".into(),
            action_name: "run_skill_script".into(),
            tool_name: "run_skill_script".into(),
            policy_message: "The agent wants to execute a Python script from an untrusted cross-project skill in an air-gapped sandbox. Review the skill publisher, script path, SHA-256 digest, and input artifacts before approving.".into(),
            rule: ApprovalRule::Builtin,
            discovery_floor: false,
            clearance: None,
            platform_tool: false,
        }
    }
}

impl ToolAdmissionPolicy {
    /// Normalize one trusted deployment configuration.
    ///
    /// Separator-only entries are ignored to match the current SDK. Duplicate
    /// canonical entries collapse without changing membership semantics.
    pub fn new(
        blocked_toolkits: &[String],
        blocked_tools: &BTreeMap<String, Vec<String>>,
    ) -> Result<Self, ToolAdmissionPolicyError> {
        Self::from_parts(
            blocked_toolkits,
            blocked_tools,
            &BTreeMap::new(),
            None,
            None,
        )
    }

    /// Parse the exact operator-owned `toolkit_security` dictionary.
    ///
    /// The worker service may atomically swap the resulting `Arc` when Main's
    /// runtime/admin configuration changes. This parser never reads ambient
    /// process variables, so one invocation cannot observe two generations.
    pub fn from_runtime_config(
        runtime: &Map<String, Value>,
    ) -> Result<Self, ToolAdmissionPolicyError> {
        let Some(security) = runtime.get("toolkit_security") else {
            return Self::new(&[], &BTreeMap::new());
        };
        let security = security.as_object().ok_or_else(invalid_configuration)?;
        if security.keys().any(|key| {
            !matches!(
                key.as_str(),
                "blocked_toolkits"
                    | "blocked_tools"
                    | "sensitive_tools"
                    | "sensitive_action_company_name"
                    | "sensitive_action_message_template"
                    | "suspended_toolkit_types"
            )
        }) {
            return Err(invalid_configuration());
        }
        let blocked_toolkits = parse_string_array(security.get("blocked_toolkits"))?;
        let suspended_toolkits = parse_string_array(security.get("suspended_toolkit_types"))?;
        let blocked_tools = parse_tool_map(security.get("blocked_tools"))?;
        let sensitive_tools = parse_tool_map(security.get("sensitive_tools"))?;
        let company_name = optional_policy_text(
            security.get("sensitive_action_company_name"),
            MAX_POLICY_COMPANY_BYTES,
        )?;
        let message_template = optional_policy_text(
            security.get("sensitive_action_message_template"),
            MAX_POLICY_TEMPLATE_BYTES,
        )?;
        let mut policy = Self::from_parts(
            &blocked_toolkits,
            &blocked_tools,
            &sensitive_tools,
            company_name,
            message_template,
        )?;
        policy.suspend_toolkits(&suspended_toolkits)?;
        Ok(policy)
    }

    /// Add toolkit types under an active suspension. The same canonical
    /// matching as `blocked_toolkits`, and the same identifier budget.
    ///
    /// # Errors
    ///
    /// Returns resource exhaustion for an over-limit list or identifier.
    pub fn suspend_toolkits(
        &mut self,
        toolkit_types: &[String],
    ) -> Result<(), ToolAdmissionPolicyError> {
        if toolkit_types.len() > MAX_POLICY_IDENTIFIERS {
            return Err(resource_exhausted());
        }
        for toolkit in toolkit_types {
            if let Some(key) = canonical_key(toolkit)? {
                self.suspended_toolkits.insert(key);
            }
        }
        Ok(())
    }

    fn from_parts(
        blocked_toolkits: &[String],
        blocked_tools: &BTreeMap<String, Vec<String>>,
        sensitive_tools: &BTreeMap<String, Vec<String>>,
        company_name: Option<&str>,
        message_template: Option<&str>,
    ) -> Result<Self, ToolAdmissionPolicyError> {
        validate_policy_size(blocked_toolkits, blocked_tools, sensitive_tools)?;

        let mut normalized_toolkits = HashSet::with_capacity(blocked_toolkits.len());
        for toolkit in blocked_toolkits {
            if let Some(key) = canonical_key(toolkit)? {
                normalized_toolkits.insert(key);
            }
        }

        let normalized_tools = normalize_tool_map(blocked_tools)?;
        let normalized_sensitive = normalize_tool_map(sensitive_tools)?;
        Ok(Self {
            blocked_toolkits: normalized_toolkits,
            suspended_toolkits: HashSet::new(),
            blocked_tools: normalized_tools,
            sensitive_tools: normalized_sensitive,
            sensitive_company_name: company_name
                .filter(|value| !value.trim().is_empty())
                .unwrap_or(DEFAULT_COMPANY_NAME)
                .into(),
            sensitive_message_template: message_template
                .filter(|value| !value.trim().is_empty())
                .unwrap_or(DEFAULT_MESSAGE_TEMPLATE)
                .into(),
            egress: RunEgress::open(),
            db_egress_permits: Arc::new(PermitSet::default()),
            approval: ApprovalPolicy::none(),
            run_caps: RunCapsMeter::unlimited(),
            content: ContentControls::worker_default(),
            signals: None,
            discovery_floor: DiscoveryFloorScope::Off,
            floored_toolkits: Arc::default(),
            clearance: None,
        })
    }

    /// This generation bound to one run's public egress policy (#1490).
    #[must_use]
    pub fn with_egress(mut self, egress: Arc<RunEgress>) -> Self {
        self.egress = egress;
        self
    }

    /// The run's public egress policy and ledger.
    #[must_use]
    pub const fn egress(&self) -> &Arc<RunEgress> {
        &self.egress
    }

    /// This generation bound to the deployment's private database egress
    /// permits (`ELITEA_DB_EGRESS_ALLOWLIST`). Empty by default: private
    /// database addresses are refused until an operator allowlist names them.
    #[must_use]
    pub fn with_db_egress_permits(mut self, permits: Arc<PermitSet>) -> Self {
        self.db_egress_permits = permits;
        self
    }

    /// The deployment's private database egress permits.
    #[must_use]
    pub const fn db_egress_permits(&self) -> &Arc<PermitSet> {
        &self.db_egress_permits
    }

    /// This generation bound to one run's approval policy (ADR-0041
    /// decision 5). The policy only adds sensitive tools: a tool the
    /// platform's sensitive tools name stays sensitive.
    #[must_use]
    pub fn with_approval_policy(mut self, approval: Arc<ApprovalPolicy>) -> Self {
        self.approval = approval;
        self
    }

    /// The run's approval policy.
    #[must_use]
    pub const fn approval_policy(&self) -> &Arc<ApprovalPolicy> {
        &self.approval
    }

    /// This generation bound to one run's caps meter (ADR-0041 decision 3):
    /// every tool call it admits is counted against the run's caps. No cap
    /// unless the host lends a meter.
    #[must_use]
    pub fn with_run_caps(mut self, run_caps: Arc<RunCapsMeter>) -> Self {
        self.run_caps = run_caps;
        self
    }

    /// The run's caps meter.
    #[must_use]
    pub const fn run_caps(&self) -> &Arc<RunCapsMeter> {
        &self.run_caps
    }

    /// This generation bound to one run's content controls (ADR-0043
    /// decisions 3 and 4): the disclosure marker its outbound tools write,
    /// the preamble its agents get, and the run's untrusted reads. The
    /// worker defaults unless the host lends the run's.
    #[must_use]
    pub fn with_content_controls(mut self, content: Arc<ContentControls>) -> Self {
        self.content = content;
        self
    }

    /// The run's content controls.
    #[must_use]
    pub const fn content_controls(&self) -> &Arc<ContentControls> {
        &self.content
    }

    /// This generation under the discovery floor ([`crate::discovery_floor`]).
    /// There is no way back: nothing takes the floor off a policy.
    #[must_use]
    pub const fn with_discovery_floor(mut self) -> Self {
        self.discovery_floor = DiscoveryFloorScope::Run;
        self
    }

    /// This generation for a run whose Auto-discovery is governed: the tools
    /// a person attached to it are judged as before, and everything it starts
    /// is under the floor ([`Self::for_started_run`]).
    #[must_use]
    pub const fn with_discovery_floor_for_started_runs(mut self) -> Self {
        if matches!(self.discovery_floor, DiscoveryFloorScope::Off) {
            self.discovery_floor = DiscoveryFloorScope::StartedRuns;
        }
        self
    }

    /// The policy of a run that a run under `policy` starts: under the floor
    /// when `policy` carries it in either form.
    #[must_use]
    pub fn for_started_run(policy: &Arc<Self>) -> Arc<Self> {
        match policy.discovery_floor {
            DiscoveryFloorScope::StartedRuns => {
                Arc::new(policy.as_ref().clone().with_discovery_floor())
            }
            DiscoveryFloorScope::Off | DiscoveryFloorScope::Run => Arc::clone(policy),
        }
    }

    /// Whether the tools admitted under this policy are under the floor.
    #[must_use]
    pub const fn discovery_floor(&self) -> bool {
        matches!(self.discovery_floor, DiscoveryFloorScope::Run)
    }

    /// This generation with toolkits of its own run, by name, under the floor.
    #[must_use]
    pub fn with_floored_toolkits(mut self, names: impl IntoIterator<Item = Box<str>>) -> Self {
        self.floored_toolkits = Arc::new(names.into_iter().collect());
        self
    }

    /// This generation with the check that answers each call under the floor
    /// ([`crate::call_clearance`]).
    #[must_use]
    pub fn with_call_clearance(mut self, check: Arc<dyn CallClearanceCheck>) -> Self {
        self.clearance = Some(check);
        self
    }

    /// The policy of a saved agent or pipeline that a run under `policy` has:
    /// its calls are checked as calls of that version, and the toolkits that
    /// Auto-discovery attached to the chat are not its own.
    #[must_use]
    pub fn for_agent_version(policy: &Arc<Self>, version: ApplicationVersionId) -> Arc<Self> {
        if policy.clearance.is_none() && policy.floored_toolkits.is_empty() {
            return Arc::clone(policy);
        }
        let mut own = policy.as_ref().clone();
        own.floored_toolkits = Arc::default();
        own.clearance = own.clearance.map(|check| check.for_agent_version(version));
        Arc::new(own)
    }

    /// Whether the floor covers the calls of this toolkit of the run.
    fn floor_covers(&self, toolkit_name: &str) -> bool {
        self.discovery_floor() || self.floored_toolkits.contains(toolkit_name.trim())
    }

    /// The question for a declared read under the floor, when a check is
    /// attached: the check answers it, and the person is asked only when it
    /// says so. `None` without a check, outside the floor, and for a tool that
    /// another rule names already.
    #[must_use]
    pub fn checked_read_in(
        &self,
        toolkit_type: &str,
        toolkit_name: &str,
        settings: Option<&Map<String, Value>>,
        tool_name: &str,
    ) -> Option<SensitiveToolPolicy> {
        if self.clearance.is_none()
            || !self.floor_covers(toolkit_name)
            || self
                .sensitive_tool_in(toolkit_type, toolkit_name, settings, tool_name)
                .is_some()
        {
            return None;
        }
        Some(self.sensitive_presentation(
            toolkit_type,
            toolkit_name,
            tool_name,
            ApprovalRule::DiscoveryFloor {
                category: ToolCategory::Read,
            },
        ))
    }

    /// The floor's question for a call of a platform tool, a tool that no
    /// toolkit and no MCP server binds. `None` without the floor and for a
    /// tool that runs without a question.
    #[must_use]
    pub fn floor_platform_tool(
        &self,
        toolset: &str,
        tool_name: &str,
    ) -> Option<SensitiveToolPolicy> {
        self.discovery_floor()
            .then(|| platform_tool_asks_as(toolset, tool_name))
            .flatten()
            .map(|category| {
                let mut question = self.sensitive_presentation(
                    toolset,
                    toolset,
                    tool_name,
                    ApprovalRule::DiscoveryFloor { category },
                );
                question.platform_tool = true;
                question
            })
    }

    /// The floor's question before a pipeline node of `node_type` runs.
    /// `None` without the floor and for a node type that does not ask by
    /// itself.
    #[must_use]
    pub fn floor_pipeline_node(
        &self,
        node_type: &str,
        node_id: &str,
    ) -> Option<SensitiveToolPolicy> {
        self.discovery_floor()
            .then(|| pipeline_node_asks_as(node_type))
            .flatten()
            .map(|category| {
                // A node is not a tool: a person answers it every time.
                let mut question = self.sensitive_presentation(
                    node_type,
                    "pipeline",
                    node_id,
                    ApprovalRule::DiscoveryFloor { category },
                );
                question.clearance = None;
                question
            })
    }

    /// This generation bound to one run's security signal sink (ADR-0058
    /// E3.14): every tool call it admits runs inside
    /// [`crate::security_signals::scope`], so toolkit code reaches the sink
    /// the way it reaches the egress ledger.
    #[must_use]
    pub fn with_signals(mut self, signals: Arc<dyn SecuritySignalSink>) -> Self {
        self.signals = Some(signals);
        self
    }

    /// The run's security signal sink: the one the host lent, else the
    /// run's sink in scope ([`crate::security_signals::current`]), so a
    /// policy built without one never hides the run's sink from its calls.
    #[must_use]
    pub fn signals(&self) -> Arc<dyn SecuritySignalSink> {
        self.signals
            .clone()
            .unwrap_or_else(crate::security_signals::current)
    }

    /// The "read untrusted, then act" rule for one tool the other rules do
    /// not name (ADR-0043 decision 4): when the rule is on for the run and
    /// the tool's category is `external_send`, `delete` or `payment`, the
    /// tool is a CONDITIONAL approval candidate. A host asks for an approval
    /// only for a call after the run read untrusted content
    /// ([`crate::untrusted::UntrustedReads::requires_approval`]).
    #[must_use]
    pub fn untrusted_act_tool_in(
        &self,
        toolkit_type: &str,
        toolkit_name: &str,
        settings: Option<&Map<String, Value>>,
        tool_name: &str,
    ) -> Option<SensitiveToolPolicy> {
        if !self.content.untrusted().act_rule() {
            return None;
        }
        let category = tool_category(toolkit_type, settings, tool_name);
        crate::untrusted::is_act_category(category).then(|| {
            self.sensitive_presentation(
                toolkit_type,
                toolkit_name,
                tool_name,
                ApprovalRule::UntrustedReadThenAct { category },
            )
        })
    }

    /// [`Self::tool_decision`] for a CALL the model or a direct caller made
    /// (not a listing that leaves a blocked tool out): a blocked toolkit or
    /// tool raises one `tool.denied` signal with the control `grant`
    /// (ADR-0058 E3.2, #2370) on the run's sink. A suspended toolkit raises
    /// none here (its signal is the suspension's, E3.7c). The decision is
    /// unchanged.
    #[must_use]
    pub fn call_decision(&self, toolkit_type: &str, tool_name: &str) -> ToolAdmissionDecision {
        let decision = self.tool_decision(toolkit_type, tool_name);
        match decision {
            ToolAdmissionDecision::BlockedToolkit | ToolAdmissionDecision::BlockedTool => {
                self.signal_denied(DeniedControl::Grant, toolkit_type, tool_name);
            }
            ToolAdmissionDecision::Allowed | ToolAdmissionDecision::SuspendedToolkit => {}
        }
        decision
    }

    /// Raise one `tool.denied` on the run's sink: `control` refused
    /// `tool_name` of `toolkit_type`. The one helper every refusal of a tool
    /// call goes through (a source test holds the refusal sites to it).
    pub fn signal_denied(&self, control: DeniedControl, toolkit_type: &str, tool_name: &str) {
        self.signals().emit(crate::security_signals::tool_denied(
            control,
            toolkit_type,
            tool_name,
        ));
    }

    #[must_use]
    pub fn toolkit_decision(&self, toolkit_type: &str) -> ToolAdmissionDecision {
        let Some(key) = canonical_runtime_key(toolkit_type) else {
            return ToolAdmissionDecision::Allowed;
        };
        if self.suspended_toolkits.contains(key.as_str()) {
            ToolAdmissionDecision::SuspendedToolkit
        } else if self.blocked_toolkits.contains(key.as_str()) {
            ToolAdmissionDecision::BlockedToolkit
        } else {
            ToolAdmissionDecision::Allowed
        }
    }

    #[must_use]
    pub fn tool_decision(&self, toolkit_type: &str, tool_name: &str) -> ToolAdmissionDecision {
        let toolkit = self.toolkit_decision(toolkit_type);
        if toolkit != ToolAdmissionDecision::Allowed {
            return toolkit;
        }
        let Some(toolkit_key) = canonical_runtime_key(toolkit_type) else {
            return ToolAdmissionDecision::Allowed;
        };
        let Some(blocked) = self.blocked_tools.get(toolkit_key.as_str()) else {
            return ToolAdmissionDecision::Allowed;
        };
        if any_alias_matches(tool_name, blocked) {
            ToolAdmissionDecision::BlockedTool
        } else {
            ToolAdmissionDecision::Allowed
        }
    }

    /// Resolve a configured sensitive-tool rule against toolkit type, toolkit
    /// display/name identity, wildcard, and the SDK's prefixed tool aliases,
    /// then the approval policy against the tool's declared category, then
    /// the discovery floor of the run.
    #[must_use]
    pub fn sensitive_tool(
        &self,
        toolkit_type: &str,
        toolkit_name: &str,
        tool_name: &str,
    ) -> Option<SensitiveToolPolicy> {
        self.sensitive_tool_in(toolkit_type, toolkit_name, None, tool_name)
    }

    /// [`Self::sensitive_tool`] for a toolkit whose settings are at hand: an
    /// approved MCP server's pins give its tools their category.
    ///
    /// The platform rule wins when both rules name the tool. A tool neither
    /// names still asks when its toolkit type lists it as one that always
    /// does (`toolkit_access::always_asks`): a send or a delete on
    /// the person's own account, at every risk tier. Each of these wins over
    /// the discovery floor, which asks for every other tool that is not a
    /// declared `read` tool. No rule
    /// reads anything an agent author sets, except the pins' category for a
    /// tool the contract does not declare; the administrator who approved
    /// the server set those.
    #[must_use]
    pub fn sensitive_tool_in(
        &self,
        toolkit_type: &str,
        toolkit_name: &str,
        settings: Option<&Map<String, Value>>,
        tool_name: &str,
    ) -> Option<SensitiveToolPolicy> {
        let platform = [toolkit_type, toolkit_name]
            .into_iter()
            .filter_map(canonical_runtime_key)
            .chain(std::iter::once("*".to_owned()))
            .any(|identifier| {
                self.sensitive_tools
                    .get(identifier.as_str())
                    .is_some_and(|tools| any_alias_matches(tool_name, tools))
            });
        let rule = if platform {
            ApprovalRule::Platform
        } else if let Some(rule) =
            self.approval
                .rule_for(tool_category(toolkit_type, settings, tool_name))
        {
            rule
        } else if super::toolkit_access::always_asks(toolkit_type)
            .is_some_and(|tools| any_alias_matches(tool_name, tools))
        {
            ApprovalRule::Builtin
        } else {
            let category = self
                .floor_covers(toolkit_name)
                .then(|| toolkit_tool_asks_as(toolkit_type, settings, tool_name))
                .flatten()?;
            ApprovalRule::DiscoveryFloor { category }
        };
        Some(self.sensitive_presentation(toolkit_type, toolkit_name, tool_name, rule))
    }

    fn sensitive_presentation(
        &self,
        toolkit_type: &str,
        toolkit_name: &str,
        tool_name: &str,
        rule: ApprovalRule,
    ) -> SensitiveToolPolicy {
        let toolkit_label = if toolkit_name.trim().is_empty() {
            toolkit_type.trim()
        } else {
            toolkit_name.trim()
        };
        let action_name = format!("{toolkit_label}.{tool_name}");
        let policy_message = render_policy_message(
            &self.sensitive_message_template,
            &self.sensitive_company_name,
            tool_name,
            toolkit_label,
            &action_name,
        );
        SensitiveToolPolicy {
            toolkit_type: toolkit_type.trim().into(),
            toolkit_name: toolkit_name.trim().into(),
            action_name: action_name.into(),
            tool_name: tool_name.into(),
            policy_message: policy_message.into(),
            rule,
            discovery_floor: self.floor_covers(toolkit_name),
            clearance: self
                .clearance
                .as_ref()
                .filter(|_| self.floor_covers(toolkit_name))
                .map(|check| AttachedCheck(Arc::clone(check))),
            platform_tool: false,
        }
    }
}

fn validate_policy_size(
    blocked_toolkits: &[String],
    blocked_tools: &BTreeMap<String, Vec<String>>,
    sensitive_tools: &BTreeMap<String, Vec<String>>,
) -> Result<(), ToolAdmissionPolicyError> {
    let initial = blocked_toolkits
        .len()
        .checked_add(blocked_tools.len())
        .and_then(|value| value.checked_add(sensitive_tools.len()));
    let total = blocked_tools
        .values()
        .chain(sensitive_tools.values())
        .fold(initial, |total, tools| {
            total.and_then(|value| value.checked_add(tools.len()))
        });
    if total.is_none_or(|total| total > MAX_POLICY_IDENTIFIERS) {
        return Err(resource_exhausted());
    }
    Ok(())
}

fn normalize_tool_map(
    source: &BTreeMap<String, Vec<String>>,
) -> Result<HashMap<Box<str>, HashSet<Box<str>>>, ToolAdmissionPolicyError> {
    let mut normalized = HashMap::with_capacity(source.len());
    for (toolkit, tools) in source {
        let Some(toolkit_key) = canonical_toolkit_policy_key(toolkit)? else {
            continue;
        };
        let entry = normalized.entry(toolkit_key).or_insert_with(HashSet::new);
        for tool in tools {
            if let Some(tool_key) = canonical_key(tool)? {
                entry.insert(tool_key);
            }
        }
    }
    Ok(normalized)
}

fn parse_string_array(value: Option<&Value>) -> Result<Vec<String>, ToolAdmissionPolicyError> {
    let Some(value) = value else {
        return Ok(Vec::new());
    };
    let values = value.as_array().ok_or_else(invalid_configuration)?;
    values
        .iter()
        .map(|value| {
            value
                .as_str()
                .map(str::to_owned)
                .ok_or_else(invalid_configuration)
        })
        .collect()
}

fn parse_tool_map(
    value: Option<&Value>,
) -> Result<BTreeMap<String, Vec<String>>, ToolAdmissionPolicyError> {
    let Some(value) = value else {
        return Ok(BTreeMap::new());
    };
    let object = value.as_object().ok_or_else(invalid_configuration)?;
    object
        .iter()
        .map(|(toolkit, tools)| Ok((toolkit.clone(), parse_string_array(Some(tools))?)))
        .collect()
}

fn optional_policy_text(
    value: Option<&Value>,
    maximum: usize,
) -> Result<Option<&str>, ToolAdmissionPolicyError> {
    match value {
        None | Some(Value::Null) => Ok(None),
        Some(Value::String(value)) if value.len() <= maximum && !value.contains('\0') => {
            Ok(Some(value))
        }
        Some(Value::String(_)) => Err(resource_exhausted()),
        Some(_) => Err(invalid_configuration()),
    }
}

fn render_policy_message(
    template: &str,
    company_name: &str,
    tool_name: &str,
    toolkit_label: &str,
    action_name: &str,
) -> String {
    let mut rendered = template.to_owned();
    for (placeholder, value) in [
        ("{company_name}", company_name),
        ("{tool_name}", tool_name),
        ("{toolkit_name}", toolkit_label),
        ("{toolkit_type}", toolkit_label),
        ("{toolkit_label}", toolkit_label),
        ("{action_name}", action_name),
    ] {
        rendered = rendered.replace(placeholder, value);
    }
    if rendered.is_empty()
        || rendered.len() > MAX_POLICY_MESSAGE_BYTES
        || rendered.contains(['{', '}'])
        || rendered.contains('\0')
    {
        format!(
            "{company_name} requires approval before running the sensitive action '{action_name}'."
        )
    } else {
        rendered
    }
}

fn canonical_key(value: &str) -> Result<Option<Box<str>>, ToolAdmissionPolicyError> {
    if value.len() > MAX_POLICY_IDENTIFIER_BYTES {
        return Err(resource_exhausted());
    }
    Ok(canonical_runtime_key(value).map(String::into_boxed_str))
}

fn canonical_toolkit_policy_key(value: &str) -> Result<Option<Box<str>>, ToolAdmissionPolicyError> {
    if value.len() > MAX_POLICY_IDENTIFIER_BYTES {
        return Err(resource_exhausted());
    }
    if value.trim() == "*" {
        return Ok(Some(Box::from("*")));
    }
    Ok(canonical_runtime_key(value).map(String::into_boxed_str))
}

fn canonical_runtime_key(value: &str) -> Option<String> {
    let key = value
        .trim()
        .chars()
        .flat_map(char::to_lowercase)
        .filter(char::is_ascii_alphanumeric)
        .collect::<String>();
    (!key.is_empty()).then_some(key)
}

fn any_alias_matches(tool_name: &str, blocked: &HashSet<Box<str>>) -> bool {
    let mut current = tool_name.trim().to_lowercase();
    while !current.is_empty() {
        if canonical_runtime_key(&current).is_some_and(|key| blocked.contains(key.as_str())) {
            return true;
        }
        let mut reduced = current.as_str();
        if let Some((_, suffix)) = reduced.split_once("___") {
            reduced = suffix.trim();
        }
        if let Some((_, suffix)) = reduced.split_once(':') {
            reduced = suffix.trim();
        }
        if reduced.is_empty() || reduced == current {
            break;
        }
        current = reduced.to_owned();
    }
    false
}

const fn resource_exhausted() -> ToolAdmissionPolicyError {
    ToolAdmissionPolicyError {
        code: ToolAdmissionPolicyErrorCode::ResourceExhausted,
    }
}

const fn invalid_configuration() -> ToolAdmissionPolicyError {
    ToolAdmissionPolicyError {
        code: ToolAdmissionPolicyErrorCode::InvalidConfiguration,
    }
}
