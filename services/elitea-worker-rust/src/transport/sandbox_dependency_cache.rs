//! Project-scoped sandbox dependency bundle cache RPCs on the claim-bound content channel.

use super::*;
use crate::protocol::control::ClaimBoundSandboxAuthority;
use crate::protocol::elitea::runtime::v1::{
    LookupSandboxDependencyCacheRequestV1, RecordSandboxDependencyCacheRequestV1,
    SandboxBundleKindV1,
};
use crate::sandbox::dependency_bundle::{DependencyBundle, valid_digest};

const MAX_CACHE_BUNDLE_JSON_BYTES: usize = 128 * 1024;
/// Bounded wall-time cap for both dependency cache lookups and best-effort records.
pub(crate) const DEP_CACHE_RPC_TIMEOUT: Duration = Duration::from_secs(5);

/// Classified dependency-cache failure. Callers fall back to fresh preparation
/// only for `Unimplemented` and `FallbackTransient`; `Authority` and `Integrity`
/// always fail closed.
#[derive(Debug, Clone, Copy, Eq, PartialEq, thiserror::Error)]
pub(crate) enum SandboxDepCacheError {
    #[error("sandbox dependency cache RPC is unimplemented")]
    Unimplemented,
    #[error("sandbox dependency cache is temporarily unavailable")]
    FallbackTransient,
    #[error("sandbox dependency cache authorization was rejected")]
    Authority,
    #[error("sandbox dependency cache integrity check failed")]
    Integrity,
}

impl InputContentClient {
    /// Look up a cached dependency bundle by exact 32-byte domain-separated cache key
    /// under the live execution claim. Parses and verifies the returned metadata before
    /// returning `Ok(Some(bundle))`.
    ///
    /// # Errors
    /// Returns [`SandboxDepCacheError`] distinguishing safe fallback (`Unimplemented`,
    /// `FallbackTransient`) from fail-closed (`Authority`, `Integrity`) outcomes.
    pub(crate) async fn lookup_sandbox_dependency_cache(
        &self,
        authority: &ClaimBoundSandboxAuthority,
        kind: SandboxBundleKindV1,
        cache_key: &[u8; 32],
        timeout_budget: Duration,
    ) -> Result<Option<DependencyBundle>, SandboxDepCacheError> {
        if kind == SandboxBundleKindV1::Unspecified {
            return Err(SandboxDepCacheError::Integrity);
        }
        let (execution_id, generation, claim_id, fence) = authority.intent_content_binding();
        let request = claim_request(
            LookupSandboxDependencyCacheRequestV1 {
                scope: Some(content_scope(execution_id, generation)),
                kind: kind.into(),
                cache_key: cache_key.to_vec(),
            },
            claim_id,
            fence,
        )
        .ok_or(SandboxDepCacheError::Authority)?;
        let effective = self.config.deadline.min(timeout_budget);
        if effective.is_zero() {
            return Err(SandboxDepCacheError::FallbackTransient);
        }
        let mut rpc = self.rpc();
        let response = timeout(effective, rpc.lookup_sandbox_dependency_cache(request))
            .await
            .map_err(|_| SandboxDepCacheError::FallbackTransient)?
            .map_err(|status| classify_status(&status))?
            .into_inner();
        parse_lookup_response(
            kind,
            response.hit,
            &response.bundle_root,
            &response.bundle_json,
        )
    }

    /// Best-effort index record associating `cache_key` with an already-committed
    /// `bundle_root` under the claim's project scope.
    ///
    /// # Errors
    /// Returns [`SandboxDepCacheError`] when the RPC or validation fails. Callers must
    /// not fail an already-completed preparation on record failure.
    pub(crate) async fn record_sandbox_dependency_cache(
        &self,
        authority: &ClaimBoundSandboxAuthority,
        kind: SandboxBundleKindV1,
        cache_key: &[u8; 32],
        bundle_root: &str,
    ) -> Result<bool, SandboxDepCacheError> {
        if kind == SandboxBundleKindV1::Unspecified || !valid_digest(bundle_root) {
            return Err(SandboxDepCacheError::Integrity);
        }
        let (execution_id, generation, claim_id, fence) = authority.intent_content_binding();
        let request = claim_request(
            RecordSandboxDependencyCacheRequestV1 {
                scope: Some(content_scope(execution_id, generation)),
                kind: kind.into(),
                cache_key: cache_key.to_vec(),
                bundle_root: bundle_root.to_owned(),
            },
            claim_id,
            fence,
        )
        .ok_or(SandboxDepCacheError::Authority)?;
        let effective = self.config.deadline.min(DEP_CACHE_RPC_TIMEOUT);
        let mut rpc = self.rpc();
        let response = timeout(effective, rpc.record_sandbox_dependency_cache(request))
            .await
            .map_err(|_| SandboxDepCacheError::FallbackTransient)?
            .map_err(|status| classify_status(&status))?
            .into_inner();
        Ok(response.recorded)
    }
}

fn parse_lookup_response(
    expected_kind: SandboxBundleKindV1,
    hit: bool,
    bundle_root: &str,
    bundle_json: &[u8],
) -> Result<Option<DependencyBundle>, SandboxDepCacheError> {
    if !hit {
        return if bundle_root.is_empty() && bundle_json.is_empty() {
            Ok(None)
        } else {
            Err(SandboxDepCacheError::Integrity)
        };
    }
    if !valid_digest(bundle_root)
        || bundle_json.is_empty()
        || bundle_json.len() > MAX_CACHE_BUNDLE_JSON_BYTES
    {
        return Err(SandboxDepCacheError::Integrity);
    }
    let bundle = DependencyBundle::parse(bundle_json, bundle_root)
        .map_err(|_| SandboxDepCacheError::Integrity)?;
    if bundle.kind() != expected_kind {
        return Err(SandboxDepCacheError::Integrity);
    }
    Ok(Some(bundle))
}

fn classify_status(status: &Status) -> SandboxDepCacheError {
    match status.code() {
        Code::Unimplemented => SandboxDepCacheError::Unimplemented,
        Code::Unavailable | Code::DeadlineExceeded => SandboxDepCacheError::FallbackTransient,
        Code::Unauthenticated | Code::PermissionDenied => SandboxDepCacheError::Authority,
        _ => SandboxDepCacheError::Integrity,
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[cfg(feature = "sandbox-supervisor")]
    use crate::protocol::elitea::runtime::v1::{
        LookupSandboxDependencyCacheResponseV1, RecordSandboxDependencyCacheResponseV1,
    };
    use crate::sandbox::dependency_bundle::{BundleContent, DependencyBundleFile};
    #[cfg(feature = "sandbox-supervisor")]
    use crate::transport::input_content::content_fake::{ContentFake, claim_of};

    fn python_bundle() -> (String, Vec<u8>) {
        let files = vec![DependencyBundleFile {
            name: "elitea-python-lock.json".to_owned(),
            bytes: 2,
            sha256: "b".repeat(64),
        }];
        let reqs = vec!["pyyaml>=6.0".to_owned()];
        let content = serde_json::to_vec(&BundleContent {
            revision: 1,
            runtime: "cpython-3.12-skill-wheels",
            requirements: &reqs,
            files: &files,
        })
        .unwrap();
        let root = digest_hex(digest::digest(&digest::SHA256, &content).as_ref());
        let bytes = serde_json::to_vec(&serde_json::json!({
            "revision": 1,
            "runtime": "cpython-3.12-skill-wheels",
            "requirements": reqs,
            "files": files,
            "digest": root,
        }))
        .unwrap();
        (root, bytes)
    }

    fn digest_hex(value: &[u8]) -> String {
        const DIGITS: &[u8; 16] = b"0123456789abcdef";
        value
            .iter()
            .flat_map(|byte| {
                [
                    char::from(DIGITS[usize::from(byte >> 4)]),
                    char::from(DIGITS[usize::from(byte & 15)]),
                ]
            })
            .collect()
    }

    #[cfg(feature = "sandbox-supervisor")]
    enum FakeMode {
        Hit(String, Vec<u8>),
        MissDirty,
        MissClean,
        Status(Code),
        Hang,
    }

    #[cfg(feature = "sandbox-supervisor")]
    struct CacheRpc(FakeMode);

    #[cfg(feature = "sandbox-supervisor")]
    #[tonic::async_trait]
    impl ContentFake for CacheRpc {
        async fn lookup_sandbox_dependency_cache(
            &self,
            request: tonic::Request<LookupSandboxDependencyCacheRequestV1>,
        ) -> Result<tonic::Response<LookupSandboxDependencyCacheResponseV1>, Status> {
            let (claim, fence) = claim_of(&request);
            assert_ne!(claim, "");
            assert_eq!(fence.len(), 32);
            assert_eq!(request.get_ref().cache_key.len(), 32);
            match &self.0 {
                FakeMode::Hit(root, json) => Ok(tonic::Response::new(
                    LookupSandboxDependencyCacheResponseV1 {
                        hit: true,
                        bundle_root: root.clone(),
                        bundle_json: json.clone(),
                    },
                )),
                FakeMode::MissDirty => Ok(tonic::Response::new(
                    LookupSandboxDependencyCacheResponseV1 {
                        hit: false,
                        bundle_root: "a".repeat(64),
                        bundle_json: Vec::new(),
                    },
                )),
                FakeMode::MissClean => Ok(tonic::Response::new(
                    LookupSandboxDependencyCacheResponseV1 {
                        hit: false,
                        bundle_root: String::new(),
                        bundle_json: Vec::new(),
                    },
                )),
                FakeMode::Status(code) => Err(Status::new(*code, "test")),
                FakeMode::Hang => std::future::pending().await,
            }
        }

        async fn record_sandbox_dependency_cache(
            &self,
            request: tonic::Request<RecordSandboxDependencyCacheRequestV1>,
        ) -> Result<tonic::Response<RecordSandboxDependencyCacheResponseV1>, Status> {
            let _ = claim_of(&request);
            assert_eq!(request.get_ref().cache_key.len(), 32);
            Ok(tonic::Response::new(
                RecordSandboxDependencyCacheResponseV1 { recorded: true },
            ))
        }
    }

    #[cfg(feature = "sandbox-supervisor")]
    fn client(mode: FakeMode) -> InputContentClient {
        InputContentClient::with_rpc(
            CacheRpc(mode),
            InputContentConfig {
                origin: "https://content.internal".into(),
                deadline: Duration::from_millis(200),
                max_materialized_bytes: 1024,
            },
        )
        .unwrap()
    }

    #[test]
    fn status_codes_classify_fallback_vs_fail_closed() {
        assert_eq!(
            classify_status(&Status::unimplemented("old main")),
            SandboxDepCacheError::Unimplemented
        );
        for code in [Code::Unavailable, Code::DeadlineExceeded] {
            assert_eq!(
                classify_status(&Status::new(code, "transient")),
                SandboxDepCacheError::FallbackTransient
            );
        }
        for code in [Code::PermissionDenied, Code::Unauthenticated] {
            assert_eq!(
                classify_status(&Status::new(code, "auth")),
                SandboxDepCacheError::Authority
            );
        }
        for code in [Code::InvalidArgument, Code::DataLoss, Code::Internal] {
            assert_eq!(
                classify_status(&Status::new(code, "bad")),
                SandboxDepCacheError::Integrity
            );
        }
    }

    #[test]
    fn lookup_response_validation_enforces_clean_miss_kind_root_and_digest() {
        let (root, json) = python_bundle();
        assert!(
            parse_lookup_response(SandboxBundleKindV1::Python, false, "", &[])
                .unwrap()
                .is_none()
        );
        assert_eq!(
            parse_lookup_response(SandboxBundleKindV1::Python, false, &root, &[]).err(),
            Some(SandboxDepCacheError::Integrity)
        );
        assert_eq!(
            parse_lookup_response(SandboxBundleKindV1::Python, false, "", b"{}").err(),
            Some(SandboxDepCacheError::Integrity)
        );
        assert_eq!(
            parse_lookup_response(SandboxBundleKindV1::Python, true, "NOTHEX", &json).err(),
            Some(SandboxDepCacheError::Integrity)
        );
        assert_eq!(
            parse_lookup_response(SandboxBundleKindV1::Native, true, &root, &json).err(),
            Some(SandboxDepCacheError::Integrity)
        );
        assert_eq!(
            parse_lookup_response(SandboxBundleKindV1::Python, true, &root, b"{}").err(),
            Some(SandboxDepCacheError::Integrity)
        );
        let hit = parse_lookup_response(SandboxBundleKindV1::Python, true, &root, &json)
            .unwrap()
            .unwrap();
        assert_eq!(hit.root(), root);
    }

    #[cfg(feature = "sandbox-supervisor")]
    #[tokio::test]
    async fn client_handles_hit_miss_dirty_miss_timeout_and_record() {
        let authority = ClaimBoundSandboxAuthority::original_code_visit_conformance_fixture();
        let (root, json) = python_bundle();
        let key = [0x42_u8; 32];

        let hit = client(FakeMode::Hit(root.clone(), json))
            .lookup_sandbox_dependency_cache(
                &authority,
                SandboxBundleKindV1::Python,
                &key,
                Duration::from_secs(1),
            )
            .await
            .unwrap()
            .unwrap();
        assert_eq!(hit.root(), root);

        assert!(
            client(FakeMode::MissClean)
                .lookup_sandbox_dependency_cache(
                    &authority,
                    SandboxBundleKindV1::Python,
                    &key,
                    Duration::from_secs(1),
                )
                .await
                .unwrap()
                .is_none()
        );
        assert_eq!(
            client(FakeMode::MissDirty)
                .lookup_sandbox_dependency_cache(
                    &authority,
                    SandboxBundleKindV1::Python,
                    &key,
                    Duration::from_secs(1),
                )
                .await
                .err(),
            Some(SandboxDepCacheError::Integrity)
        );
        assert_eq!(
            client(FakeMode::Status(Code::PermissionDenied))
                .lookup_sandbox_dependency_cache(
                    &authority,
                    SandboxBundleKindV1::Python,
                    &key,
                    Duration::from_secs(1),
                )
                .await
                .err(),
            Some(SandboxDepCacheError::Authority)
        );
        assert_eq!(
            client(FakeMode::Hang)
                .lookup_sandbox_dependency_cache(
                    &authority,
                    SandboxBundleKindV1::Python,
                    &key,
                    Duration::from_millis(50),
                )
                .await
                .err(),
            Some(SandboxDepCacheError::FallbackTransient)
        );
        assert!(
            client(FakeMode::MissClean)
                .record_sandbox_dependency_cache(
                    &authority,
                    SandboxBundleKindV1::Python,
                    &key,
                    &root,
                )
                .await
                .unwrap()
        );
    }
}
