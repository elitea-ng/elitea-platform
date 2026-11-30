//! Reads outside the workspace: the additional folders the host gave the
//! engine ([`crate::read_roots`]), and the question in front of a command
//! that names a path in none of them.
//!
//! | Call | Here |
//! |---|---|
//! | A read-only file tool on a path in an additional folder | the policy ceiling admits it (the folder's deny rules still deny); it runs |
//! | A write on a path outside the workspace | denied by the ceiling, as before: additional folders are read only |
//! | A command (`run_command`, `run_tests`, `process_write`) that the layers allow and that names a path outside the workspace in no additional folder | asked ([`OUTSIDE_REASON`], [`Source::Default`]); a deny or an ask of the layers stays as it is; "always allow" is not offered |
//!
//! The question is on once the host gave the engine its folders
//! ([`ReadRoots::open`]); a host that never does (the cloud runner) is
//! not asked about paths outside.
//!
//! Whichever way such a call runs, the session records an untrusted read
//! for the turn ([`RulesEngine::reads_outside`]): in a trusted folder, the
//! turn's later host commands are then asked behind the taint gate (ADR-0061
//! decision 5f). Adding a folder clears only this question, never the gate.

use std::sync::Arc;

use super::{Decision, RulesEngine, Source, ToolCall, ToolKind, Verdict};
use crate::error::{ErrorCode, ToolError};
use crate::read_roots::{OUTSIDE_REASON, OutsideScan, ReadRoots};

impl RulesEngine {
    /// Use `roots` as the session's additional folders from the next
    /// decision on.
    pub fn set_read_roots(&self, roots: Arc<ReadRoots>) {
        if let Ok(mut current) = self.read_roots.write() {
            *current = roots;
        }
    }

    /// The session's additional folders.
    #[must_use]
    pub fn read_roots(&self) -> Arc<ReadRoots> {
        self.read_roots
            .read()
            .map_or_else(|_| Arc::default(), |roots| Arc::clone(&roots))
    }

    /// What a command call names outside the workspace (nothing for any
    /// other call).
    pub(super) fn outside_scan(&self, call: &ToolCall) -> OutsideScan {
        if !(call.tool.runs_commands() || call.tool == ToolKind::ProcessWrite) {
            return OutsideScan::default();
        }
        let Some(command) = call.command.as_deref() else {
            return OutsideScan::default();
        };
        let (cwd, _) = self.resolution(call);
        let roots = self.read_roots();
        let root = self.policy_paths.root();
        let mut out = OutsideScan::default();
        for line in command.lines().filter(|line| !line.trim().is_empty()) {
            let scan = roots.scan(line, root, &cwd);
            out.granted |= scan.granted;
            if out.ungranted.is_none() {
                out.ungranted = scan.ungranted;
            }
        }
        out
    }

    /// Whether `call` reads outside the workspace: a file tool on a path in
    /// an additional folder, or a command that names a path outside. The
    /// session records an untrusted read when such a call runs.
    #[must_use]
    pub fn reads_outside(&self, call: &ToolCall) -> bool {
        if call.tool.is_read_only()
            && call.paths.iter().any(|path| {
                self.policy_paths
                    .resolve(path, crate::workspace::Intent::Read)
                    .is_err_and(|e| e.code() == ErrorCode::OutsideWorkspace)
            })
        {
            return true;
        }
        self.outside_scan(call).reads_outside()
    }

    /// The ceiling's answer for the call's paths: the reason to deny the
    /// first one the policy's `path_deny` refuses, or that is outside the
    /// workspace in no additional folder (a write: in any).
    pub(super) fn paths_ceiling(&self, call: &ToolCall) -> Option<String> {
        call.paths.iter().find_map(|path| {
            let error = self
                .policy_paths
                .resolve(path, crate::workspace::Intent::Read)
                .err()
                .filter(|error| error.code() != ErrorCode::InvalidArgument)?;
            if error.code() == ErrorCode::OutsideWorkspace {
                return self.outside_ceiling(call, path, error.message());
            }
            Some(error.message().to_owned())
        })
    }

    /// The ceiling's answer for `path`, which the workspace refused as
    /// outside: `None` when an additional folder admits it for `call`, else
    /// the reason to deny.
    fn outside_ceiling(&self, call: &ToolCall, path: &str, refusal: &str) -> Option<String> {
        if !call.tool.is_read_only() {
            return Some(refusal.to_owned());
        }
        match self.read_roots().resolve(path) {
            Some(Ok(_)) => None,
            Some(Err(error)) => Some(error.message().to_owned()),
            None => Some(refusal.to_owned()),
        }
    }

    /// `decision`, asked instead of allowed when the call names a path
    /// outside the workspace in no additional folder.
    pub(super) fn gate_outside(&self, call: &ToolCall, decision: Decision) -> Decision {
        if decision.verdict != Verdict::Allow {
            return decision;
        }
        match self.outside_scan(call).ungranted {
            Some(word) => Decision::new(
                Verdict::Ask,
                Source::Default,
                format!("`{word}`: {OUTSIDE_REASON}"),
            ),
            None => decision,
        }
    }

    /// Why "always allow" is not offered for `call`: it names a path outside
    /// the workspace in no additional folder.
    pub(super) fn outside_never_remembered(&self, call: &ToolCall) -> Option<ToolError> {
        self.outside_scan(call).ungranted.map(|word| {
            ToolError::new(
                ErrorCode::Denied,
                format!(
                    "`{word}` is outside this folder and its additional folders: such a command \
                     is asked every time"
                ),
            )
        })
    }
}

#[cfg(test)]
mod tests;
