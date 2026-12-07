//! The outcome enumeration's table tests (ADR-0058 E9.8a): every error code
//! of the computer, browser and local-tool families maps to exactly one
//! `outcome_kind`, and the mapping is the one the contract documents.

use std::collections::{HashMap, HashSet};

use elitea_browser_tools::ErrorCode as BrowserCode;
use elitea_desktop_control::DesktopError;
use elitea_local_tools::error::ErrorCode as LocalCode;

use super::{
    COMPUTER_CODES, OutcomeKind, local_code, of_browser, of_browser_outcome, of_computer, of_local,
};

#[test]
fn the_wire_values_are_the_contract() {
    let wire: Vec<&str> = OutcomeKind::ALL.iter().map(|kind| kind.as_str()).collect();
    assert_eq!(
        wire,
        [
            "ok",
            "declined",
            "refused_secure_field",
            "refused_policy",
            "refused_scheme",
            "refused_egress",
            "rejected",
            "failed",
        ]
    );
    assert_eq!(super::SIGNAL_CONTRACT, 1);
}

#[test]
fn every_browser_code_maps_to_one_kind() {
    let want: HashMap<&str, OutcomeKind> = [
        ("secure_field_refused", OutcomeKind::RefusedSecureField),
        ("scheme_refused", OutcomeKind::RefusedScheme),
        ("egress_refused", OutcomeKind::RefusedEgress),
        ("declined", OutcomeKind::Declined),
    ]
    .into_iter()
    .collect();
    let mut seen = HashSet::new();
    for code in BrowserCode::ALL {
        assert!(seen.insert(code.as_str()), "{code} listed twice");
        let kind = of_browser(code);
        assert_eq!(
            kind,
            want.get(code.as_str())
                .copied()
                .unwrap_or(OutcomeKind::Failed),
            "browser {code}"
        );
        assert_eq!(
            of_browser_outcome(code.as_str()),
            kind,
            "browser outcome {code}"
        );
    }
    assert_eq!(seen.len(), BrowserCode::ALL.len());
    assert_eq!(of_browser_outcome("ok"), OutcomeKind::Ok);
    assert_eq!(of_browser_outcome("error"), OutcomeKind::Failed);
}

#[test]
fn every_local_tool_code_maps_to_one_kind() {
    let want: HashMap<&str, OutcomeKind> = [
        ("local_tools.denied", OutcomeKind::RefusedPolicy),
        ("local_tools.outside_workspace", OutcomeKind::RefusedPolicy),
        ("local_tools.unsafe_repository", OutcomeKind::RefusedPolicy),
        ("local_tools.rejected", OutcomeKind::Rejected),
    ]
    .into_iter()
    .collect();
    let mut seen = HashSet::new();
    for code in LocalCode::ALL {
        assert!(seen.insert(code.as_str()), "{} listed twice", code.as_str());
        assert_eq!(local_code(code.as_str()), Some(code));
        assert_eq!(
            of_local(code),
            want.get(code.as_str())
                .copied()
                .unwrap_or(OutcomeKind::Failed),
            "local {}",
            code.as_str()
        );
    }
    assert_eq!(local_code("stale_ref"), None);
    assert_eq!(local_code("local_tools.unknown"), None);
}

/// Every `DesktopError` variant, so a code the driver adds must be listed in
/// `COMPUTER_CODES` (and mapped) before this test passes.
fn desktop_errors() -> Vec<DesktopError> {
    let s = || "x".to_owned();
    vec![
        DesktopError::StaleRef {
            element_ref: s(),
            reason: s(),
        },
        DesktopError::SecureFieldRefused,
        DesktopError::ChordRefused(s()),
        DesktopError::OwnWindowRefused(s()),
        DesktopError::ScreenUnavailable(s()),
        DesktopError::NotFrontmost(s()),
        DesktopError::MenuItemRefused(s()),
        DesktopError::AppDenied(s()),
        DesktopError::AppNotFound(s()),
        DesktopError::WindowNotFound(s()),
        DesktopError::PermissionDenied(s()),
        DesktopError::ActionNotSupported(s()),
        DesktopError::ActionFailed(s()),
        DesktopError::Timeout(s()),
        DesktopError::InvalidArgs(s()),
        DesktopError::PlatformNotSupported,
        DesktopError::Internal(s()),
        DesktopError::Interrupted,
        DesktopError::UserActiveGuardUnavailable(s()),
    ]
}

#[test]
fn every_computer_code_maps_to_one_kind() {
    let listed: HashSet<&str> = COMPUTER_CODES.into_iter().collect();
    assert_eq!(
        listed.len(),
        COMPUTER_CODES.len(),
        "a computer code is listed twice"
    );
    for error in desktop_errors() {
        assert!(
            listed.contains(error.code()),
            "driver code {} is not in COMPUTER_CODES",
            error.code()
        );
    }
    let want: HashMap<&str, OutcomeKind> = [
        ("secure_field_refused", OutcomeKind::RefusedSecureField),
        ("app_denied", OutcomeKind::RefusedPolicy),
        ("own_window_refused", OutcomeKind::RefusedPolicy),
        ("chord_refused", OutcomeKind::RefusedPolicy),
        ("menu_item_refused", OutcomeKind::RefusedPolicy),
        ("computer_use_off", OutcomeKind::RefusedPolicy),
        ("plan_mode", OutcomeKind::RefusedPolicy),
        ("rejected", OutcomeKind::Rejected),
    ]
    .into_iter()
    .collect();
    for code in COMPUTER_CODES {
        assert_eq!(
            of_computer(code),
            want.get(code).copied().unwrap_or(OutcomeKind::Failed),
            "computer {code}"
        );
    }
    assert_eq!(of_computer("something_new"), OutcomeKind::Failed);
}

#[test]
fn refusals_are_the_refused_kinds_and_rejected() {
    let refusals: Vec<OutcomeKind> = OutcomeKind::ALL
        .into_iter()
        .filter(|kind| kind.is_refusal())
        .collect();
    assert_eq!(
        refusals,
        [
            OutcomeKind::RefusedSecureField,
            OutcomeKind::RefusedPolicy,
            OutcomeKind::RefusedScheme,
            OutcomeKind::RefusedEgress,
            OutcomeKind::Rejected,
        ]
    );
}
