//! The command's public egress policy (ADR-0044 decision 2, #1490).
//!
//! Main puts `WorkerCommandV1.egress_policy` (field 66) on the signed
//! command: absent, `UNSPECIFIED` or `OPEN` is open (any public host, today's
//! behaviour); `ALLOWLIST` admits only the hosts its entries name, in the
//! egresslib grammar. A malformed entry, too many entries or an unknown mode
//! fails the command closed at verification ([`policy_from_command`]); an
//! entry is never skipped.
//!
//! The same message carries the operator's private permit (`private_allow`,
//! #2950) in every mode: the private destinations the SSRF rule admits
//! anyway. Absent is no permit; a malformed or oversized permit fails the
//! command closed ([`private_permit_from_command`]).
//!
//! One [`RunEgress`] per command (execution, generation, command id) holds
//! the policy and the ledger of hosts reached and refused. The registry here
//! hands every path that runs part of the command (an agent turn, its
//! checkpoint recovery, a direct toolkit call) the same instance, so the
//! summary the worker reports before settlement
//! ([`EgressRegistry::summary_for_settlement`]) covers all of it. A later
//! generation of the same execution (a retry, a resumed pause) is a new
//! command: it starts a new ledger under its own signed policy, never the
//! earlier one's, and drops the earlier generations' entries. A settled
//! command is forgotten; one that never settles (lease loss, abandonment)
//! ages out, and can only ever be served to its own command.

use std::sync::{Arc, OnceLock};

use elitea_agent_runtime::egress::{
    Allowlist, EgressSummary, PrivatePermit, PublicPolicy, PublicPolicyError, RunEgress,
};

use super::ProtocolError;
use super::elitea::runtime::v1::{ExecutionIdentityV1, WorkerCommandV1, WorkerEgressModeV1};
use super::execution_registry::{ExecutionRegistry, GenerationKey};

/// The command's policy, validated.
///
/// # Errors
///
/// [`ProtocolError::InvalidInput`] for an unknown mode or a malformed entry,
/// [`ProtocolError::ResourceExhausted`] for more than 1024 entries.
pub fn policy_from_command(command: &WorkerCommandV1) -> Result<PublicPolicy, ProtocolError> {
    let Some(policy) = command.egress_policy.as_ref() else {
        return Ok(PublicPolicy::Open);
    };
    match WorkerEgressModeV1::try_from(policy.mode) {
        Ok(WorkerEgressModeV1::Unspecified | WorkerEgressModeV1::Open) => Ok(PublicPolicy::Open),
        Ok(WorkerEgressModeV1::Allowlist) => {
            PublicPolicy::allowlist(policy.allow.iter().map(String::as_str)).map_err(|error| {
                match error {
                    PublicPolicyError::TooManyEntries => ProtocolError::ResourceExhausted(
                        "the worker egress allowlist exceeds the conformance limit",
                    ),
                    PublicPolicyError::Malformed => {
                        ProtocolError::InvalidInput("the worker egress allowlist is malformed")
                    }
                }
            })
        }
        Err(_) => Err(ProtocolError::InvalidInput(
            "the worker egress mode is not supported",
        )),
    }
}

/// The command's private permit, validated (#2950). Read in every mode;
/// absent is the empty permit.
///
/// # Errors
///
/// [`ProtocolError::InvalidInput`] for a malformed or blank entry,
/// [`ProtocolError::ResourceExhausted`] for more than 256 entries.
pub fn private_permit_from_command(
    command: &WorkerCommandV1,
) -> Result<PrivatePermit, ProtocolError> {
    let Some(policy) = command.egress_policy.as_ref() else {
        return Ok(PrivatePermit::default());
    };
    PrivatePermit::parse(policy.private_allow.iter().map(String::as_str)).map_err(|error| {
        match error {
            PublicPolicyError::TooManyEntries => ProtocolError::ResourceExhausted(
                "the worker egress private permit exceeds the conformance limit",
            ),
            PublicPolicyError::Malformed => {
                ProtocolError::InvalidInput("the worker egress private permit is malformed")
            }
        }
    })
}

/// One command's key: the execution, its generation and the command id, as
/// both the signed command and the settlement identity carry them. A retry or
/// resume of the same execution is a new generation (and command), so it
/// never shares a ledger or a policy with an earlier one.
#[derive(Clone, Debug, Eq, Hash, PartialEq)]
struct CommandKey {
    execution_id: String,
    generation: u64,
    command_id: String,
}

impl CommandKey {
    fn of_command(command: &WorkerCommandV1) -> Self {
        Self {
            execution_id: command.execution_id.clone(),
            generation: command.generation,
            command_id: command.command_id.clone(),
        }
    }

    fn of_identity(identity: &ExecutionIdentityV1) -> Self {
        Self {
            execution_id: identity.execution_id.clone(),
            generation: identity.generation,
            command_id: identity.command_id.clone(),
        }
    }
}

impl GenerationKey for CommandKey {
    fn execution_id(&self) -> &str {
        &self.execution_id
    }

    fn generation(&self) -> u64 {
        self.generation
    }
}

/// The commands this process is running, each with its one [`RunEgress`].
/// Production uses [`EgressRegistry::global`]; a test may hold its own.
#[derive(Default)]
pub struct EgressRegistry {
    tracked: ExecutionRegistry<CommandKey, RunEgress>,
}

impl EgressRegistry {
    /// The process's registry.
    #[must_use]
    pub fn global() -> Arc<Self> {
        static GLOBAL: OnceLock<Arc<EgressRegistry>> = OnceLock::new();
        Arc::clone(GLOBAL.get_or_init(|| Arc::new(Self::default())))
    }

    /// The command's egress: the same instance for every caller of one
    /// command (execution, generation and command id), always under THIS
    /// command's signed policy. A tracked entry whose policy differs is
    /// replaced, never served; a newer generation of the execution drops the
    /// older generations' entries (their leases are gone). A command that
    /// somehow failed validation gets an EMPTY allowlist (nothing public is
    /// reached) and no private permit, never an open policy.
    #[must_use]
    pub fn run_egress(&self, command: &WorkerCommandV1) -> Arc<RunEgress> {
        let (policy, private) = match (
            policy_from_command(command),
            private_permit_from_command(command),
        ) {
            (Ok(policy), Ok(private)) => (policy, private),
            _ => (
                PublicPolicy::Allowlist(Allowlist::default()),
                PrivatePermit::default(),
            ),
        };
        let (make, make_private) = (policy.clone(), private.clone());
        self.tracked.get_or_make(
            CommandKey::of_command(command),
            |existing| *existing.policy() == policy && *existing.private_permit() == private,
            || RunEgress::with_private(make, make_private),
        )
    }

    /// The command's cumulative summary, for the report sent before
    /// settlement; `None` when nothing was reached or refused (or the
    /// command never built a client). The command stays tracked until
    /// [`Self::forget`]: a retried settlement reports the same snapshot.
    #[must_use]
    pub fn summary_for_settlement(&self, identity: &ExecutionIdentityV1) -> Option<EgressSummary> {
        let summary = self
            .tracked
            .get(&CommandKey::of_identity(identity))?
            .summary();
        (!summary.is_empty()).then_some(summary)
    }

    /// The expiry (Unix milliseconds) of the egress proxy token of the
    /// command `identity` names, when its route is bound and Main re-issues
    /// it on lease renewal (issue 3507); `None` otherwise, and the renewal
    /// then asks for no token.
    #[must_use]
    pub(crate) fn renewable_proxy_expiry(&self, identity: &ExecutionIdentityV1) -> Option<i64> {
        self.tracked
            .get(&CommandKey::of_identity(identity))?
            .proxy_route()
            .filter(|route| route.is_renewable())?
            .expires_at_unix_millis()
    }

    /// Swap a token re-issued on lease renewal into the bound route of the
    /// command `identity` names ([`RunEgress::renew_proxy_token`]). A command
    /// not tracked here, or without a bound route, gets nothing bound.
    ///
    /// # Errors
    ///
    /// A malformed token; the bound route is kept.
    pub(crate) fn renew_proxy_token(
        &self,
        identity: &ExecutionIdentityV1,
        token: String,
        expires_at_unix_millis: i64,
    ) -> Result<bool, elitea_agent_runtime::egress_proxy::EgressProxyRouteError> {
        match self.tracked.get(&CommandKey::of_identity(identity)) {
            Some(egress) => egress.renew_proxy_token(token, expires_at_unix_millis),
            None => Ok(false),
        }
    }

    /// Stop tracking a settled command.
    pub fn forget(&self, identity: &ExecutionIdentityV1) {
        self.tracked.forget(&CommandKey::of_identity(identity));
    }
}

/// An open run whose private permit admits loopback: what a test that sends
/// to a local fixture runs under, since the SSRF rule refuses loopback
/// otherwise (#2950).
#[cfg(test)]
pub(crate) fn open_for_local_fixtures() -> Arc<RunEgress> {
    RunEgress::with_private(
        PublicPolicy::Open,
        PrivatePermit::parse(["127.0.0.0/8", "::1"]).expect("loopback permit"),
    )
}

/// [`EgressRegistry::run_egress`] on the process's registry.
#[must_use]
pub fn run_egress(command: &WorkerCommandV1) -> Arc<RunEgress> {
    EgressRegistry::global().run_egress(command)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::protocol::elitea::runtime::v1::WorkerEgressPolicyV1;

    fn command(execution_id: &str, policy: Option<WorkerEgressPolicyV1>) -> WorkerCommandV1 {
        WorkerCommandV1 {
            execution_id: execution_id.to_owned(),
            egress_policy: policy,
            ..WorkerCommandV1::default()
        }
    }

    fn allowlist(entries: &[&str]) -> WorkerEgressPolicyV1 {
        WorkerEgressPolicyV1 {
            mode: WorkerEgressModeV1::Allowlist as i32,
            allow: entries.iter().map(|entry| (*entry).to_owned()).collect(),
            private_allow: Vec::new(),
        }
    }

    fn open_permitting(entries: &[&str]) -> WorkerEgressPolicyV1 {
        WorkerEgressPolicyV1 {
            mode: WorkerEgressModeV1::Open as i32,
            allow: Vec::new(),
            private_allow: entries.iter().map(|entry| (*entry).to_owned()).collect(),
        }
    }

    #[test]
    fn the_private_permit_is_read_in_every_mode_and_fails_closed() {
        let ip = |text: &str| text.parse::<std::net::IpAddr>().expect("address");
        assert!(
            private_permit_from_command(&command("e", None))
                .expect("absent")
                .is_empty()
        );
        let open = private_permit_from_command(&command(
            "e",
            Some(open_permitting(&["jira.corp.example", "10.20.0.0/16"])),
        ))
        .expect("valid");
        assert!(open.admits("jira.corp.example", ip("10.1.1.1"), Some(443)));
        assert!(open.admits("other.example", ip("10.20.1.1"), Some(443)));
        assert!(!open.admits("other.example", ip("10.21.1.1"), Some(443)));
        let mut narrowed = allowlist(&["jira.corp.example"]);
        narrowed.private_allow = vec!["jira.corp.example".to_owned()];
        assert!(
            !private_permit_from_command(&command("e", Some(narrowed)))
                .expect("valid")
                .is_empty()
        );
        for bad in [&["https://jira.example"][..], &["ok.example", ""]] {
            assert!(matches!(
                private_permit_from_command(&command("e", Some(open_permitting(bad)))),
                Err(ProtocolError::InvalidInput(_))
            ));
        }
        let many: Vec<String> = (0..257).map(|index| format!("h{index}.example")).collect();
        let many: Vec<&str> = many.iter().map(String::as_str).collect();
        assert!(matches!(
            private_permit_from_command(&command("e", Some(open_permitting(&many)))),
            Err(ProtocolError::ResourceExhausted(_))
        ));
        // A malformed permit never opens egress or permits anything.
        let registry = EgressRegistry::default();
        let closed = registry.run_egress(&command_at("e-9", 1, Some(open_permitting(&["a b"]))));
        assert!(!closed.policy().is_open());
        assert!(closed.private_permit().is_empty());
        // A changed permit is a new entry, never the old one served.
        let first =
            registry.run_egress(&command_at("e-8", 1, Some(open_permitting(&["a.example"]))));
        let second =
            registry.run_egress(&command_at("e-8", 1, Some(open_permitting(&["b.example"]))));
        assert!(!Arc::ptr_eq(&first, &second));
    }

    #[test]
    fn absent_unspecified_and_open_are_open() {
        for policy in [
            None,
            Some(WorkerEgressPolicyV1::default()),
            Some(WorkerEgressPolicyV1 {
                mode: WorkerEgressModeV1::Open as i32,
                allow: vec!["ignored.example".to_owned()],
                private_allow: Vec::new(),
            }),
        ] {
            assert!(
                policy_from_command(&command("e", policy))
                    .expect("valid")
                    .is_open()
            );
        }
    }

    #[test]
    fn an_allowlist_is_parsed_and_fails_closed() {
        let policy = policy_from_command(&command(
            "e",
            Some(allowlist(&[
                "api.example.com:443",
                "*.atlassian.net",
                "10.0.0.0/8",
            ])),
        ))
        .expect("valid");
        assert!(policy.admits("api.example.com", 443));
        assert!(!policy.admits("api.example.com", 8443));
        assert!(!policy.admits("evil.example", 443));
        assert!(
            !policy_from_command(&command("e", Some(allowlist(&[]))))
                .expect("an empty allowlist is valid")
                .admits("api.example.com", 443)
        );
        for bad in [
            &["https://api.example.com"][..],
            &["ok.example", ""],
            &["a b"],
        ] {
            assert!(matches!(
                policy_from_command(&command("e", Some(allowlist(bad)))),
                Err(ProtocolError::InvalidInput(_))
            ));
        }
        let many: Vec<String> = (0..1_025)
            .map(|index| format!("h{index}.example"))
            .collect();
        assert!(matches!(
            policy_from_command(&command(
                "e",
                Some(WorkerEgressPolicyV1 {
                    mode: WorkerEgressModeV1::Allowlist as i32,
                    allow: many,
                    private_allow: Vec::new(),
                })
            )),
            Err(ProtocolError::ResourceExhausted(_))
        ));
        assert!(matches!(
            policy_from_command(&command(
                "e",
                Some(WorkerEgressPolicyV1 {
                    mode: 9,
                    allow: Vec::new(),
                    private_allow: Vec::new(),
                })
            )),
            Err(ProtocolError::InvalidInput(_))
        ));
    }

    fn command_at(
        execution_id: &str,
        generation: u64,
        policy: Option<WorkerEgressPolicyV1>,
    ) -> WorkerCommandV1 {
        WorkerCommandV1 {
            command_id: format!("{execution_id}-command-{generation}"),
            generation,
            ..command(execution_id, policy)
        }
    }

    fn identity_of(command: &WorkerCommandV1) -> ExecutionIdentityV1 {
        ExecutionIdentityV1 {
            command_id: command.command_id.clone(),
            execution_id: command.execution_id.clone(),
            generation: command.generation,
            ..ExecutionIdentityV1::default()
        }
    }

    #[test]
    fn one_command_shares_one_ledger_until_forgotten() {
        let registry = EgressRegistry::default();
        let signed = command_at("e-1", 1, Some(allowlist(&["a.example"])));
        let first = registry.run_egress(&signed);
        let again = registry.run_egress(&signed);
        assert!(Arc::ptr_eq(&first, &again));
        let identity = identity_of(&signed);
        assert!(registry.summary_for_settlement(&identity).is_none());
        let _ = first.check("b.example", 443);
        let summary = registry.summary_for_settlement(&identity).expect("summary");
        assert_eq!(summary.refused[0].host, "b.example");
        registry.forget(&identity);
        assert!(registry.summary_for_settlement(&identity).is_none());
        // A malformed policy never opens egress.
        let closed = registry.run_egress(&command_at("e-2", 1, Some(allowlist(&["a b"]))));
        assert!(!closed.policy().admits("a.example", 443));
    }

    #[test]
    fn a_new_generation_runs_under_its_own_policy_and_ledger() {
        let registry = EgressRegistry::default();
        let wide = command_at("e-1", 1, None);
        let first = registry.run_egress(&wide);
        assert!(first.policy().is_open());
        assert!(first.check("wide.example", 443).is_ok());

        // The retry (generation 2) carries a narrower signed policy: it is
        // enforced, and the ledger starts empty.
        let narrow = command_at("e-1", 2, Some(allowlist(&["a.example"])));
        let second = registry.run_egress(&narrow);
        assert!(!Arc::ptr_eq(&first, &second));
        assert!(second.check("wide.example", 443).is_err());
        assert!(second.check("a.example", 443).is_ok());
        let summary = registry
            .summary_for_settlement(&identity_of(&narrow))
            .expect("summary");
        assert_eq!(summary.refused.len(), 1);
        assert_eq!(summary.refused[0].host, "wide.example");
        // The superseded generation is no longer tracked.
        assert!(
            registry
                .summary_for_settlement(&identity_of(&wide))
                .is_none()
        );

        // Same execution and generation, another command id: its own entry.
        let other = WorkerCommandV1 {
            command_id: "e-1-other".to_owned(),
            ..command_at("e-1", 2, None)
        };
        let third = registry.run_egress(&other);
        assert!(!Arc::ptr_eq(&second, &third));
        assert!(third.policy().is_open());
        assert!(
            registry
                .summary_for_settlement(&identity_of(&other))
                .is_none()
        );
    }

    #[test]
    fn a_tracked_entry_with_another_policy_is_never_served() {
        let registry = EgressRegistry::default();
        let open = command_at("e-1", 1, None);
        let first = registry.run_egress(&open);
        let narrowed = WorkerCommandV1 {
            egress_policy: Some(allowlist(&["a.example"])),
            ..open
        };
        let second = registry.run_egress(&narrowed);
        assert!(!Arc::ptr_eq(&first, &second));
        assert!(!second.policy().admits("wide.example", 443));
    }
}
