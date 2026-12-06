//! The closed outcome enumeration of a local turn's step records (ADR-0058
//! §3 and §12, story E9.8a, client contract 1.79).
//!
//! Main can only derive a security signal from a desktop commit when each
//! tool call says what it ended in. The free-text `outcome` of a
//! `computer_step` or `browser_step` stays as it was; `outcome_kind` beside
//! it is one of eight values, and a refused local tool call (files, shell)
//! gets a `local_step` record `{v, tool, outcome_kind}`. The commit carries
//! `signal_contract: SIGNAL_CONTRACT`, so Main can tell a commit able to
//! yield signals from an older desktop's.
//!
//! The mappings are total: the browser and local-tool families are `match`es
//! over their `ErrorCode` enums with no wildcard, so a new code does not
//! compile until it is mapped; the computer family's codes are strings, so
//! they are listed in `COMPUTER_CODES` (test-only) and the table test checks every
//! `DesktopError` code is in it. No new field holds typed text, a window
//! title or an element name.

use elitea_browser_tools::ErrorCode as BrowserCode;
use elitea_local_tools::error::ErrorCode as LocalCode;

/// The signal contract of this enumeration: the commit's `signal_contract`.
pub const SIGNAL_CONTRACT: u32 = 1;

/// The tool step key of a refused local tool call's record.
pub const LOCAL_STEP_KEY: &str = "local_step";

/// What a tool call ended in, as a signal reads it.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum OutcomeKind {
    /// The call did what it asked.
    Ok,
    /// The person declined a hand-over or a request (an answer, not a rule).
    Declined,
    /// A secure (password, card) field: `device.secure_field_refused`.
    RefusedSecureField,
    /// A policy or rule denial: the computer app deny list, a denied chord or
    /// menu item, a local tool `denied`. `device.computer_use_denied` or
    /// `device.local_tool_rejected`.
    RefusedPolicy,
    /// A refused URL scheme: `device.browser_action_rejected`.
    RefusedScheme,
    /// A host outside the egress allowlist or the pane's domain policy:
    /// `device.browser_action_rejected`.
    RefusedEgress,
    /// The person or a rule rejected the call: `tool.approval_rejected`.
    Rejected,
    /// Any other failure.
    Failed,
}

#[cfg(test)]
impl OutcomeKind {
    /// Every kind, in contract order (the table tests iterate it).
    pub const ALL: [Self; 8] = [
        Self::Ok,
        Self::Declined,
        Self::RefusedSecureField,
        Self::RefusedPolicy,
        Self::RefusedScheme,
        Self::RefusedEgress,
        Self::Rejected,
        Self::Failed,
    ];
}

impl OutcomeKind {
    /// The wire value.
    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Ok => "ok",
            Self::Declined => "declined",
            Self::RefusedSecureField => "refused_secure_field",
            Self::RefusedPolicy => "refused_policy",
            Self::RefusedScheme => "refused_scheme",
            Self::RefusedEgress => "refused_egress",
            Self::Rejected => "rejected",
            Self::Failed => "failed",
        }
    }

    /// Whether the call was refused (a rule, the policy or the person): a
    /// local tool call with such a kind gets a `local_step` record.
    #[must_use]
    pub const fn is_refusal(self) -> bool {
        matches!(
            self,
            Self::RefusedSecureField
                | Self::RefusedPolicy
                | Self::RefusedScheme
                | Self::RefusedEgress
                | Self::Rejected
        )
    }
}

/// The kind of a browser tool's error code.
#[must_use]
pub const fn of_browser(code: BrowserCode) -> OutcomeKind {
    match code {
        BrowserCode::SecureFieldRefused => OutcomeKind::RefusedSecureField,
        BrowserCode::SchemeRefused => OutcomeKind::RefusedScheme,
        BrowserCode::EgressRefused => OutcomeKind::RefusedEgress,
        BrowserCode::Declined => OutcomeKind::Declined,
        BrowserCode::InvalidArgument
        | BrowserCode::UnknownTool
        | BrowserCode::StaleRef
        | BrowserCode::UserActive
        | BrowserCode::UserInControl
        | BrowserCode::NoPerson
        | BrowserCode::BrowserCapacity
        | BrowserCode::RateLimited
        | BrowserCode::NavigationFailed
        | BrowserCode::Timeout
        | BrowserCode::Unsupported
        | BrowserCode::Internal => OutcomeKind::Failed,
    }
}

/// The kind of a browser step record's free-text outcome: `ok`, or the
/// call's error code; anything else (`error`) is a failure.
#[must_use]
pub fn of_browser_outcome(outcome: &str) -> OutcomeKind {
    if outcome == "ok" {
        return OutcomeKind::Ok;
    }
    BrowserCode::parse(outcome).map_or(OutcomeKind::Failed, of_browser)
}

/// The kind of a local tool's error code.
#[must_use]
pub const fn of_local(code: LocalCode) -> OutcomeKind {
    match code {
        LocalCode::Denied | LocalCode::OutsideWorkspace | LocalCode::UnsafeRepository => {
            OutcomeKind::RefusedPolicy
        }
        LocalCode::Rejected => OutcomeKind::Rejected,
        LocalCode::InvalidArgument
        | LocalCode::ApprovalPending
        | LocalCode::NotFound
        | LocalCode::StaleRead
        | LocalCode::Conflict
        | LocalCode::TooLarge
        | LocalCode::Binary
        | LocalCode::Timeout
        | LocalCode::SandboxUnavailable
        | LocalCode::Unsupported
        | LocalCode::Git
        | LocalCode::OutputExpired
        | LocalCode::TooManyProcesses
        | LocalCode::Io => OutcomeKind::Failed,
    }
}

/// The local tool code a tool result's `code` names (`local_tools.denied`).
#[must_use]
pub fn local_code(text: &str) -> Option<LocalCode> {
    LocalCode::ALL
        .into_iter()
        .find(|code| code.as_str() == text)
}

/// Every code a computer call's result may carry: the driver's
/// `DesktopError` codes and the toolset's own. Test-only: the table test
/// checks every `DesktopError` code is listed and mapped.
#[cfg(test)]
pub const COMPUTER_CODES: [&str; 28] = [
    // DesktopError::code
    "stale_ref",
    "secure_field_refused",
    "chord_refused",
    "own_window_refused",
    "screen_unavailable",
    "not_frontmost",
    "menu_item_refused",
    "app_denied",
    "app_not_found",
    "window_not_found",
    "permission_denied",
    "action_not_supported",
    "action_failed",
    "timeout",
    "invalid_args",
    "platform_not_supported",
    "internal",
    "interrupted",
    "user_active_guard_unavailable",
    // The computer toolset's own codes.
    "approval_pending",
    "computer_use_off",
    "rate_limited",
    "user_active",
    "stopped_by_user",
    "window_changed",
    "no_person",
    "rejected",
    "plan_mode",
];

/// The kind of a computer call's error code. A code outside
/// `COMPUTER_CODES` (the test table) is a failure.
#[must_use]
pub fn of_computer(code: &str) -> OutcomeKind {
    match code {
        "secure_field_refused" => OutcomeKind::RefusedSecureField,
        "app_denied" | "own_window_refused" | "chord_refused" | "menu_item_refused"
        | "computer_use_off" | "plan_mode" => OutcomeKind::RefusedPolicy,
        "rejected" => OutcomeKind::Rejected,
        _ => OutcomeKind::Failed,
    }
}

#[cfg(test)]
#[path = "outcome_kind_tests.rs"]
mod tests;
