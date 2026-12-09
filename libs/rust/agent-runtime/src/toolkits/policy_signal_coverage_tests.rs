//! ADR-0058 E3.2/E3.4 source gates: every call-time refusal of a tool raises
//! its signal, and no emit site spells an egress reason of its own.
//!
//! A refusal added without its signal is silent in the security signal
//! ledger and nothing else would notice, so these tests read the crate's
//! sources: each refusal site must have its signal (or the policy's
//! signalling decision) a few lines before it.

use std::path::{Path, PathBuf};

/// How far before a refusal its signal must be.
const WINDOW: usize = 14;

/// What raises a signal: the run's sink, the policy's signalling helper, or
/// the policy's signalling decision.
const SIGNALS: [&str; 3] = ["security_signals::", "signal_denied(", "call_decision("];

/// Each refusal site, by file under `src/`: the code that refuses the call.
const REFUSALS: [(&str, &str); 7] = [
    ("toolkits/invocation.rs", "Err(blocked_tool_error())"),
    (
        "toolkits/direct_execution.rs",
        "failure(DirectToolkitExecutionErrorCode::ToolBlocked",
    ),
    ("tool_envelope.rs", "Err(limit_error("),
    ("subagents/child.rs", "Err(SUBAGENT_TOOL_NOT_GRANTED)"),
    ("toolkits/governed/client.rs", "Error::"),
    ("toolkits/mcp/governed.rs", "Error::"),
    ("toolkits/mcp_pin.rs", "Arc::new(PinMismatchTool {"),
];

/// The governed refusals of a call the catalogue does not serve.
const GOVERNED_REFUSALS: [&str; 2] = [
    "GovernedError::OperationNotMapped.into_adk_error()",
    "GovernedError::ToolNotServed.into_adk_error()",
];

fn source_root() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("src")
}

fn read(relative: &str) -> String {
    std::fs::read_to_string(source_root().join(relative))
        .unwrap_or_else(|error| panic!("{relative}: {error}"))
        .replace("\r\n", "\n")
}

/// The non-test sources under `src/`, as `(relative path, text)`.
fn production_sources() -> Vec<(String, String)> {
    let root = source_root();
    let mut stack = vec![root.clone()];
    let mut sources = Vec::new();
    while let Some(dir) = stack.pop() {
        for entry in std::fs::read_dir(&dir).expect("source dir") {
            let path = entry.expect("entry").path();
            if path.is_dir() {
                stack.push(path);
                continue;
            }
            if path.extension().is_none_or(|ext| ext != "rs") {
                continue;
            }
            let relative = path
                .strip_prefix(&root)
                .expect("under src")
                .to_string_lossy()
                .replace('\\', "/");
            let name = relative.rsplit('/').next().unwrap_or(&relative);
            if name.ends_with("_tests.rs") || name.contains("test_support") {
                continue;
            }
            let text = std::fs::read_to_string(&path)
                .expect("source")
                .replace("\r\n", "\n");
            sources.push((relative, text));
        }
    }
    sources
}

/// The 1-based lines of `text` holding `needle` whose signal is missing.
fn unsignalled(text: &str, needle: &str) -> Vec<usize> {
    let lines: Vec<&str> = text.lines().collect();
    lines
        .iter()
        .enumerate()
        .filter(|(_, line)| line.contains(needle) && !line.trim_start().starts_with("//"))
        .filter(|(index, _)| {
            let start = index.saturating_sub(WINDOW);
            !lines[start..=*index]
                .iter()
                .any(|line| SIGNALS.iter().any(|signal| line.contains(signal)))
        })
        .map(|(index, _)| index + 1)
        .collect()
}

#[test]
fn every_call_time_tool_refusal_raises_its_signal() {
    let mut missing = Vec::new();
    for (file, needle) in REFUSALS {
        let text = read(file);
        let needles: Vec<&str> = if needle == "Error::" {
            GOVERNED_REFUSALS.to_vec()
        } else {
            vec![needle]
        };
        let mut seen = 0;
        for needle in needles {
            seen += text.matches(needle).count();
            for line in unsignalled(&text, needle) {
                missing.push(format!("{file}:{line} {needle}"));
            }
        }
        assert!(seen > 0, "{file} no longer holds its refusal {needle}");
    }
    assert_eq!(
        missing,
        Vec::<String>::new(),
        "a refusal without its signal"
    );
}

/// A deployment block decided at call time goes through
/// `ToolAdmissionPolicy::call_decision`, the decision that signals it:
/// a match on a blocked decision outside the policy follows it.
#[test]
fn every_blocked_decision_at_call_time_comes_from_the_signalling_decision() {
    let mut missing = Vec::new();
    for (file, text) in production_sources() {
        if file == "toolkits/policy.rs" {
            continue;
        }
        for line in unsignalled(&text, "ToolAdmissionDecision::Blocked") {
            let code = text.lines().nth(line - 1).unwrap_or_default();
            if code.contains("=>") {
                missing.push(format!("{file}:{line}"));
            }
        }
    }
    assert_eq!(
        missing,
        Vec::<String>::new(),
        "use ToolAdmissionPolicy::call_decision for a call-time decision"
    );
}

/// The egress reason of a signal comes from the shared verdict table
/// (`elitea_egress_guard::RefusalVerdict`), never a literal at the emit
/// site, so the worker and the proxy cannot drift.
#[test]
fn no_emit_site_spells_an_egress_reason_label() {
    let labels: Vec<&str> = elitea_egress_guard::RefusalVerdict::ALL
        .iter()
        .map(|verdict| verdict.signal_label())
        .collect();
    let mut offenders = Vec::new();
    for (file, text) in production_sources() {
        let code = text
            .lines()
            .filter(|line| !line.trim_start().starts_with("//"))
            .collect::<Vec<_>>()
            .join("\n");
        for label in &labels {
            if code.contains(label) {
                offenders.push(format!("{file} {label}"));
            }
        }
    }
    assert_eq!(offenders, Vec::<String>::new());
}
