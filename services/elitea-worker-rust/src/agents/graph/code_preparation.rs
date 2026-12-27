//! Keep the Code frontier pending until frozen dependencies are published and terminal.
use super::{CodeRuntimeProfile, RemoteCodeRuntime, failed, observation_deadline};
use crate::agents::graph::code_timing;
use crate::{
    agents::graph::{
        code::CodeLanguage,
        code_runtime::{CodeInvocation, CodePreparationFailure},
    },
    sandbox::{
        client::{PreparationOutcome, PublicationOutcome, SandboxCallError},
        dependency_bundle::DependencyBundle,
        preparation::{PreparationJob, preparation_activation},
    },
};
use adk_rust::graph::GraphError;
use std::{future::Future, time::Duration};

impl RemoteCodeRuntime {
    pub(super) async fn prepare_execution_job(
        &self,
        invocation: &CodeInvocation<'_>,
        profile: &CodeRuntimeProfile,
    ) -> Result<
        (
            crate::sandbox::request::PreparedJob,
            Option<DependencyBundle>,
        ),
        GraphError,
    > {
        self.prepare_execution_job_diagnosed(invocation, profile)
            .await
            .map_err(CodePreparationFailure::graph_error)
    }

    pub(super) async fn prepare_execution_job_diagnosed(
        &self,
        invocation: &CodeInvocation<'_>,
        profile: &CodeRuntimeProfile,
    ) -> Result<
        (
            crate::sandbox::request::PreparedJob,
            Option<DependencyBundle>,
        ),
        CodePreparationFailure,
    > {
        let node_manifest = if is_native_node(invocation, profile) {
            Some(
                crate::sandbox::dependency_cache::extract_js_dependency_manifest(invocation.source)
                    .map_err(|refused| node_manifest_refused(&refused))?,
            )
        } else {
            None
        };
        let needs_preparation =
            requires_dependency_preparation_for(invocation, profile, node_manifest.as_deref());
        self.admit_preparation_mode(&invocation.activation, needs_preparation)
            .await
            .map_err(|_| CodePreparationFailure::Failed)?;
        refuse_unenforced_lock(invocation.package_lock.is_some(), needs_preparation)?;
        let mut job =
            super::prepare_job(invocation, profile).map_err(|_| CodePreparationFailure::Failed)?;
        let bundle = if needs_preparation {
            let bundle = self
                .prepare_python_dependencies(invocation, profile, node_manifest.as_deref())
                .await?;
            job = if let Some(native) = bundle.native() {
                job.with_native_dependency_bundle(
                    bundle.root().to_owned(),
                    crate::sandbox::request::NativeDependencies {
                        kind: native.record.kind,
                        platform: native.record.platform.clone(),
                        preparation_sha256: native.record.preparation_sha256.clone(),
                        source_sha256: native.record.source_sha256.clone(),
                        dependencies_toml: (native.record.kind
                            == crate::sandbox::native_bundle::NativeKind::Cargo)
                            .then(|| invocation.dependencies_toml.map(str::to_owned))
                            .flatten(),
                        dependencies_manifest: (native.record.kind
                            == crate::sandbox::native_bundle::NativeKind::Node)
                            .then_some(node_manifest)
                            .flatten(),
                    },
                )
            } else {
                job.with_python_dependency_bundle(bundle.root().to_owned())
            }
            .map_err(|_| CodePreparationFailure::Failed)?;
            Some(bundle)
        } else {
            None
        };
        Ok((job, bundle))
    }

    pub(super) async fn admit_preparation_mode(
        &self,
        activation: &[u8; 32],
        needs_preparation: bool,
    ) -> Result<(), GraphError> {
        if !needs_preparation {
            let scope = self
                .authority
                .dispatch_scope()
                .map_err(|error| failed(&error.to_string()))?;
            let recorded = self
                .journal
                .contains_activation(&scope, &preparation_activation(activation))
                .await
                .map_err(|error| failed(&error.to_string()))?;
            refuse_preparation_downgrade(recorded)?;
        }
        Ok(())
    }

    pub(super) async fn submit_prepared_job(
        &self,
        profile: &CodeRuntimeProfile,
        activation: &[u8; 32],
        job: &crate::sandbox::request::PreparedJob,
        bundle: Option<&DependencyBundle>,
    ) -> Result<crate::sandbox::client::SandboxOutcome, SandboxCallError> {
        if let Some(bundle) = bundle {
            self.control
                .submit_sandbox_job_with_dependencies(
                    &profile.client,
                    &self.authority,
                    activation,
                    job,
                    bundle,
                )
                .await
        } else {
            self.control
                .submit_sandbox_job(&profile.client, &self.authority, activation, job)
                .await
        }
    }

    #[expect(
        clippy::too_many_lines,
        reason = "Keep the ordered journal, publication, and receipt transitions together"
    )]
    pub(super) async fn prepare_python_dependencies(
        &self,
        invocation: &CodeInvocation<'_>,
        profile: &CodeRuntimeProfile,
        node_manifest: Option<&str>,
    ) -> Result<DependencyBundle, CodePreparationFailure> {
        let config = profile
            .preparation
            .as_ref()
            .ok_or(CodePreparationFailure::Failed)?;
        let client = profile
            .preparation_client
            .as_ref()
            .ok_or(CodePreparationFailure::Failed)?;
        let activation = preparation_activation(&invocation.activation);
        // #2969: refuse a package outside the run's allowlist before any
        // journal entry, lookup or preparation job exists.
        let packages = self.authority.code_packages().map_err(|_| {
            package_refusal("allowlist_invalid", "");
            CodePreparationFailure::Failed
        })?;
        let is_native_python = invocation.language == CodeLanguage::Python
            && crate::sandbox::preparation::is_native_python_preparation_policy(
                &config.policy_revision,
            );
        let is_node = node_manifest.is_some();
        if is_node
            && (!crate::sandbox::preparation::is_native_node_preparation_policy(
                &config.policy_revision,
            ) || config.native_platform.is_none())
        {
            return Err(CodePreparationFailure::Failed);
        }
        admit_declared_packages_for(&packages, invocation, is_native_python, node_manifest)?;
        let job = if is_native_python {
            let base = PreparationJob::new_skill_python(
                invocation.source.to_owned(),
                config.image_digest.clone(),
                config.policy_revision.clone(),
                config.timeout_seconds,
            );
            match &config.native_platform {
                Some(platform) => base.and_then(|job| job.with_platform(platform.clone())),
                None => base,
            }
        } else if let Some(platform) = &config.native_platform {
            let (language, acquisition_source) = if let Some(manifest) = node_manifest {
                (
                    match invocation.language {
                        CodeLanguage::JavaScript => crate::sandbox::request::Language::JavaScript,
                        CodeLanguage::TypeScript => crate::sandbox::request::Language::TypeScript,
                        _ => return Err(CodePreparationFailure::Failed),
                    },
                    manifest,
                )
            } else {
                native_acquisition(invocation).map_err(|_| CodePreparationFailure::Failed)?
            };
            PreparationJob::new_native(
                language,
                acquisition_source.to_owned(),
                config.image_digest.clone(),
                config.policy_revision.clone(),
                config.timeout_seconds,
                platform.clone(),
                profile.image_digest.clone(),
                profile.policy_revision.clone(),
            )
        } else {
            if invocation.language == CodeLanguage::Rust {
                return Err(CodePreparationFailure::Failed);
            }
            PreparationJob::new(
                invocation.source.to_owned(),
                config.image_digest.clone(),
                config.policy_revision.clone(),
                config.timeout_seconds,
            )
        }
        // Every preparer applies the list itself (#3492: Python too). Mirror
        // mode binds the mirror registries (#3490, #3491; Python #3666),
        // and the author lock (#3493) comes last, so all three are part of
        // the preparation fingerprint.
        .and_then(|job| job.with_packages(&packages))
        .and_then(|job| job.with_registries(&packages))
        .and_then(|job| job.with_author_lock(invocation.package_lock))
        .map_err(|_| unbound_failure(&packages, invocation, is_native_python))?;
        let digest = job
            .fingerprint()
            .map_err(|_| CodePreparationFailure::Failed)?;
        let scope = self
            .authority
            .dispatch_scope()
            .map_err(|_| CodePreparationFailure::Failed)?;
        // Recorded preparation keeps its original runtime and publication lineage.
        // Only a fresh Cargo request can select the operator-pinned frozen root.
        let is_rust = invocation.language == CodeLanguage::Rust;
        let compiled = super::compiled::compiled_activation(&invocation.activation);
        // One round trip answers all identity probes (PREPARATION_IDENTITY_PROBES_BUDGET).
        let probe = [activation, invocation.activation, compiled];
        let found = self
            .journal
            .contains_activations(&scope, if is_rust { &probe } else { &probe[..1] })
            .await
            .map_err(|_| CodePreparationFailure::Failed)?;
        let (recorded, recorded_code) = recorded_identities(is_rust, &found);
        let root = (invocation.language == CodeLanguage::Rust)
            .then(|| self.selected_compiled_profile(profile))
            .flatten()
            .and_then(|selected| selected.dependency_bundle_root());
        let (bundle_kind, cache_key) = code_cache_identity(
            invocation,
            profile,
            config,
            &job,
            &packages,
            digest,
            is_native_python,
        );
        let allow_record = if !recorded && !recorded_code && root.is_none() {
            match lookup_dependency_cache_step(
                self.intent_content.as_deref(),
                &self.authority,
                bundle_kind,
                &cache_key,
                &job,
                &packages,
                invocation.package_lock,
                self.execution_deadline,
            )
            .await
            {
                CacheLookupDisposition::Hit(bundle) => return Ok(bundle),
                CacheLookupDisposition::FailClosed => return Err(CodePreparationFailure::Failed),
                CacheLookupDisposition::Miss { allow_record } => allow_record,
            }
        } else {
            false
        };
        let resolved = resolve_preparation_bundle(
            recorded,
            recorded_code,
            root,
            |root| async {
                // A busy or briefly unavailable lookup waits for the same absolute
                // deadline as fresh preparation. It never falls through to prepare.
                let deadline = observation_deadline(config.timeout_seconds);
                let selected = retry_frozen_lookup(deadline, || async {
                    let lookup = self.control.lookup_sandbox_dependencies(
                        client,
                        &self.authority,
                        &activation,
                        &job,
                        root,
                    );
                    tokio::time::timeout(Duration::from_secs(config.timeout_seconds.into()), lookup)
                        .await
                        .map_err(|_| LookupAttempt::Final(CodePreparationFailure::Unconfirmed))?
                        .map_err(|error| {
                            if retryable(&error) {
                                LookupAttempt::Retry
                            } else {
                                LookupAttempt::Final(CodePreparationFailure::Failed)
                            }
                        })
                })
                .await?;
                if selected
                    .as_ref()
                    .is_some_and(|bundle| !job.matches_bundle(bundle))
                {
                    return Err(CodePreparationFailure::Failed);
                }
                Ok(selected)
            },
            || async {
                self.journal
                    .register(&scope, &activation, &digest, client.audience())
                    .await
                    .map_err(|_| CodePreparationFailure::Failed)?;
                let mut deadline = observation_deadline(config.timeout_seconds);
                let mut bundle: Option<DependencyBundle> = None;
                let mut index = 0;
                loop {
                    let mut wait = true;
                    if let Some(recorded) = &bundle {
                        let attempt = self.control.publish_sandbox_dependencies(
                            client,
                            &self.authority,
                            &activation,
                            &job,
                            recorded,
                            index,
                        );
                        match tokio::time::timeout_at(deadline, attempt)
                            .await
                            .map_err(|_| CodePreparationFailure::Unconfirmed)?
                        {
                            Ok(PublicationOutcome::Completed) => {
                                // A concurrent owner can complete publication before this
                                // indexed retry. Authority binds the locally retained root.
                                self.journal
                                    .resolve(&scope, &activation, &digest, client.audience())
                                    .await
                                    .map_err(|_| CodePreparationFailure::Failed)?;
                                return bundle.ok_or(CodePreparationFailure::Unconfirmed);
                            }
                            Ok(PublicationOutcome::Pending) => {
                                if index < recorded.file_count() {
                                    index += 1;
                                    wait = false;
                                }
                            }
                            Ok(PublicationOutcome::Failed { code }) => {
                                self.journal
                                    .resolve(&scope, &activation, &digest, client.audience())
                                    .await
                                    .map_err(|_| CodePreparationFailure::Failed)?;
                                return Err(preparation_failed(&code));
                            }
                            Ok(PublicationOutcome::Cancelled) => {
                                self.journal
                                    .resolve(&scope, &activation, &digest, client.audience())
                                    .await
                                    .map_err(|_| CodePreparationFailure::Failed)?;
                                return Err(preparation_cancelled());
                            }
                            Ok(PublicationOutcome::Uncertain { .. }) => {
                                return Err(CodePreparationFailure::Unconfirmed);
                            }
                            Err(error) if retryable(&error) => {}
                            Err(_) => return Err(CodePreparationFailure::Failed),
                        }
                    } else {
                        let attempt = self.control.prepare_sandbox_dependencies(
                            client,
                            &self.authority,
                            &activation,
                            &job,
                        );
                        match tokio::time::timeout_at(deadline, attempt)
                            .await
                            .map_err(|_| CodePreparationFailure::Unconfirmed)?
                        {
                            Ok(PreparationOutcome::Completed(recorded)) => {
                                self.journal
                                    .resolve(&scope, &activation, &digest, client.audience())
                                    .await
                                    .map_err(|_| CodePreparationFailure::Failed)?;
                                if !job.matches_bundle(&recorded) {
                                    return Err(CodePreparationFailure::Failed);
                                }
                                return Ok(recorded);
                            }
                            Ok(PreparationOutcome::Pending(recorded)) => {
                                wait = recorded.is_none();
                                if recorded.is_some() {
                                    // Resolution ends before indexed publication begins.
                                    // Retries keep this fixed publication deadline.
                                    deadline = observation_deadline(config.timeout_seconds);
                                }
                                if recorded.as_ref().is_some_and(|v| !job.matches_bundle(v)) {
                                    return Err(CodePreparationFailure::Failed);
                                }
                                bundle = recorded;
                            }
                            Ok(PreparationOutcome::Failed { code }) => {
                                self.journal
                                    .resolve(&scope, &activation, &digest, client.audience())
                                    .await
                                    .map_err(|_| CodePreparationFailure::Failed)?;
                                return Err(preparation_failed(&code));
                            }
                            Ok(PreparationOutcome::Cancelled) => {
                                self.journal
                                    .resolve(&scope, &activation, &digest, client.audience())
                                    .await
                                    .map_err(|_| CodePreparationFailure::Failed)?;
                                return Err(preparation_cancelled());
                            }
                            Ok(PreparationOutcome::Uncertain { .. }) => {
                                return Err(CodePreparationFailure::Unconfirmed);
                            }
                            Err(error) if retryable(&error) => {}
                            Err(_) => return Err(CodePreparationFailure::Failed),
                        }
                    }
                    if tokio::time::Instant::now() >= deadline {
                        return Err(CodePreparationFailure::Unconfirmed);
                    }
                    if wait {
                        tokio::time::sleep_until(
                            (tokio::time::Instant::now() + code_timing::CODE_RECONCILE_INTERVAL)
                                .min(deadline),
                        )
                        .await;
                    }
                }
            },
        )
        .await?;
        if !job.matches_bundle(&resolved) {
            return Err(CodePreparationFailure::Failed);
        }
        if allow_record {
            record_dependency_cache_best_effort(
                self.intent_content.as_deref(),
                &self.authority,
                bundle_kind,
                &cache_key,
                resolved.root(),
            )
            .await;
        }
        Ok(resolved)
    }

    /// Import the recorded dependency files while the execution stays inert.
    ///
    /// Every failure keeps a neutral typed reason: it is logged here and reaches
    /// the caller as a `CodePreparationFailure`, so the run settles
    /// `pipeline.code_preparation_failed` instead of a generic internal failure.
    /// A transient content or supervisor condition is retried at the reconcile
    /// cadence until the same absolute deadline as every other hydration call.
    pub(super) async fn hydrate_python_dependencies(
        &self,
        profile: &CodeRuntimeProfile,
        activation: &[u8; 32],
        job: &crate::sandbox::request::PreparedJob,
        bundle: &DependencyBundle,
        original_visit: Option<&crate::sandbox::code_recovery::OriginalCodeVisitRef>,
    ) -> Result<(), CodePreparationFailure> {
        let Some(config) = profile.preparation.as_ref() else {
            return Err(hydration_failure("hydration_not_configured", 0));
        };
        let deadline = observation_deadline(config.timeout_seconds);
        let mut index = 0;
        let mut preconditions = 0_u8;
        loop {
            // Each index uses fresh current-claim authority over the same original job.
            let intent = if let Some(visit) = original_visit {
                let Some(content) = self.intent_content.as_deref() else {
                    return Err(hydration_failure("intent_signing_not_configured", index));
                };
                let Ok(digest) = job.fingerprint() else {
                    return Err(hydration_failure("request_invalid", index));
                };
                let signed = tokio::time::timeout_at(
                    deadline,
                    content.finalize_original_code_intent(
                        &self.authority,
                        visit,
                        *activation,
                        digest,
                        profile.client.audience(),
                        job,
                        None,
                        None,
                    ),
                )
                .await;
                match signed {
                    Err(_) => return Err(hydration_unconfirmed("intent_deadline", index)),
                    Ok(Ok(signed)) => Some(signed),
                    Ok(Err(error)) => match intent_disposition(&error) {
                        IntentDisposition::Retry => {
                            if tokio::time::Instant::now() >= deadline {
                                return Err(hydration_unconfirmed(error.code(), index));
                            }
                            tokio::time::sleep_until(
                                (tokio::time::Instant::now()
                                    + code_timing::CODE_RECONCILE_INTERVAL)
                                    .min(deadline),
                            )
                            .await;
                            continue;
                        }
                        IntentDisposition::Fail(reason) => {
                            return Err(hydration_failure(reason, index));
                        }
                    },
                }
            } else {
                None
            };
            let attempt = self.control.hydrate_sandbox_dependencies(
                &profile.client,
                &self.authority,
                activation,
                job,
                bundle,
                index,
                intent.as_deref(),
            );
            match tokio::time::timeout_at(deadline, attempt).await {
                Err(_) => return Err(hydration_unconfirmed("supervisor_deadline", index)),
                Ok(Ok(true)) => return Ok(()),
                Ok(Ok(false)) => {
                    index += 1;
                    preconditions = 0;
                    continue;
                }
                Ok(Err(error)) if retryable(&error) => {}
                // A fresh grant is minted on every pass, so a precondition
                // refusal can be an expired grant; a persistent one is real.
                Ok(Err(SandboxCallError::Submission {
                    code: tonic::Code::FailedPrecondition,
                    ..
                })) if preconditions < HYDRATION_PRECONDITION_RETRIES => preconditions += 1,
                Ok(Err(error)) => {
                    return Err(hydration_failure(hydration_reason(&error), index));
                }
            }
            if tokio::time::Instant::now() >= deadline {
                return Err(hydration_unconfirmed("supervisor_deadline", index));
            }
            tokio::time::sleep_until(
                (tokio::time::Instant::now() + code_timing::CODE_RECONCILE_INTERVAL).min(deadline),
            )
            .await;
        }
    }
}

/// Consecutive precondition refusals tolerated per hydration index.
const HYDRATION_PRECONDITION_RETRIES: u8 = 3;

#[derive(Debug, Eq, PartialEq)]
enum IntentDisposition {
    Retry,
    Fail(&'static str),
}

/// A transient content or Main condition retries; the rest is a typed failure.
fn intent_disposition(error: &crate::transport::InputContentError) -> IntentDisposition {
    if error.retryable() {
        IntentDisposition::Retry
    } else {
        IntentDisposition::Fail(error.code())
    }
}

/// Neutral reason for a supervisor or authorization refusal. Owner text and
/// payloads never enter the reason.
fn hydration_reason(error: &SandboxCallError) -> &'static str {
    match error {
        SandboxCallError::Invalid => "request_invalid",
        SandboxCallError::Authorization(_) | SandboxCallError::Rejected => "authorization_refused",
        SandboxCallError::InvalidReceipt => "invalid_receipt",
        SandboxCallError::Submission { code, .. } => match code {
            tonic::Code::FailedPrecondition => "supervisor_failed_precondition",
            tonic::Code::InvalidArgument => "supervisor_invalid_argument",
            tonic::Code::NotFound => "supervisor_not_found",
            tonic::Code::AlreadyExists => "supervisor_already_exists",
            tonic::Code::PermissionDenied | tonic::Code::Unauthenticated => {
                "supervisor_authority_refused"
            }
            tonic::Code::DataLoss => "supervisor_data_loss",
            tonic::Code::Internal => "supervisor_internal",
            _ => "supervisor_refused",
        },
    }
}

fn hydration_failure(reason: &'static str, index: usize) -> CodePreparationFailure {
    elitea_faults::fault!(
        tracing::Level::WARN,
        code = elitea_faults::codes::SANDBOX_PREPARATION_FAILED,
        event = "code_hydration_failed",
        reason = reason,
        index = index
    );
    CodePreparationFailure::Failed
}

fn hydration_unconfirmed(reason: &'static str, index: usize) -> CodePreparationFailure {
    elitea_faults::fault!(
        tracing::Level::WARN,
        code = elitea_faults::codes::SANDBOX_PREPARATION_FAILED,
        event = "code_hydration_unconfirmed",
        reason = reason,
        index = index
    );
    CodePreparationFailure::Unconfirmed
}

/// Outcome of probing the Wave 7C project dependency cache before preparation.
pub(super) enum CacheLookupDisposition {
    Hit(DependencyBundle),
    Miss { allow_record: bool },
    FailClosed,
}

fn code_cache_identity(
    invocation: &CodeInvocation<'_>,
    profile: &CodeRuntimeProfile,
    config: &crate::config::PythonPreparationConfig,
    job: &PreparationJob,
    packages: &crate::sandbox::code_packages::CodePackagePolicy,
    job_fingerprint: [u8; 32],
    is_native_python: bool,
) -> (
    crate::protocol::elitea::runtime::v1::SandboxBundleKindV1,
    [u8; 32],
) {
    use crate::protocol::elitea::runtime::v1::SandboxBundleKindV1;
    use crate::sandbox::dependency_cache::{
        CARGO_RUNTIME_KIND, DENO_RUNTIME_KIND, DependencyCacheKeyInput, PYODIDE_RUNTIME_KIND,
        SKILL_WHEELS_RUNTIME_KIND, canonical_python_dependency_spec, compute_dependency_cache_key,
    };

    let (bundle_kind, runtime_kind, dep_spec) = match invocation.language {
        CodeLanguage::Python => {
            let runtime = if is_native_python {
                SKILL_WHEELS_RUNTIME_KIND
            } else {
                PYODIDE_RUNTIME_KIND
            };
            let registries = packages.mirrors().map(|m| {
                if is_native_python {
                    m.for_native_python()
                } else {
                    m.for_python()
                }
            });
            let spec = canonical_python_dependency_spec(
                runtime,
                &config.policy_revision,
                invocation.source,
                job.platform(),
                registries.as_ref(),
            );
            (SandboxBundleKindV1::Python, runtime, spec)
        }
        CodeLanguage::JavaScript | CodeLanguage::TypeScript => (
            SandboxBundleKindV1::Native,
            if crate::sandbox::preparation::is_native_node_policy(&profile.policy_revision) {
                crate::sandbox::dependency_cache::NODE_26_RUNTIME_KIND
            } else {
                DENO_RUNTIME_KIND
            },
            job_fingerprint,
        ),
        CodeLanguage::Rust => (
            SandboxBundleKindV1::Native,
            CARGO_RUNTIME_KIND,
            job_fingerprint,
        ),
    };
    let key = compute_dependency_cache_key(&DependencyCacheKeyInput {
        language: job.language(),
        bundle_runtime_kind: runtime_kind,
        platform: job.platform(),
        preparer_image_digest: &config.image_digest,
        preparer_policy_revision: &config.policy_revision,
        execution_image_digest: &profile.image_digest,
        execution_policy_revision: &profile.policy_revision,
        dependency_spec: &dep_spec,
        packages,
        author_lock: invocation.package_lock,
    });
    (bundle_kind, key)
}

#[allow(clippy::too_many_arguments)]
pub(super) async fn lookup_dependency_cache_step(
    content: Option<&crate::transport::InputContentClient>,
    authority: &crate::protocol::control::ClaimBoundSandboxAuthority,
    kind: crate::protocol::elitea::runtime::v1::SandboxBundleKindV1,
    cache_key: &[u8; 32],
    job: &PreparationJob,
    packages: &crate::sandbox::code_packages::CodePackagePolicy,
    author_lock: Option<&std::collections::BTreeMap<String, String>>,
    execution_deadline: tokio::time::Instant,
) -> CacheLookupDisposition {
    use crate::protocol::elitea::runtime::v1::SandboxBundleKindV1;
    use crate::transport::input_content::{DEP_CACHE_RPC_TIMEOUT, SandboxDepCacheError};

    let Some(content) = content else {
        return CacheLookupDisposition::Miss {
            allow_record: false,
        };
    };
    let budget = DEP_CACHE_RPC_TIMEOUT
        .min(execution_deadline.saturating_duration_since(tokio::time::Instant::now()));
    match content
        .lookup_sandbox_dependency_cache(authority, kind, cache_key, budget)
        .await
    {
        Ok(Some(bundle)) => {
            if !job.matches_bundle(&bundle) {
                elitea_faults::fault!(
                    tracing::Level::ERROR,
                    code = elitea_faults::codes::SANDBOX_PREPARATION_INVALID_RECEIPT,
                    event = "sandbox_dep_cache_integrity_refused",
                    reason = "job_bundle_mismatch"
                );
                return CacheLookupDisposition::FailClosed;
            }
            if kind == SandboxBundleKindV1::Python
                && let Err(reason) =
                    crate::sandbox::dependency_cache::verify_cached_python_bundle_allowlist(
                        &bundle,
                        packages,
                        author_lock,
                    )
            {
                elitea_faults::fault!(
                    tracing::Level::ERROR,
                    code = elitea_faults::codes::SANDBOX_PREPARATION_INVALID_RECEIPT,
                    event = "sandbox_dep_cache_integrity_refused",
                    reason = reason
                );
                return CacheLookupDisposition::FailClosed;
            }
            tracing::debug!(
                event = "sandbox_dep_cache_hit",
                "Reused verified cached dependency bundle"
            );
            CacheLookupDisposition::Hit(bundle)
        }
        Ok(None) => CacheLookupDisposition::Miss { allow_record: true },
        Err(SandboxDepCacheError::Unimplemented) => {
            tracing::debug!(
                event = "sandbox_dep_cache_unimplemented",
                "Dependency cache RPC is unimplemented; falling back to fresh preparation"
            );
            CacheLookupDisposition::Miss {
                allow_record: false,
            }
        }
        Err(SandboxDepCacheError::FallbackTransient) => {
            elitea_faults::fault!(
                tracing::Level::WARN,
                code = elitea_faults::codes::SANDBOX_PREPARATION_FAILED,
                event = "sandbox_dep_cache_unavailable",
                reason = "transient_lookup_fallback"
            );
            CacheLookupDisposition::Miss { allow_record: true }
        }
        Err(SandboxDepCacheError::Authority) => {
            elitea_faults::fault!(
                tracing::Level::ERROR,
                code = elitea_faults::codes::SANDBOX_PREPARATION_FAILED,
                event = "sandbox_dep_cache_authority_refused",
                reason = "lookup_authority_rejected"
            );
            CacheLookupDisposition::FailClosed
        }
        Err(SandboxDepCacheError::Integrity) => {
            elitea_faults::fault!(
                tracing::Level::ERROR,
                code = elitea_faults::codes::SANDBOX_PREPARATION_INVALID_RECEIPT,
                event = "sandbox_dep_cache_integrity_refused",
                reason = "lookup_integrity_rejected"
            );
            CacheLookupDisposition::FailClosed
        }
    }
}

pub(super) async fn record_dependency_cache_best_effort(
    content: Option<&crate::transport::InputContentClient>,
    authority: &crate::protocol::control::ClaimBoundSandboxAuthority,
    kind: crate::protocol::elitea::runtime::v1::SandboxBundleKindV1,
    cache_key: &[u8; 32],
    bundle_root: &str,
) {
    let Some(content) = content else {
        return;
    };
    if let Err(error) = content
        .record_sandbox_dependency_cache(authority, kind, cache_key, bundle_root)
        .await
    {
        tracing::warn!(
            event = "sandbox_dep_cache_record_failed",
            error = %error,
            "Best-effort dependency cache record failed"
        );
    }
}

/// Keep lookup, original reconciliation, and fresh acquisition in one tested flow.
async fn resolve_preparation_bundle<'root, Lookup, Acquire, LookupFuture, AcquireFuture>(
    recorded_preparation: bool,
    recorded_code: bool,
    root: Option<&'root str>,
    lookup: Lookup,
    reconcile_or_prepare: Acquire,
) -> Result<DependencyBundle, CodePreparationFailure>
where
    Lookup: FnOnce(&'root str) -> LookupFuture,
    Acquire: FnOnce() -> AcquireFuture,
    LookupFuture: Future<Output = Result<Option<DependencyBundle>, CodePreparationFailure>>,
    AcquireFuture: Future<Output = Result<DependencyBundle, CodePreparationFailure>>,
{
    if !recorded_preparation {
        if let Some(root) = root
            && let Some(bundle) = lookup(root).await?
        {
            return Ok(bundle);
        }
        if recorded_code {
            return Err(CodePreparationFailure::Failed);
        }
    }
    reconcile_or_prepare().await
}

/// #3493: a package lock is enforced only by a preparation job. A node that
/// declares one where no preparation runs (no preparation profile on this
/// worker) fails instead of running with a pin nobody checks.
fn refuse_unenforced_lock(has_lock: bool, prepares: bool) -> Result<(), CodePreparationFailure> {
    if has_lock && !prepares {
        elitea_faults::fault!(
            tracing::Level::WARN,
            code = elitea_faults::codes::SANDBOX_PREPARATION_FAILED,
            event = "code_package_lock_unenforced",
            reason = "no_preparation"
        );
        return Err(CodePreparationFailure::Failed);
    }
    Ok(())
}

/// The typed failure of code the import scan refuses, with its operator line.
/// The line names no import: the text of the run does.
fn node_manifest_refused(
    refused: &crate::sandbox::dependency_cache::JsImportRefusal,
) -> CodePreparationFailure {
    use crate::sandbox::dependency_cache::JsImportRefusal;
    match refused {
        JsImportRefusal::Import(_) => {
            elitea_faults::fault!(
                tracing::Level::WARN,
                code = elitea_faults::codes::PIPELINE_CODE_IMPORT_REFUSED,
                event = "code_node_manifest_rejected"
            );
            CodePreparationFailure::ImportRefused
        }
        JsImportRefusal::Package(_) => {
            elitea_faults::fault!(
                tracing::Level::WARN,
                code = elitea_faults::codes::PIPELINE_CODE_PACKAGE_REFUSED,
                event = "code_node_manifest_rejected"
            );
            CodePreparationFailure::PackageRefused
        }
        JsImportRefusal::Unreadable => {
            elitea_faults::fault!(
                tracing::Level::WARN,
                code = elitea_faults::codes::SANDBOX_PREPARATION_FAILED,
                event = "code_node_manifest_rejected",
                reason = "unsupported_syntax"
            );
            CodePreparationFailure::Failed
        }
    }
}

/// What the author of the node reads after the sentence of a refused import
/// or package (#4666). `CodePreparationFailure` is a finite fact without text,
/// so the line is read from the same scan again.
pub(super) fn refusal_line(failure: CodePreparationFailure, source: &str) -> Option<String> {
    if !matches!(
        failure,
        CodePreparationFailure::ImportRefused | CodePreparationFailure::PackageRefused
    ) {
        return None;
    }
    crate::sandbox::dependency_cache::extract_js_dependency_manifest(source)
        .err()?
        .line()
        .map(str::to_owned)
}

fn is_native_node(invocation: &CodeInvocation<'_>, profile: &CodeRuntimeProfile) -> bool {
    matches!(
        invocation.language,
        CodeLanguage::JavaScript | CodeLanguage::TypeScript
    ) && crate::sandbox::preparation::is_native_node_policy(&profile.policy_revision)
}

fn requires_dependency_preparation(
    invocation: &CodeInvocation<'_>,
    profile: &CodeRuntimeProfile,
) -> bool {
    match invocation.language {
        CodeLanguage::Rust => invocation.dependencies_toml.is_some(),
        CodeLanguage::Python | CodeLanguage::JavaScript | CodeLanguage::TypeScript => {
            profile.preparation.is_some() || profile.preparation_client.is_some()
        }
    }
}

fn requires_dependency_preparation_for(
    invocation: &CodeInvocation<'_>,
    profile: &CodeRuntimeProfile,
    node_manifest: Option<&str>,
) -> bool {
    if let Some(manifest) = node_manifest {
        manifest != "[]" || invocation.package_lock.is_some()
    } else {
        requires_dependency_preparation(invocation, profile)
    }
}

/// Cargo acquisition contains only saved metadata. Ordinary source and state remain execution input.
fn native_acquisition<'a>(
    invocation: &CodeInvocation<'a>,
) -> Result<(crate::sandbox::request::Language, &'a str), GraphError> {
    use crate::sandbox::request::Language;
    match invocation.language {
        CodeLanguage::JavaScript => Ok((Language::JavaScript, invocation.source)),
        CodeLanguage::TypeScript => Ok((Language::TypeScript, invocation.source)),
        CodeLanguage::Rust => Ok((
            Language::Rust,
            invocation.dependencies_toml.ok_or_else(|| {
                failed("Cargo acquisition requires a saved dependency declaration.")
            })?,
        )),
        CodeLanguage::Python => Err(failed(
            "Native dependency acquisition requires its language adapter.",
        )),
    }
}

enum LookupAttempt {
    Retry,
    Final(CodePreparationFailure),
}

/// Retry retryable frozen-lookup errors at the reconcile cadence until `deadline`.
async fn retry_frozen_lookup<T, Op, Fut>(
    deadline: tokio::time::Instant,
    mut attempt: Op,
) -> Result<T, CodePreparationFailure>
where
    Op: FnMut() -> Fut,
    Fut: Future<Output = Result<T, LookupAttempt>>,
{
    loop {
        match attempt().await {
            Ok(value) => return Ok(value),
            Err(LookupAttempt::Final(failure)) => return Err(failure),
            Err(LookupAttempt::Retry) => {}
        }
        if tokio::time::Instant::now() >= deadline {
            return Err(CodePreparationFailure::Unconfirmed);
        }
        tokio::time::sleep_until(
            (tokio::time::Instant::now() + code_timing::CODE_RECONCILE_INTERVAL).min(deadline),
        )
        .await;
    }
}

/// Identity probes per Rust preparation; all are answered by one query.
#[cfg(test)]
pub(super) const PREPARATION_IDENTITY_PROBES_BUDGET: usize = 1;

/// `found` is [preparation, code, compiled] for Rust, or [preparation] otherwise.
fn recorded_identities(is_rust: bool, found: &[bool]) -> (bool, bool) {
    let recorded = found.first().copied().unwrap_or(false);
    let recorded_code = is_rust && !recorded && found.iter().skip(1).any(|found| *found);
    (recorded, recorded_code)
}

pub(super) fn retryable(error: &SandboxCallError) -> bool {
    matches!(
        error,
        SandboxCallError::Authorization(
            crate::transport::control_grpc::ControlGrpcError::Unavailable(_)
        ) | SandboxCallError::Submission {
            code: tonic::Code::Unavailable
                | tonic::Code::DeadlineExceeded
                | tonic::Code::Aborted
                | tonic::Code::ResourceExhausted,
            ..
        }
    )
}

/// The failure of a preparation request that could not be built: the
/// typed allowlist refusal for a Python node under a mirror policy without
/// the Python mirrors (#3666), which `with_registries` refuses (admission
/// checks only the mirror of each declared package, so a Pyodide node under a
/// `PyPI`-only mirror reaches this function), else the generic preparation
/// failure.
fn unbound_failure(
    policy: &crate::sandbox::code_packages::CodePackagePolicy,
    invocation: &CodeInvocation<'_>,
    is_native_python: bool,
) -> CodePreparationFailure {
    let missing_python_mirror = policy.mirrors().is_some_and(|mirrors| {
        if is_native_python {
            !mirrors.has_native_python()
        } else {
            !mirrors.has_python()
        }
    });
    if invocation.language == CodeLanguage::Python && missing_python_mirror {
        CodePreparationFailure::NotAllowed
    } else {
        CodePreparationFailure::Failed
    }
}

/// The typed failure of a failed preparation job (#3667). The supervisor
/// carries a preparer-side refusal as one of a closed set of failure codes
/// (`sandbox::preparation::preparer_failure`); any other code is
/// bounded owner text, not an approved public reason, and stays the generic
/// preparation failure.
fn preparation_failed(code: &str) -> CodePreparationFailure {
    use crate::sandbox::preparation::{PREPARATION_LOCK_MISMATCH, PREPARATION_PACKAGE_NOT_ALLOWED};
    match code {
        PREPARATION_PACKAGE_NOT_ALLOWED => {
            package_refusal("preparer_refused", "");
            CodePreparationFailure::NotAllowed
        }
        PREPARATION_LOCK_MISMATCH => {
            elitea_faults::fault!(
                tracing::Level::WARN,
                code = elitea_faults::codes::PIPELINE_CODE_PACKAGE_LOCK_MISMATCH,
                event = "code_package_lock_mismatch"
            );
            CodePreparationFailure::LockMismatch
        }
        _ => CodePreparationFailure::Failed,
    }
}

/// The operator line of a refused package. `package` is the declared
/// package's registry name, the one fact an operator needs to decide.
fn package_refusal(reason: &'static str, package: &str) {
    elitea_faults::fault!(
        tracing::Level::WARN,
        code = elitea_faults::codes::PIPELINE_CODE_PACKAGE_NOT_ALLOWED,
        event = "code_package_not_allowed",
        reason = reason,
        package = package
    );
}

/// Refuse a declared package outside the run's allowlist (#2969). The
/// worker reads Cargo declarations exactly and JavaScript specifiers by a
/// scan that can only over-refuse; the JavaScript preparer checks its exact
/// import list again. Python discovery needs the interpreter, so the worker
/// declares nothing for Python: the Python preparer applies the list to its
/// discovered requirements and auto-loaded imports before it resolves any
/// of them (#3492).
#[cfg(test)]
fn admit_declared_packages(
    policy: &crate::sandbox::code_packages::CodePackagePolicy,
    invocation: &CodeInvocation<'_>,
    is_native_python: bool,
) -> Result<(), CodePreparationFailure> {
    admit_declared_packages_for(policy, invocation, is_native_python, None)
}

fn declared_node_manifest(manifest: &str) -> Option<Vec<crate::sandbox::code_packages::Declared>> {
    use crate::sandbox::code_packages::{Declared, Ecosystem};
    let entries = crate::sandbox::request::validate_node_dependencies_manifest(manifest).ok()?;
    let mut declared = Vec::with_capacity(entries.len());
    for entry in entries {
        let (ecosystem_str, rest) = entry.split_once(':')?;
        let ecosystem = match ecosystem_str {
            "npm" => Ecosystem::Npm,
            "jsr" => Ecosystem::Jsr,
            _ => return None,
        };
        let head = if rest.starts_with('@') {
            let mut parts = rest.splitn(3, '/');
            let scope = parts.next()?;
            let pkg = parts.next()?;
            format!("{scope}/{pkg}")
        } else {
            rest.split('/').next()?.to_owned()
        };
        let at = if head.starts_with('@') {
            head.get(1..)
                .and_then(|s| s.find('@'))
                .map(|index| index + 1)
        } else {
            head.find('@')
        };
        let (name, spec) = match at {
            Some(index) => (head[..index].to_owned(), Some(head[index + 1..].to_owned())),
            None => (head, None),
        };
        declared.push(Declared {
            ecosystem,
            name,
            spec,
        });
    }
    Some(declared)
}

fn admit_declared_packages_for(
    policy: &crate::sandbox::code_packages::CodePackagePolicy,
    invocation: &CodeInvocation<'_>,
    is_native_python: bool,
    node_manifest: Option<&str>,
) -> Result<(), CodePreparationFailure> {
    use crate::sandbox::code_packages::{declared_crates, declared_javascript};
    if !policy.restricts() {
        return Ok(());
    }
    // Mirror mode without the required Python mirror(s) fails closed:
    // Pyodide requires both `pyodide` and `pypi` (#3666); native CPython
    // requires `pypi`. With the required mirrors, the preparer resolves
    // from them and applies the allowlist (#3492).
    if policy.mirrors().is_some_and(|mirrors| {
        if is_native_python {
            !mirrors.has_native_python()
        } else {
            !mirrors.has_python()
        }
    }) && invocation.language == CodeLanguage::Python
    {
        package_refusal("python_mirror_not_set", "");
        return Err(CodePreparationFailure::NotAllowed);
    }
    let declared = match invocation.language {
        CodeLanguage::Rust => invocation
            .dependencies_toml
            .map_or_else(|| Some(Vec::new()), declared_crates)
            .ok_or(CodePreparationFailure::Failed)?,
        CodeLanguage::JavaScript | CodeLanguage::TypeScript => match node_manifest {
            Some(manifest) => {
                declared_node_manifest(manifest).ok_or(CodePreparationFailure::Failed)?
            }
            None => declared_javascript(invocation.source),
        },
        // The preparer carries the list and refuses there (#3492).
        CodeLanguage::Python => return Ok(()),
    };
    policy.admit(&declared).map_err(|refused| {
        package_refusal("not_listed", &refused.package);
        CodePreparationFailure::NotAllowed
    })
}

fn preparation_cancelled() -> CodePreparationFailure {
    CodePreparationFailure::Cancelled
}

fn refuse_preparation_downgrade(recorded: bool) -> Result<(), GraphError> {
    if recorded {
        return Err(failed(
            "This Code activation already requires Dependency preparation. Restore its preparation profile before retrying.",
        ));
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn invocation<'a>(
        language: CodeLanguage,
        source: &'a str,
        dependencies_toml: Option<&'a str>,
    ) -> CodeInvocation<'a> {
        CodeInvocation {
            activation: [4; 32],
            language,
            platform_client: false,
            source,
            dependencies_toml,
            package_lock: None,
            provenance: crate::agents::graph::code::CodeProvenance::SavedLiteral,
            input_json: b"{}".to_vec(),
            trace: None,
            original: None,
            debug: None,
            workspace: None,
            timeout_ms: None,
        }
    }

    fn allowlist(entries: &[&str]) -> crate::sandbox::code_packages::CodePackagePolicy {
        use crate::protocol::elitea::runtime::v1::{
            WorkerCodePackagesModeV1, WorkerCodePackagesV1,
        };
        crate::sandbox::code_packages::CodePackagePolicy::from_proto(Some(&WorkerCodePackagesV1 {
            mode: WorkerCodePackagesModeV1::Allowlist.into(),
            allow: entries.iter().map(|e| (*e).to_owned()).collect(),
            ..Default::default()
        }))
        .unwrap()
    }

    /// #2969: the check runs on the invocation alone, before
    /// `prepare_python_dependencies` registers a journal entry, looks up a
    /// bundle or asks a Supervisor for a preparation job.
    #[test]
    fn an_allowlist_refuses_an_unlisted_package_before_any_preparation_job() {
        let policy = allowlist(&["crates:itoa@=1.0.18", "npm:is-number"]);
        let rust = |toml| invocation(CodeLanguage::Rust, "", Some(toml));
        assert_eq!(
            admit_declared_packages(
                &policy,
                &rust("[dependencies]\nitoa = \"=1.0.18\"\n"),
                false
            ),
            Ok(())
        );
        for toml in [
            "[dependencies]\nitoa = \"1.0.18\"\n",
            "[dependencies]\nserde = \"1\"\n",
            "[dependencies]\nnumber = { package = \"ryu\", version = \"1\" }\n",
        ] {
            assert_eq!(
                admit_declared_packages(&policy, &rust(toml), false),
                Err(CodePreparationFailure::NotAllowed),
                "{toml}"
            );
        }
        let js = |source| invocation(CodeLanguage::TypeScript, source, None);
        assert_eq!(
            admit_declared_packages(&policy, &js("import n from \"npm:is-number@7\";"), false),
            Ok(())
        );
        assert_eq!(
            admit_declared_packages(&policy, &js("import p from 'npm:left-pad';"), false),
            Err(CodePreparationFailure::NotAllowed)
        );
        // #3492: the worker declares nothing for Python; the preparation
        // request carries the list and the Python preparer applies it.
        for source in ["print(1)", "import numpy"] {
            assert_eq!(
                admit_declared_packages(
                    &policy,
                    &invocation(CodeLanguage::Python, source, None),
                    false
                ),
                Ok(())
            );
        }
        // Open admits everything.
        let open = crate::sandbox::code_packages::CodePackagePolicy::default();
        assert_eq!(
            admit_declared_packages(
                &open,
                &invocation(CodeLanguage::Python, "import numpy", None),
                false
            ),
            Ok(())
        );
        assert_eq!(
            CodePreparationFailure::NotAllowed.code(),
            "pipeline.code_package_not_allowed"
        );
    }

    /// #3490: in mirror mode a package of an ecosystem without a mirror is
    /// refused before any preparation job, as an unlisted one is.
    #[test]
    fn mirror_mode_refuses_an_ecosystem_without_a_mirror_before_any_preparation_job() {
        use crate::protocol::elitea::runtime::v1::{
            WorkerCodePackagesModeV1, WorkerCodePackagesV1,
        };
        let policy = crate::sandbox::code_packages::CodePackagePolicy::from_proto(Some(
            &WorkerCodePackagesV1 {
                mode: WorkerCodePackagesModeV1::Mirror.into(),
                npm_registry: "https://npm.mirror.example/".into(),
                ..Default::default()
            },
        ))
        .unwrap();
        let js = |source| invocation(CodeLanguage::JavaScript, source, None);
        assert_eq!(
            admit_declared_packages(&policy, &js("import p from 'npm:left-pad';"), false),
            Ok(())
        );
        assert_eq!(
            admit_declared_packages(&policy, &js("import p from 'jsr:@std/path';"), false),
            Err(CodePreparationFailure::NotAllowed)
        );
        assert_eq!(
            admit_declared_packages(
                &policy,
                &invocation(
                    CodeLanguage::Rust,
                    "",
                    Some("[dependencies]\nitoa = \"1\"\n")
                ),
                false
            ),
            Err(CodePreparationFailure::NotAllowed)
        );
        // No Python mirror in this policy: every Python preparation is
        // refused before any job, import or not (both Pyodide and CPython).
        for is_native in [false, true] {
            for source in ["import numpy", "print(1)"] {
                assert_eq!(
                    admit_declared_packages(
                        &policy,
                        &invocation(CodeLanguage::Python, source, None),
                        is_native
                    ),
                    Err(CodePreparationFailure::NotAllowed),
                    "native={is_native} {source}"
                );
            }
        }
    }

    /// #3666: with the Pyodide and `PyPI` mirrors, a Python source that
    /// imports goes on to preparation, which resolves from the mirrors and
    /// applies the list there. With `pypi_registry` only, native `CPython` is
    /// admitted while Pyodide fails closed.
    #[test]
    fn mirror_mode_with_the_python_mirrors_admits_a_python_import() {
        use crate::protocol::elitea::runtime::v1::{
            WorkerCodePackagesModeV1, WorkerCodePackagesV1,
        };
        let policy = crate::sandbox::code_packages::CodePackagePolicy::from_proto(Some(
            &WorkerCodePackagesV1 {
                mode: WorkerCodePackagesModeV1::Mirror.into(),
                pyodide_registry: "https://pyodide.mirror.example/".into(),
                pypi_registry: "https://pypi.mirror.example/simple/".into(),
                ..Default::default()
            },
        ))
        .unwrap();
        for source in ["print(1)", "import humanize", "import micropip"] {
            assert_eq!(
                admit_declared_packages(
                    &policy,
                    &invocation(CodeLanguage::Python, source, None),
                    false
                ),
                Ok(()),
                "{source}"
            );
        }
        // JavaScript has no mirror in this policy: refused.
        assert_eq!(
            admit_declared_packages(
                &policy,
                &invocation(
                    CodeLanguage::JavaScript,
                    "import p from 'npm:left-pad';",
                    None
                ),
                false
            ),
            Err(CodePreparationFailure::NotAllowed)
        );
        // `pypi_registry` alone admits native CPython and refuses Pyodide.
        let pypi_only = crate::sandbox::code_packages::CodePackagePolicy::from_proto(Some(
            &WorkerCodePackagesV1 {
                mode: WorkerCodePackagesModeV1::Mirror.into(),
                pypi_registry: "https://pypi.mirror.example/simple/".into(),
                ..Default::default()
            },
        ))
        .unwrap();
        assert_eq!(
            admit_declared_packages(
                &pypi_only,
                &invocation(CodeLanguage::Python, "import humanize", None),
                true
            ),
            Ok(())
        );
        assert_eq!(
            admit_declared_packages(
                &pypi_only,
                &invocation(CodeLanguage::Python, "import humanize", None),
                false
            ),
            Err(CodePreparationFailure::NotAllowed)
        );
    }

    /// #3667: each preparer-side refusal code maps to its typed failure;
    /// any other supervisor code stays the generic preparation failure.
    #[test]
    fn an_unbound_python_request_under_a_mirror_without_python_is_the_typed_refusal() {
        use crate::protocol::elitea::runtime::v1::{
            WorkerCodePackagesModeV1, WorkerCodePackagesV1,
        };
        let npm_only = crate::sandbox::code_packages::CodePackagePolicy::from_proto(Some(
            &WorkerCodePackagesV1 {
                mode: WorkerCodePackagesModeV1::Mirror.into(),
                npm_registry: "https://npm.mirror.example/".into(),
                ..Default::default()
            },
        ))
        .unwrap();
        let python = invocation(CodeLanguage::Python, "print(1)", None);
        let javascript = invocation(CodeLanguage::JavaScript, "", None);
        assert_eq!(
            unbound_failure(&npm_only, &python, false),
            CodePreparationFailure::NotAllowed
        );
        assert_eq!(
            unbound_failure(&npm_only, &python, true),
            CodePreparationFailure::NotAllowed
        );
        assert_eq!(
            unbound_failure(&npm_only, &javascript, false),
            CodePreparationFailure::Failed
        );
        let open = crate::sandbox::code_packages::CodePackagePolicy::default();
        assert_eq!(
            unbound_failure(&open, &python, false),
            CodePreparationFailure::Failed
        );
        let pypi_only = crate::sandbox::code_packages::CodePackagePolicy::from_proto(Some(
            &WorkerCodePackagesV1 {
                mode: WorkerCodePackagesModeV1::Mirror.into(),
                pypi_registry: "https://pypi.mirror.example/simple/".into(),
                ..Default::default()
            },
        ))
        .unwrap();
        assert_eq!(
            unbound_failure(&pypi_only, &python, false),
            CodePreparationFailure::NotAllowed
        );
        assert_eq!(
            unbound_failure(&pypi_only, &python, true),
            CodePreparationFailure::Failed
        );
    }

    /// #4666: the scan's refusal becomes its own failure, and the line is only
    /// for that failure.
    #[test]
    fn a_refused_import_and_a_refused_package_have_their_own_failure() {
        use crate::sandbox::dependency_cache::extract_js_dependency_manifest;
        for (source, failure, code, named) in [
            (
                "const x = require(\"npm:ms\");",
                CodePreparationFailure::ImportRefused,
                "pipeline.code_import_refused",
                "`require(...)`",
            ),
            (
                "import x from \"lodash\";",
                CodePreparationFailure::PackageRefused,
                "pipeline.code_package_refused",
                "`lodash`",
            ),
        ] {
            let refused = extract_js_dependency_manifest(source).unwrap_err();
            assert_eq!(node_manifest_refused(&refused), failure);
            assert_eq!(failure.code(), code);
            assert!(refusal_line(failure, source).unwrap().contains(named));
            assert_eq!(refusal_line(CodePreparationFailure::Failed, source), None);
        }
        let unreadable = extract_js_dependency_manifest("const s = \"x").unwrap_err();
        assert_eq!(
            node_manifest_refused(&unreadable),
            CodePreparationFailure::Failed
        );
    }

    #[test]
    fn preparer_refusals_map_to_their_typed_failures() {
        use crate::sandbox::preparation::{
            PREPARATION_LOCK_MISMATCH, PREPARATION_PACKAGE_NOT_ALLOWED,
        };
        assert_eq!(
            preparation_failed(PREPARATION_PACKAGE_NOT_ALLOWED),
            CodePreparationFailure::NotAllowed
        );
        assert_eq!(
            preparation_failed(PREPARATION_PACKAGE_NOT_ALLOWED).code(),
            "pipeline.code_package_not_allowed"
        );
        assert_eq!(
            preparation_failed(PREPARATION_LOCK_MISMATCH),
            CodePreparationFailure::LockMismatch
        );
        assert_eq!(
            preparation_failed(PREPARATION_LOCK_MISMATCH).code(),
            "pipeline.code_package_lock_mismatch"
        );
        for other in [
            "sandbox.preparation_failed",
            "sandbox.code_failed",
            "sandbox.preparation_unpublished",
            "package_not_allowed",
            "author_lock_mismatch",
            "sandbox.preparation_package_not_allowed ",
            "",
        ] {
            assert_eq!(
                preparation_failed(other),
                CodePreparationFailure::Failed,
                "{other:?}"
            );
            assert_eq!(
                preparation_failed(other).code(),
                "pipeline.code_preparation_failed"
            );
        }
    }

    /// #3493: a lock where no preparation runs fails; without a lock, or
    /// with preparation, the node proceeds.
    #[test]
    fn a_package_lock_without_preparation_is_refused() {
        assert_eq!(
            refuse_unenforced_lock(true, false),
            Err(CodePreparationFailure::Failed)
        );
        assert_eq!(refuse_unenforced_lock(true, true), Ok(()));
        assert_eq!(refuse_unenforced_lock(false, false), Ok(()));
    }

    #[test]
    fn cargo_acquisition_uses_saved_declaration_without_source_or_state() {
        let invocation = CodeInvocation {
            activation: [4; 32],
            language: CodeLanguage::Rust,
            platform_client: false,
            source: "pub fn run() { panic!(\"never acquire this source\"); }",
            dependencies_toml: Some("[dependencies]\nnumber={package='itoa',version='=1.0.18'}\n"),
            package_lock: None,
            provenance: crate::agents::graph::code::CodeProvenance::SavedLiteral,
            input_json: br#"{"private_state":"must not enter acquisition"}"#.to_vec(),
            trace: None,
            original: None,
            debug: None,
            workspace: None,
            timeout_ms: None,
        };
        let (language, source) = native_acquisition(&invocation).unwrap();
        assert_eq!(language, crate::sandbox::request::Language::Rust);
        assert_eq!(source, invocation.dependencies_toml.unwrap());
        assert!(!source.contains("private_state"));
        assert!(!source.contains("panic!"));
        let missing = CodeInvocation {
            dependencies_toml: None,
            ..invocation
        };
        assert!(native_acquisition(&missing).is_err());
    }

    #[tokio::test(start_paused = true)]
    async fn slow_inert_transfer_keeps_the_post_readiness_execution_allowance() {
        let transfer_deadline = observation_deadline(120);
        tokio::time::advance(Duration::from_secs(200)).await;
        assert_eq!(
            transfer_deadline - tokio::time::Instant::now(),
            Duration::from_secs(10)
        );
        let execution_deadline = observation_deadline(30);
        assert_eq!(
            execution_deadline - tokio::time::Instant::now(),
            Duration::from_mins(2)
        );
        tokio::time::advance(Duration::from_mins(2)).await;
        assert!(
            tokio::time::timeout_at(execution_deadline, std::future::pending::<()>())
                .await
                .is_err()
        );
    }

    #[tokio::test(start_paused = true)]
    async fn transfer_and_publication_deadlines_remain_bounded_across_waits() {
        let resolution_deadline = observation_deadline(30);
        tokio::time::advance(Duration::from_secs(100)).await;
        let publication_deadline = observation_deadline(30);
        assert_eq!(
            resolution_deadline - tokio::time::Instant::now(),
            Duration::from_secs(20)
        );
        for _ in 0..3 {
            tokio::time::advance(Duration::from_secs(40)).await;
        }
        assert!(
            tokio::time::timeout_at(publication_deadline, std::future::pending::<()>())
                .await
                .is_err()
        );
    }

    #[test]
    fn recorded_preparation_cannot_downgrade_to_the_image_profile() {
        assert!(refuse_preparation_downgrade(false).is_ok());
        let error = refuse_preparation_downgrade(true).unwrap_err();
        assert!(
            error
                .to_string()
                .contains("Restore its preparation profile")
        );
    }

    #[test]
    fn preparation_retries_only_ambiguous_transport_failures() {
        for code in [
            tonic::Code::Unavailable,
            tonic::Code::DeadlineExceeded,
            tonic::Code::Aborted,
            tonic::Code::ResourceExhausted,
        ] {
            assert!(retryable(&SandboxCallError::coded(code)));
        }
        for code in [
            tonic::Code::NotFound,
            tonic::Code::InvalidArgument,
            tonic::Code::PermissionDenied,
            tonic::Code::FailedPrecondition,
        ] {
            assert!(!retryable(&SandboxCallError::coded(code)));
        }
        assert!(!retryable(&SandboxCallError::InvalidReceipt));
    }
}

#[cfg(test)]
mod safe_preparation_diagnostic_tests {
    use super::*;

    #[test]
    fn owner_failure_text_does_not_enter_a_public_preparation_diagnostic() {
        let raw = "SELECT private_schema; credential=private-token; /private/source";
        let reason = preparation_failed(raw);
        assert_eq!(reason, CodePreparationFailure::Failed);
        assert_eq!(reason.code(), "pipeline.code_preparation_failed");
        let rendered = reason.graph_error().to_string();
        assert!(rendered.contains("Code dependency preparation failed"));
        for secret in ["SELECT", "credential", "private-token", "/private/source"] {
            assert!(!rendered.contains(secret));
        }
    }

    #[test]
    fn cancellation_and_unconfirmed_status_have_distinct_safe_codes() {
        assert_eq!(
            preparation_cancelled().code(),
            "pipeline.code_preparation_cancelled"
        );
        let unconfirmed = CodePreparationFailure::Unconfirmed
            .graph_error()
            .to_string();
        assert!(unconfirmed.contains("could not be confirmed"));
        assert!(unconfirmed.contains("was not restarted"));
        assert!(unconfirmed.contains("reconcile the existing attempt"));
        assert!(!unconfirmed.contains("agent.legacy"));
    }
}

#[cfg(test)]
mod frozen_preparation_flow_tests {
    use super::*;
    use std::cell::Cell;

    fn bundle() -> DependencyBundle {
        crate::sandbox::preparation::frozen_lookup_tests::fixture().1
    }

    #[tokio::test]
    async fn frozen_flow_fresh_exact_hit_bypasses_prepare() {
        let selected = bundle();
        let root = selected.root().to_owned();
        let lookups = Cell::new(0);
        let preparations = Cell::new(0);
        let result = resolve_preparation_bundle(
            false,
            false,
            Some(&root),
            |_| async {
                lookups.set(lookups.get() + 1);
                Ok(Some(selected))
            },
            || async {
                preparations.set(preparations.get() + 1);
                Ok(bundle())
            },
        )
        .await
        .unwrap();
        assert_eq!(result.root(), root);
        assert_eq!((lookups.get(), preparations.get()), (1, 0));
    }

    #[tokio::test]
    async fn frozen_flow_genuine_fresh_miss_can_prepare() {
        let lookups = Cell::new(0);
        let preparations = Cell::new(0);
        let result = resolve_preparation_bundle(
            false,
            false,
            Some(&"c".repeat(64)),
            |_| async {
                lookups.set(lookups.get() + 1);
                Ok(None)
            },
            || async {
                preparations.set(preparations.get() + 1);
                Ok(bundle())
            },
        )
        .await
        .unwrap();
        assert_eq!(result.root(), bundle().root());
        assert_eq!((lookups.get(), preparations.get()), (1, 1));
    }

    #[tokio::test]
    async fn frozen_flow_lookup_errors_never_prepare() {
        for failure in [
            CodePreparationFailure::Failed,
            CodePreparationFailure::Unconfirmed,
        ] {
            let preparations = Cell::new(0);
            let result = resolve_preparation_bundle(
                false,
                false,
                Some(&"c".repeat(64)),
                |_| async { Err(failure) },
                || async {
                    preparations.set(preparations.get() + 1);
                    Ok(bundle())
                },
            )
            .await;
            assert_eq!(result.err(), Some(failure));
            assert_eq!(preparations.get(), 0);
        }
    }

    #[tokio::test]
    async fn frozen_flow_recorded_preparation_keeps_original_reconciliation() {
        let lookups = Cell::new(0);
        let reconciliations = Cell::new(0);
        let original = bundle();
        let original_root = original.root().to_owned();
        let result = resolve_preparation_bundle(
            true,
            true,
            Some(&"c".repeat(64)),
            |_| async {
                lookups.set(lookups.get() + 1);
                Ok(Some(bundle()))
            },
            || async {
                reconciliations.set(reconciliations.get() + 1);
                Ok(original)
            },
        )
        .await
        .unwrap();
        assert_eq!(result.root(), original_root);
        assert_eq!((lookups.get(), reconciliations.get()), (0, 1));
    }

    #[tokio::test]
    async fn frozen_flow_recorded_compile_or_execute_miss_blocks_new_acquisition() {
        for recorded_owner in ["compile", "execute"] {
            for root in [
                None,
                Some("cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"),
            ] {
                let preparations = Cell::new(0);
                let result = resolve_preparation_bundle(
                    false,
                    true,
                    root,
                    |_| async { Ok(None) },
                    || async {
                        preparations.set(preparations.get() + 1);
                        Ok(bundle())
                    },
                )
                .await;
                assert_eq!(
                    result.err(),
                    Some(CodePreparationFailure::Failed),
                    "{recorded_owner}"
                );
                assert_eq!(preparations.get(), 0, "{recorded_owner}");
            }
        }
    }
}

#[cfg(test)]
mod frozen_lookup_retry_tests {
    use super::*;
    use std::cell::Cell;

    #[tokio::test(start_paused = true)]
    async fn frozen_flow_retries_busy_lookup_until_hit() {
        let lookups = Cell::new(0);
        let preparations = Cell::new(0);
        let deadline = tokio::time::Instant::now() + Duration::from_secs(30);
        let started = tokio::time::Instant::now();
        let result = resolve_preparation_bundle(
            false,
            false,
            Some(&"c".repeat(64)),
            |_| async {
                retry_frozen_lookup(deadline, || async {
                    lookups.set(lookups.get() + 1);
                    if lookups.get() < 3 {
                        Err(LookupAttempt::Retry)
                    } else {
                        Ok(Some(
                            crate::sandbox::preparation::frozen_lookup_tests::fixture().1,
                        ))
                    }
                })
                .await
            },
            || async {
                preparations.set(preparations.get() + 1);
                Err(CodePreparationFailure::Failed)
            },
        )
        .await;
        assert!(result.is_ok());
        assert_eq!((lookups.get(), preparations.get()), (3, 0));
        assert_eq!(started.elapsed(), code_timing::CODE_RECONCILE_INTERVAL * 2);
    }

    #[tokio::test(start_paused = true)]
    async fn frozen_lookup_busy_until_deadline_is_unconfirmed_and_bounded() {
        let lookups = Cell::new(0_usize);
        let deadline = tokio::time::Instant::now() + Duration::from_secs(10);
        let result: Result<(), _> = retry_frozen_lookup(deadline, || async {
            lookups.set(lookups.get() + 1);
            Err(LookupAttempt::Retry)
        })
        .await;
        assert_eq!(result.err(), Some(CodePreparationFailure::Unconfirmed));
        assert!(tokio::time::Instant::now() >= deadline);
        // 1 s cadence: at most one attempt per second until the deadline.
        assert!(lookups.get() <= 11, "{}", lookups.get());
    }

    #[tokio::test(start_paused = true)]
    async fn frozen_lookup_terminal_error_is_not_retried() {
        let lookups = Cell::new(0);
        let deadline = tokio::time::Instant::now() + Duration::from_secs(10);
        let result: Result<(), _> = retry_frozen_lookup(deadline, || async {
            lookups.set(lookups.get() + 1);
            Err(LookupAttempt::Final(CodePreparationFailure::Failed))
        })
        .await;
        assert_eq!(result.err(), Some(CodePreparationFailure::Failed));
        assert_eq!(lookups.get(), 1);
    }

    #[test]
    fn identity_probe_fold_matches_sequential_probes() {
        // The three sequential probes this replaced, as a reference model.
        for bits in 0..8_u8 {
            let [prep, code, compiled] = [bits & 1 != 0, bits & 2 != 0, bits & 4 != 0];
            for is_rust in [true, false] {
                let old_recorded = prep;
                let old_code = is_rust && !prep && (code || compiled);
                let found = if is_rust {
                    vec![prep, code, compiled]
                } else {
                    vec![prep]
                };
                assert_eq!(
                    recorded_identities(is_rust, &found),
                    (old_recorded, old_code)
                );
            }
        }
        assert_eq!(PREPARATION_IDENTITY_PROBES_BUDGET, 1);
    }
}

#[cfg(test)]
mod hydration_reason_tests {
    use super::*;
    use crate::transport::InputContentError;

    #[test]
    fn transient_intent_errors_retry_and_the_rest_keep_a_typed_reason() {
        for error in [
            InputContentError::DependencyUnavailable("unavailable"),
            InputContentError::Timeout("timeout"),
        ] {
            assert_eq!(intent_disposition(&error), IntentDisposition::Retry);
        }
        for (error, reason) in [
            (
                InputContentError::AuthorizationFailed("refused"),
                "input_content.authorization_failed",
            ),
            (
                InputContentError::ResourceExhausted("large"),
                "input_content.resource_exhausted",
            ),
            (
                InputContentError::InvalidInput("shape"),
                "input_content.invalid_response",
            ),
        ] {
            assert_eq!(intent_disposition(&error), IntentDisposition::Fail(reason));
        }
    }

    #[test]
    fn supervisor_reasons_are_static_and_carry_no_owner_text() {
        use tonic::Code;
        for (error, reason) in [
            (SandboxCallError::Invalid, "request_invalid"),
            (SandboxCallError::Rejected, "authorization_refused"),
            (SandboxCallError::InvalidReceipt, "invalid_receipt"),
            (
                SandboxCallError::coded(Code::FailedPrecondition),
                "supervisor_failed_precondition",
            ),
            (
                SandboxCallError::coded(Code::DataLoss),
                "supervisor_data_loss",
            ),
            (SandboxCallError::coded(Code::Unknown), "supervisor_refused"),
        ] {
            assert_eq!(hydration_reason(&error), reason);
        }
    }

    #[test]
    fn hydration_failures_settle_as_the_typed_preparation_failure() {
        assert_eq!(
            hydration_failure("supervisor_data_loss", 3).code(),
            "pipeline.code_preparation_failed"
        );
        assert_eq!(
            hydration_unconfirmed("supervisor_deadline", 3).code(),
            "pipeline.code_preparation_unconfirmed"
        );
    }
}

#[cfg(test)]
mod dependency_cache_step_tests {
    use super::*;
    #[cfg(feature = "sandbox-supervisor")]
    use crate::sandbox::dependency_bundle::{BundleContent, DependencyBundleFile, hex};
    use crate::sandbox::native_bundle::NativePlatform;
    use crate::sandbox::preparation::PYTHON_NATIVE_PREPARATION_POLICY_REVISION;

    fn arm64() -> NativePlatform {
        NativePlatform {
            os: "linux".into(),
            arch: "arm64".into(),
            abi: "gnu".into(),
        }
    }

    #[cfg(feature = "sandbox-supervisor")]
    fn skill_bundle(reqs: &[String]) -> DependencyBundle {
        let files = vec![
            DependencyBundleFile {
                name: "elitea-python-lock.json".to_owned(),
                bytes: 2,
                sha256: "b".repeat(64),
            },
            DependencyBundleFile {
                name: "skill-wheels.tar".to_owned(),
                bytes: 10,
                sha256: "c".repeat(64),
            },
        ];
        let content = serde_json::to_vec(&BundleContent {
            revision: 1,
            runtime: "cpython-3.12-skill-wheels",
            requirements: reqs,
            files: &files,
        })
        .unwrap();
        let root = hex(ring::digest::digest(&ring::digest::SHA256, &content).as_ref());
        let bytes = serde_json::to_vec(&serde_json::json!({
            "revision": 1,
            "runtime": "cpython-3.12-skill-wheels",
            "requirements": reqs,
            "files": files,
            "digest": root,
        }))
        .unwrap();
        DependencyBundle::parse(&bytes, &root).unwrap()
    }

    fn profile(language: CodeLanguage, policy: &str) -> CodeRuntimeProfile {
        CodeRuntimeProfile {
            language,
            platform_client: None,
            image_digest: format!("sha256:{}", "d".repeat(64)),
            policy_revision: policy.into(),
            timeout_seconds: 60,
            client: crate::sandbox::client::SandboxClient::from_channel(
                tonic::transport::Endpoint::from_static("http://127.0.0.1:1").connect_lazy(),
                "dns:exec.fixture".into(),
                Duration::from_secs(30),
            )
            .unwrap(),
            preparation: None,
            preparation_client: None,
            compiled_profile: None,
            slots: elitea_agent_runtime::graph::fanout::admission::CodeSlots::new(1),
            slot_target: "exec.fixture:443".into(),
        }
    }

    fn prep_cfg(policy: &str) -> crate::config::PythonPreparationConfig {
        crate::config::PythonPreparationConfig {
            native_platform: Some(arm64()),
            target: "prep.fixture:443".into(),
            audience: "dns:prep.fixture".into(),
            image_digest: format!("sha256:{}", "a".repeat(64)),
            policy_revision: policy.into(),
            timeout_seconds: 60,
        }
    }

    fn py_inv(source: &str) -> CodeInvocation<'_> {
        CodeInvocation {
            activation: [1; 32],
            language: CodeLanguage::Python,
            platform_client: false,
            source,
            dependencies_toml: None,
            package_lock: None,
            provenance: crate::agents::graph::code::CodeProvenance::SavedLiteral,
            input_json: b"{}".to_vec(),
            trace: None,
            original: None,
            debug: None,
            workspace: None,
            timeout_ms: None,
        }
    }

    fn rust_inv<'a>(source: &'a str, deps: &'a str) -> CodeInvocation<'a> {
        CodeInvocation {
            activation: [3; 32],
            language: CodeLanguage::Rust,
            platform_client: false,
            source,
            dependencies_toml: Some(deps),
            package_lock: None,
            provenance: crate::agents::graph::code::CodeProvenance::SavedLiteral,
            input_json: b"{}".to_vec(),
            trace: None,
            original: None,
            debug: None,
            workspace: None,
            timeout_ms: None,
        }
    }

    fn build_node_cache_job(
        lang: crate::sandbox::request::Language,
        p_cfg: &crate::config::PythonPreparationConfig,
        e_prof: &CodeRuntimeProfile,
        pkg: &crate::sandbox::code_packages::CodePackagePolicy,
        lock: Option<&std::collections::BTreeMap<String, String>>,
    ) -> PreparationJob {
        PreparationJob::new_native(
            lang,
            r#"["npm:lodash@4.17.21"]"#.to_owned(),
            p_cfg.image_digest.clone(),
            p_cfg.policy_revision.clone(),
            p_cfg.timeout_seconds,
            p_cfg.native_platform.clone().unwrap(),
            e_prof.image_digest.clone(),
            e_prof.policy_revision.clone(),
        )
        .unwrap()
        .with_packages(pkg)
        .unwrap()
        .with_registries(pkg)
        .unwrap()
        .with_author_lock(lock)
        .unwrap()
    }

    fn node_profile_for(lang: CodeLanguage, img: &str) -> CodeRuntimeProfile {
        let mut p = profile(
            lang,
            crate::sandbox::preparation::NODE_NATIVE_POLICY_REVISION,
        );
        p.image_digest = format!("sha256:{}", img.repeat(64));
        p
    }

    fn node_prep_for(
        timeout: u32,
        img: &str,
        arch: &str,
    ) -> crate::config::PythonPreparationConfig {
        crate::config::PythonPreparationConfig {
            native_platform: Some(NativePlatform {
                os: "linux".into(),
                arch: arch.into(),
                abi: "gnu".into(),
            }),
            target: "prep.fixture:443".into(),
            audience: "dns:prep.fixture".into(),
            image_digest: format!("sha256:{}", img.repeat(64)),
            policy_revision: crate::sandbox::preparation::NODE_NATIVE_PREPARATION_POLICY_REVISION
                .into(),
            timeout_seconds: timeout,
        }
    }

    fn node_key_of(
        inv: &CodeInvocation<'_>,
        ep: &CodeRuntimeProfile,
        pc: &crate::config::PythonPreparationConfig,
        j: &PreparationJob,
        pkg: &crate::sandbox::code_packages::CodePackagePolicy,
    ) -> [u8; 32] {
        code_cache_identity(inv, ep, pc, j, pkg, j.fingerprint().unwrap(), false).1
    }

    #[tokio::test]
    async fn node_26_cache_key_hits_across_scripts_and_separates_boundaries() {
        let open = crate::sandbox::code_packages::CodePackagePolicy::default();
        let js_prof = node_profile_for(CodeLanguage::JavaScript, "d");
        let p60 = node_prep_for(60, "a", "arm64");
        let job_a = build_node_cache_job(
            crate::sandbox::request::Language::JavaScript,
            &p60,
            &js_prof,
            &open,
            None,
        );
        let mut inv_a = py_inv("import _ from 'npm:lodash@4.17.21'; export default 1;");
        inv_a.language = CodeLanguage::JavaScript;
        inv_a.timeout_ms = Some(30_000);
        let mut inv_b = py_inv("import _ from 'npm:lodash@4.17.21'; export default 2;");
        inv_b.language = CodeLanguage::JavaScript;
        inv_b.timeout_ms = Some(90_000);
        let k_a = node_key_of(&inv_a, &js_prof, &p60, &job_a, &open);
        assert_eq!(k_a, node_key_of(&inv_b, &js_prof, &p60, &job_a, &open));

        // JS vs TS and Deno vs Node.
        let ts_prof = node_profile_for(CodeLanguage::TypeScript, "d");
        let job_ts = build_node_cache_job(
            crate::sandbox::request::Language::TypeScript,
            &p60,
            &ts_prof,
            &open,
            None,
        );
        let mut inv_ts = py_inv("import _ from 'npm:lodash@4.17.21'; export default 1;");
        inv_ts.language = CodeLanguage::TypeScript;
        assert_ne!(k_a, node_key_of(&inv_ts, &ts_prof, &p60, &job_ts, &open));
        let deno_prof = profile(CodeLanguage::JavaScript, "deno-native-v2");
        let deno_prep = prep_cfg("javascript-preparation-v1");
        assert_ne!(
            k_a,
            node_key_of(&inv_a, &deno_prof, &deno_prep, &job_a, &open)
        );

        // config.timeout_seconds, platform, preparer image, execution image.
        for (p_cfg, e_prof) in [
            (node_prep_for(90, "a", "arm64"), js_prof.clone()),
            (node_prep_for(60, "a", "amd64"), js_prof.clone()),
            (node_prep_for(60, "c", "arm64"), js_prof.clone()),
            (p60.clone(), node_profile_for(CodeLanguage::JavaScript, "e")),
        ] {
            let j = build_node_cache_job(
                crate::sandbox::request::Language::JavaScript,
                &p_cfg,
                &e_prof,
                &open,
                None,
            );
            assert_ne!(k_a, node_key_of(&inv_a, &e_prof, &p_cfg, &j, &open));
        }
    }

    #[tokio::test]
    async fn node_26_cache_key_separates_packages_registries_and_author_lock() {
        use crate::protocol::elitea::runtime::v1::{
            WorkerCodePackagesModeV1, WorkerCodePackagesV1,
        };
        let open = crate::sandbox::code_packages::CodePackagePolicy::default();
        let js_prof = node_profile_for(CodeLanguage::JavaScript, "d");
        let p60 = node_prep_for(60, "a", "arm64");
        let job_a = build_node_cache_job(
            crate::sandbox::request::Language::JavaScript,
            &p60,
            &js_prof,
            &open,
            None,
        );
        let mut inv = py_inv("import _ from 'npm:lodash@4.17.21'; export default 1;");
        inv.language = CodeLanguage::JavaScript;
        let k_a = code_cache_identity(
            &inv,
            &js_prof,
            &p60,
            &job_a,
            &open,
            job_a.fingerprint().unwrap(),
            false,
        )
        .1;

        let allow_lodash = crate::sandbox::code_packages::CodePackagePolicy::from_proto(Some(
            &WorkerCodePackagesV1 {
                mode: WorkerCodePackagesModeV1::Allowlist.into(),
                allow: vec!["npm:lodash".into()],
                ..Default::default()
            },
        ))
        .unwrap();
        let mirror_npm = crate::sandbox::code_packages::CodePackagePolicy::from_proto(Some(
            &WorkerCodePackagesV1 {
                mode: WorkerCodePackagesModeV1::Mirror.into(),
                npm_registry: "https://npm.mirror.example/".into(),
                ..Default::default()
            },
        ))
        .unwrap();
        let lock = std::collections::BTreeMap::from([(
            "lodash@4.17.21".to_owned(),
            "sha512-abc".to_owned(),
        )]);
        for (pkg, lock_opt) in [
            (&allow_lodash, None),
            (&mirror_npm, None),
            (&open, Some(&lock)),
        ] {
            let j = build_node_cache_job(
                crate::sandbox::request::Language::JavaScript,
                &p60,
                &js_prof,
                pkg,
                lock_opt,
            );
            inv.package_lock = lock_opt;
            let k = code_cache_identity(
                &inv,
                &js_prof,
                &p60,
                &j,
                pkg,
                j.fingerprint().unwrap(),
                false,
            )
            .1;
            assert_ne!(k_a, k);
        }
    }

    #[tokio::test]
    async fn node_zero_dep_fast_path_skips_unless_import_or_lock_present() {
        let js_prof = profile(
            CodeLanguage::JavaScript,
            crate::sandbox::preparation::NODE_NATIVE_POLICY_REVISION,
        );
        let mut inv = py_inv(
            "// \"npm:evil-comment\"\nimport _ from 'npm:lodash@4.17.21'; export default 1;",
        );
        inv.language = CodeLanguage::JavaScript;
        assert!(is_native_node(&inv, &js_prof));
        assert!(!requires_dependency_preparation_for(
            &inv,
            &js_prof,
            Some("[]")
        ));
        assert!(requires_dependency_preparation_for(
            &inv,
            &js_prof,
            Some(r#"["npm:lodash@4.17.21"]"#)
        ));
        let policy = crate::sandbox::code_packages::CodePackagePolicy::from_proto(Some(
            &crate::protocol::elitea::runtime::v1::WorkerCodePackagesV1 {
                mode: crate::protocol::elitea::runtime::v1::WorkerCodePackagesModeV1::Allowlist
                    .into(),
                allow: vec!["npm:lodash".into()],
                ..Default::default()
            },
        ))
        .unwrap();
        assert_eq!(
            admit_declared_packages_for(&policy, &inv, false, Some(r#"["npm:lodash@4.17.21"]"#)),
            Ok(())
        );
        assert_eq!(
            admit_declared_packages_for(&policy, &inv, false, Some(r#"["npm:left-pad@1.3.0"]"#)),
            Err(CodePreparationFailure::NotAllowed)
        );
        // BUG-03: semver ranges containing spaces keep the full spec intact.
        let make_allowlist = |entries: &[&str]| {
            crate::sandbox::code_packages::CodePackagePolicy::from_proto(Some(
                &crate::protocol::elitea::runtime::v1::WorkerCodePackagesV1 {
                    mode: crate::protocol::elitea::runtime::v1::WorkerCodePackagesModeV1::Allowlist
                        .into(),
                    allow: entries.iter().map(|entry| (*entry).to_owned()).collect(),
                    ..Default::default()
                },
            ))
            .unwrap()
        };
        let exact_range = make_allowlist(&["npm:@scope/pkg@>=1.0.0 <2.0.0"]);
        let truncated_range = make_allowlist(&["npm:@scope/pkg@>=1.0.0"]);
        let range_manifest = r#"["npm:@scope/pkg@>=1.0.0 <2.0.0/sub/file.js"]"#;
        assert_eq!(
            admit_declared_packages_for(&exact_range, &inv, false, Some(range_manifest)),
            Ok(())
        );
        assert_eq!(
            admit_declared_packages_for(&truncated_range, &inv, false, Some(range_manifest)),
            Err(CodePreparationFailure::NotAllowed)
        );
        let lock = std::collections::BTreeMap::from([(
            "lodash@4.17.21".to_owned(),
            "sha512-x".to_owned(),
        )]);
        inv.package_lock = Some(&lock);
        assert!(requires_dependency_preparation_for(
            &inv,
            &js_prof,
            Some("[]")
        ));
    }

    #[tokio::test]
    async fn code_cache_identity_hits_across_python_and_rust_script_bodies() {
        let packages = crate::sandbox::code_packages::CodePackagePolicy::default();
        let py_prof = profile(CodeLanguage::Python, "python-native-v1");
        let py_prep = prep_cfg(PYTHON_NATIVE_PREPARATION_POLICY_REVISION);
        let py_job = |source: &str| {
            PreparationJob::new_skill_python(
                source.to_owned(),
                py_prep.image_digest.clone(),
                py_prep.policy_revision.clone(),
                py_prep.timeout_seconds,
            )
            .unwrap()
            .with_platform(arm64())
            .unwrap()
        };
        let (_, k_py1) = code_cache_identity(
            &py_inv("import yaml\nprint(1)\n"),
            &py_prof,
            &py_prep,
            &py_job("import yaml\nprint(1)\n"),
            &packages,
            [1; 32],
            true,
        );
        let (_, k_py2) = code_cache_identity(
            &py_inv("import yaml\n# other body\nprint(2)\n"),
            &py_prof,
            &py_prep,
            &py_job("import yaml\n# other body\nprint(2)\n"),
            &packages,
            [2; 32],
            true,
        );
        assert_eq!(k_py1, k_py2);

        let rust_prof = profile(CodeLanguage::Rust, "rust-offline-v2");
        let rust_prep = prep_cfg("rust-preparation-v1");
        let deps = "[dependencies]\nitoa = \"=1.0.18\"\n";
        let rust_job = PreparationJob::new_native(
            crate::sandbox::request::Language::Rust,
            deps.to_owned(),
            rust_prep.image_digest.clone(),
            rust_prep.policy_revision.clone(),
            rust_prep.timeout_seconds,
            arm64(),
            rust_prof.image_digest.clone(),
            rust_prof.policy_revision.clone(),
        )
        .unwrap();
        let fp = rust_job.fingerprint().unwrap();
        let (_, k_rust1) = code_cache_identity(
            &rust_inv("pub fn run() { let _ = 1; }", deps),
            &rust_prof,
            &rust_prep,
            &rust_job,
            &packages,
            fp,
            false,
        );
        let (_, k_rust2) = code_cache_identity(
            &rust_inv("pub fn run() { let _ = 2; }", deps),
            &rust_prof,
            &rust_prep,
            &rust_job,
            &packages,
            fp,
            false,
        );
        assert_eq!(k_rust1, k_rust2);
    }

    #[cfg(feature = "sandbox-supervisor")]
    enum FakeCacheMode {
        Hit(DependencyBundle),
        Miss,
        Err(tonic::Code),
    }

    #[cfg(feature = "sandbox-supervisor")]
    struct FakeCacheRpc(FakeCacheMode);

    #[cfg(feature = "sandbox-supervisor")]
    #[tonic::async_trait]
    impl crate::transport::input_content::content_fake::ContentFake for FakeCacheRpc {
        async fn lookup_sandbox_dependency_cache(
            &self,
            _: tonic::Request<
                crate::protocol::elitea::runtime::v1::LookupSandboxDependencyCacheRequestV1,
            >,
        ) -> Result<
            tonic::Response<
                crate::protocol::elitea::runtime::v1::LookupSandboxDependencyCacheResponseV1,
            >,
            tonic::Status,
        > {
            use crate::protocol::elitea::runtime::v1::LookupSandboxDependencyCacheResponseV1;
            match &self.0 {
                FakeCacheMode::Hit(bundle) => Ok(tonic::Response::new(
                    LookupSandboxDependencyCacheResponseV1 {
                        hit: true,
                        bundle_root: bundle.root().to_owned(),
                        bundle_json: bundle.record_json().to_vec(),
                    },
                )),
                FakeCacheMode::Miss => Ok(tonic::Response::new(
                    LookupSandboxDependencyCacheResponseV1 {
                        hit: false,
                        bundle_root: String::new(),
                        bundle_json: Vec::new(),
                    },
                )),
                FakeCacheMode::Err(code) => Err(tonic::Status::new(*code, "test")),
            }
        }
        async fn record_sandbox_dependency_cache(
            &self,
            _: tonic::Request<
                crate::protocol::elitea::runtime::v1::RecordSandboxDependencyCacheRequestV1,
            >,
        ) -> Result<
            tonic::Response<
                crate::protocol::elitea::runtime::v1::RecordSandboxDependencyCacheResponseV1,
            >,
            tonic::Status,
        > {
            Err(tonic::Status::unavailable("record outage"))
        }
    }

    #[cfg(feature = "sandbox-supervisor")]
    fn fake_cache_client(mode: FakeCacheMode) -> crate::transport::InputContentClient {
        crate::transport::InputContentClient::with_rpc(
            FakeCacheRpc(mode),
            crate::transport::input_content::InputContentConfig {
                origin: "https://content.internal".into(),
                deadline: Duration::from_secs(1),
                max_materialized_bytes: 1024,
            },
        )
        .unwrap()
    }

    #[cfg(feature = "sandbox-supervisor")]
    #[tokio::test]
    async fn lookup_step_classifies_hit_miss_fallback_and_fail_closed() {
        use crate::protocol::control::ClaimBoundSandboxAuthority;
        use crate::protocol::elitea::runtime::v1::{
            SandboxBundleKindV1, WorkerCodePackagesModeV1, WorkerCodePackagesV1,
        };

        let authority = ClaimBoundSandboxAuthority::original_code_visit_conformance_fixture();
        let job = PreparationJob::new_skill_python(
            "import yaml\n".to_owned(),
            format!("sha256:{}", "a".repeat(64)),
            PYTHON_NATIVE_PREPARATION_POLICY_REVISION.to_owned(),
            60,
        )
        .unwrap()
        .with_platform(arm64())
        .unwrap();
        let allow_yaml = crate::sandbox::code_packages::CodePackagePolicy::from_proto(Some(
            &WorkerCodePackagesV1 {
                mode: WorkerCodePackagesModeV1::Allowlist.into(),
                allow: vec!["pypi:pyyaml".into()],
                ..Default::default()
            },
        ))
        .unwrap();
        let deadline = tokio::time::Instant::now() + Duration::from_secs(30);
        let key = [7_u8; 32];
        let probe = |mode| {
            let client = fake_cache_client(mode);
            let authority = &authority;
            let job = &job;
            let allow_yaml = &allow_yaml;
            async move {
                lookup_dependency_cache_step(
                    Some(&client),
                    authority,
                    SandboxBundleKindV1::Python,
                    &key,
                    job,
                    allow_yaml,
                    None,
                    deadline,
                )
                .await
            }
        };

        assert!(matches!(
            probe(FakeCacheMode::Hit(skill_bundle(&["pyyaml".into()]))).await,
            CacheLookupDisposition::Hit(_)
        ));
        assert!(matches!(
            probe(FakeCacheMode::Hit(skill_bundle(&[
                "pyyaml".into(),
                "evilpkg".into()
            ])))
            .await,
            CacheLookupDisposition::FailClosed
        ));
        assert!(matches!(
            probe(FakeCacheMode::Miss).await,
            CacheLookupDisposition::Miss { allow_record: true }
        ));
        assert!(matches!(
            probe(FakeCacheMode::Err(tonic::Code::Unimplemented)).await,
            CacheLookupDisposition::Miss {
                allow_record: false
            }
        ));
        assert!(matches!(
            probe(FakeCacheMode::Err(tonic::Code::Unavailable)).await,
            CacheLookupDisposition::Miss { allow_record: true }
        ));
        for code in [
            tonic::Code::PermissionDenied,
            tonic::Code::Unauthenticated,
            tonic::Code::InvalidArgument,
            tonic::Code::DataLoss,
            tonic::Code::Internal,
        ] {
            assert!(
                matches!(
                    probe(FakeCacheMode::Err(code)).await,
                    CacheLookupDisposition::FailClosed
                ),
                "{code:?}"
            );
        }
        record_dependency_cache_best_effort(
            Some(&fake_cache_client(FakeCacheMode::Err(
                tonic::Code::Unavailable,
            ))),
            &authority,
            SandboxBundleKindV1::Python,
            &key,
            &"a".repeat(64),
        )
        .await;
    }
}
