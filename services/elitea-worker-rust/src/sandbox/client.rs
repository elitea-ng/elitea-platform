//! Worker-side transport only. No container runtime or receipt database access.
#[path = "client_compiled.rs"]
mod compiled;
#[cfg(all(test, feature = "sandbox-supervisor"))]
#[path = "client_disconnect_tests.rs"]
mod disconnect_tests;
pub(crate) use compiled::CompilationOutcome;
#[path = "client_hydration.rs"]
mod hydration;
#[path = "client_preparation.rs"]
mod preparation;
use super::{dependency_bundle::DependencyBundle, request::PreparedJob};
use crate::{
    protocol::elitea::runtime::v1::{
        AuthorizeSandboxJobRequestV1, CancelSandboxJobRequestV1, FetchSkillScriptOutputsRequestV1,
        HydrateSandboxWorkspaceRequestV1, SandboxJobStatusV1, SignedSandboxJobGrantV1,
        SubmitSandboxJobRequestV1, SubmitSandboxJobResponseV1,
        sandbox_supervisor_service_client::SandboxSupervisorServiceClient,
    },
    transport::control_grpc::{ControlGrpcClient, ControlGrpcError, ControlRpc},
};
pub use preparation::{PreparationOutcome, PublicationOutcome};
use std::time::Duration;
use tonic::{Code, Request, transport::Channel};

/// Output is untrusted. The graph must apply its typed state projection.
pub enum SandboxOutcome {
    Pending,
    Completed(Vec<u8>),
    /// `detail` is the bounded tail of the failed program's stderr (#2223),
    /// when the supervisor sent one. Diagnostic text, never a result.
    Failed {
        code: String,
        detail: Option<String>,
    },
    Cancelled,
    Uncertain {
        code: String,
    },
}

#[derive(Debug, thiserror::Error)]
pub enum SandboxCallError {
    #[error("sandbox transport configuration or prepared request is invalid")]
    Invalid,
    #[error("Main could not authorize the sandbox job: {0}")]
    Authorization(#[from] ControlGrpcError),
    #[error("Main rejected the sandbox job grant")]
    Rejected,
    #[error(
        "sandbox submission returned {code}; reconcile the same activation before any further execution"
    )]
    Submission {
        code: Code,
        /// The supervisor's own status message, bounded. Empty for a local
        /// deadline or a broken local connection, so a transport failure never
        /// carries a server instruction it did not receive. Not displayed.
        message: String,
    },
    #[error("the sandbox response is malformed; completion cannot be confirmed")]
    InvalidReceipt,
}

/// Longest supervisor status message kept on a submission error.
const SUBMISSION_MESSAGE_LIMIT: usize = 256;

impl SandboxCallError {
    /// A submission refused or failed with this wire status.
    pub(crate) fn submission(status: &tonic::Status) -> Self {
        if local_transport_failure(status) {
            return Self::coded(Code::Unavailable);
        }
        Self::Submission {
            code: status.code(),
            message: status
                .message()
                .chars()
                .filter(|c| !c.is_control())
                .take(SUBMISSION_MESSAGE_LIMIT)
                .collect(),
        }
    }

    /// The local RPC deadline elapsed; the supervisor said nothing.
    pub(crate) fn deadline() -> Self {
        Self::coded(Code::DeadlineExceeded)
    }

    /// A submission error with no supervisor message.
    pub(crate) fn coded(code: Code) -> Self {
        Self::Submission {
            code,
            message: String::new(),
        }
    }

    /// The supervisor status message, empty when none was received.
    #[cfg_attr(not(test), allow(dead_code))]
    pub(crate) fn submission_message(&self) -> &str {
        match self {
            Self::Submission { message, .. } => message,
            _ => "",
        }
    }
}

#[derive(Clone)]
pub struct SandboxClient {
    rpc: SandboxSupervisorServiceClient<Channel>,
    audience: String,
    deadline: Duration,
}

impl SandboxClient {
    pub(crate) fn audience(&self) -> &str {
        &self.audience
    }

    /// The channel must use deployment-verified mTLS, as with the control client.
    /// # Errors
    /// Returns `Invalid` for an invalid audience or unbounded deadline.
    pub fn from_channel(
        channel: Channel,
        audience: String,
        deadline: Duration,
    ) -> Result<Self, SandboxCallError> {
        if audience.is_empty()
            || audience.len() > 256
            || audience
                .chars()
                .any(|c| c.is_control() || c.is_whitespace())
            || deadline.is_zero()
            || deadline > Duration::from_secs(3665)
        {
            return Err(SandboxCallError::Invalid);
        }
        Ok(Self {
            rpc: SandboxSupervisorServiceClient::new(channel)
                .max_encoding_message_size(6 * 1024 * 1024)
                .max_decoding_message_size(1024 * 1024 + 8192),
            audience,
            deadline,
        })
    }

    /// Make one grant/submission attempt. The caller owns durable retry policy.
    /// Always derive the digest and audience here, never from model arguments.
    /// # Errors
    /// Returns authorization, transport, or receipt errors without user payloads.
    pub async fn submit<R: ControlRpc>(
        &self,
        control: &ControlGrpcClient<R>,
        authorization: AuthorizeSandboxJobRequestV1,
        job: &PreparedJob,
    ) -> Result<SandboxOutcome, SandboxCallError> {
        // ADR-0058 E8.9: each public submission entry point is metered once,
        // so an authorization refusal or an invalid job counts as a failure.
        crate::metrics::meter_sandbox(Box::pin(async move {
            if job.dependency_bundle_root().is_some() {
                return Err(SandboxCallError::Invalid);
            }
            self.submit_authorized(control, authorization, job, None)
                .await
        }))
        .await
    }

    /// Acquire separate root-content and execution grants for the exact admitted job.
    /// # Errors
    /// Returns authorization, transport, or receipt errors without user payloads.
    pub async fn submit_with_dependencies<R: ControlRpc>(
        &self,
        control: &ControlGrpcClient<R>,
        authorization: AuthorizeSandboxJobRequestV1,
        job: &PreparedJob,
        bundle: &DependencyBundle,
    ) -> Result<SandboxOutcome, SandboxCallError> {
        crate::metrics::meter_sandbox(Box::pin(async move {
            let root = job
                .dependency_bundle_root()
                .ok_or(SandboxCallError::Invalid)?;
            if root != bundle.root() || !job.matches_bundle(bundle) {
                return Err(SandboxCallError::Invalid);
            }
            let digest = job.fingerprint().map_err(|_| SandboxCallError::Invalid)?;
            let content = self
                .authorize_content(control, authorization.clone(), &digest, root)
                .await?;
            self.submit_authorized(control, authorization, job, Some((content, bundle)))
                .await
        }))
        .await
    }

    async fn submit_authorized<R: ControlRpc>(
        &self,
        control: &ControlGrpcClient<R>,
        mut authorization: AuthorizeSandboxJobRequestV1,
        job: &PreparedJob,
        content: Option<(SignedSandboxJobGrantV1, &DependencyBundle)>,
    ) -> Result<SandboxOutcome, SandboxCallError> {
        authorization.request_digest = job
            .fingerprint()
            .map_err(|_| SandboxCallError::Invalid)?
            .to_vec();
        authorization.audience.clone_from(&self.audience);
        authorization.cancel_only = false;
        authorization.dependency_bundle_sha256.clear();
        authorization.skill_script = job
            .skill_script()
            .map(super::skill_script::SkillScriptSpec::to_proto);
        let response = control.authorize_sandbox_job(authorization).await?;
        if response.rejection.is_some() {
            return Err(SandboxCallError::Rejected);
        }
        let grant = response.grant.ok_or(SandboxCallError::Rejected)?;
        self.submit_content_granted(grant, job, content).await
    }

    /// Request Main's Ed25519 grant for an air-gapped `run_skill_script` job and
    /// submit/reconcile it with the Sandbox Supervisor.
    ///
    /// # Errors
    /// Returns authorization, transport, or invalid-receipt errors.
    pub async fn submit_skill_script<R: ControlRpc>(
        &self,
        control: &ControlGrpcClient<R>,
        authorization: AuthorizeSandboxJobRequestV1,
        job: &PreparedJob,
        bundle: Option<&DependencyBundle>,
    ) -> Result<SandboxOutcome, SandboxCallError> {
        if job.skill_script().is_none() {
            return Err(SandboxCallError::Invalid);
        }
        let content = if let Some(bundle) = bundle {
            let root = job
                .dependency_bundle_root()
                .ok_or(SandboxCallError::Invalid)?;
            if root != bundle.root() || !job.matches_bundle(bundle) {
                return Err(SandboxCallError::Invalid);
            }
            let digest = job.fingerprint().map_err(|_| SandboxCallError::Invalid)?;
            Some((
                self.authorize_content(control, authorization.clone(), &digest, root)
                    .await?,
                bundle,
            ))
        } else {
            if job.dependency_bundle_root().is_some() {
                return Err(SandboxCallError::Invalid);
            }
            None
        };
        self.submit_authorized(control, authorization, job, content)
            .await
    }

    /// Stage one large skill package or input artifact file chunk-by-chunk over
    /// `HydrateSandboxWorkspace` under a fresh Main-signed skill-script grant.
    ///
    /// # Errors
    /// Returns authorization, bounds, or transport errors.
    #[allow(clippy::too_many_arguments)]
    pub async fn hydrate_skill_script_file<R: ControlRpc>(
        &self,
        control: &ControlGrpcClient<R>,
        mut authorization: AuthorizeSandboxJobRequestV1,
        job: &PreparedJob,
        target: &str,
        path: &str,
        sha256: &str,
        bytes: &[u8],
    ) -> Result<(), SandboxCallError> {
        use super::skill_script::{SKILL_HYDRATION_MAX_CHUNK_BYTES, SkillHydrationChunk};
        use base64::Engine as _;

        let spec_proto = job
            .skill_script()
            .ok_or(SandboxCallError::Invalid)?
            .to_proto();
        let digest = job.fingerprint().map_err(|_| SandboxCallError::Invalid)?;
        authorization.request_digest = digest.to_vec();
        authorization.audience.clone_from(&self.audience);
        authorization.cancel_only = false;
        authorization.dependency_bundle_sha256.clear();
        authorization.skill_script = Some(spec_proto.clone());

        let prepared_job_json = job.to_transport().map_err(|_| SandboxCallError::Invalid)?;
        let total_size = u64::try_from(bytes.len()).map_err(|_| SandboxCallError::Invalid)?;
        let mut offset = 0_u64;
        let step = SKILL_HYDRATION_MAX_CHUNK_BYTES.min(512 * 1024);
        let slices: Vec<&[u8]> = if bytes.is_empty() {
            vec![&[][..]]
        } else {
            bytes.chunks(step).collect()
        };

        for (idx, piece) in slices.into_iter().enumerate() {
            let grant_resp = control.authorize_sandbox_job(authorization.clone()).await?;
            if grant_resp.rejection.is_some() {
                return Err(SandboxCallError::Rejected);
            }
            let grant = grant_resp.grant.ok_or(SandboxCallError::Rejected)?;
            let chunk_msg = SkillHydrationChunk {
                revision: 1,
                target: target.to_owned(),
                path: path.to_owned(),
                sha256: sha256.to_owned(),
                offset,
                total_size,
                chunk_base64: base64::engine::general_purpose::STANDARD.encode(piece),
            };
            let chunk_json =
                serde_json::to_vec(&chunk_msg).map_err(|_| SandboxCallError::Invalid)?;
            let file_index = u32::try_from(idx).unwrap_or(u32::MAX);
            let mut req = Request::new(HydrateSandboxWorkspaceRequestV1 {
                grant: Some(grant),
                prepared_job_json: prepared_job_json.clone(),
                workspace_manifest_json: chunk_json,
                control_json: Vec::new(),
                descriptor_json: Vec::new(),
                read_grant: None,
                code_execution_intent_json: None,
                file_index,
                skill_script: Some(spec_proto.clone()),
            });
            req.set_timeout(self.deadline);
            let _ = tokio::time::timeout(
                self.deadline,
                self.rpc.clone().hydrate_sandbox_workspace(req),
            )
            .await
            .map_err(|_| SandboxCallError::deadline())?
            .map_err(|status| SandboxCallError::submission(&status))?;
            offset = offset.saturating_add(u64::try_from(piece.len()).unwrap_or(u64::MAX));
        }
        Ok(())
    }

    /// Stream inspected `/workspace/out` artifact bytes from the Sandbox Supervisor
    /// and verify per-file SHA-256 and `output_manifest_sha256` digests.
    ///
    /// # Errors
    /// Returns `InvalidReceipt` if any file fails quota/digest/inspection checks.
    pub async fn fetch_skill_script_outputs<R: ControlRpc>(
        &self,
        control: &ControlGrpcClient<R>,
        mut authorization: AuthorizeSandboxJobRequestV1,
        job: &PreparedJob,
        expected_manifest_sha256: &str,
    ) -> Result<Vec<(String, Vec<u8>)>, SandboxCallError> {
        let spec_proto = job
            .skill_script()
            .ok_or(SandboxCallError::Invalid)?
            .to_proto();
        let digest = job.fingerprint().map_err(|_| SandboxCallError::Invalid)?;
        authorization.request_digest = digest.to_vec();
        authorization.audience.clone_from(&self.audience);
        authorization.cancel_only = false;
        authorization.dependency_bundle_sha256.clear();
        authorization.skill_script = Some(spec_proto.clone());

        let grant_resp = control.authorize_sandbox_job(authorization).await?;
        if grant_resp.rejection.is_some() {
            return Err(SandboxCallError::Rejected);
        }
        let grant = grant_resp.grant.ok_or(SandboxCallError::Rejected)?;
        let prepared_job_json = job.to_transport().map_err(|_| SandboxCallError::Invalid)?;

        let mut req = Request::new(FetchSkillScriptOutputsRequestV1 {
            grant: Some(grant),
            prepared_job_json,
            skill_script: Some(spec_proto),
        });
        req.set_timeout(self.deadline);

        let stream = tokio::time::timeout(
            self.deadline,
            self.rpc.clone().fetch_skill_script_outputs(req),
        )
        .await
        .map_err(|_| SandboxCallError::deadline())?
        .map_err(|status| SandboxCallError::submission(&status))?
        .into_inner();
        consume_skill_output_stream(self.deadline, stream, expected_manifest_sha256).await
    }
    pub(crate) async fn submit_whole_code<R: ControlRpc>(
        &self,
        control: &ControlGrpcClient<R>,
        mut authorization: AuthorizeSandboxJobRequestV1,
        job: &PreparedJob,
        bundle: Option<&DependencyBundle>,
        intent: &[u8],
    ) -> Result<SandboxOutcome, SandboxCallError> {
        crate::metrics::meter_sandbox(Box::pin(async move {
            if intent.is_empty() || intent.len() > 16 * 1024 {
                return Err(SandboxCallError::Invalid);
            }
            let digest = job.fingerprint().map_err(|_| SandboxCallError::Invalid)?;
            let content = if let Some(bundle) = bundle {
                if !job.matches_bundle(bundle) {
                    return Err(SandboxCallError::Invalid);
                }
                Some((
                    self.authorize_content(control, authorization.clone(), &digest, bundle.root())
                        .await?,
                    bundle,
                ))
            } else {
                None
            };
            if job.dependency_bundle_root().is_some() != bundle.is_some() {
                return Err(SandboxCallError::Invalid);
            }
            authorization.request_digest = digest.to_vec();
            authorization.audience.clone_from(&self.audience);
            authorization.cancel_only = false;
            authorization.dependency_bundle_sha256.clear();
            let response = control.authorize_sandbox_job(authorization).await?;
            if response.rejection.is_some() {
                return Err(SandboxCallError::Rejected);
            }
            let grant = response.grant.ok_or(SandboxCallError::Rejected)?;
            self.submit_content_granted_with_intent(grant, job, content, Some(intent))
                .await
        }))
        .await
    }

    /// Request stop authority for the same immutable job. Never dispatch code.
    /// # Errors
    /// Returns authorization, transport, or malformed response errors.
    pub async fn cancel<R: ControlRpc>(
        &self,
        control: &ControlGrpcClient<R>,
        authorization: AuthorizeSandboxJobRequestV1,
        job: &PreparedJob,
    ) -> Result<SandboxJobStatusV1, SandboxCallError> {
        let digest = job.fingerprint().map_err(|_| SandboxCallError::Invalid)?;
        self.cancel_digest(control, authorization, &digest).await
    }

    pub(crate) async fn cancel_digest<R: ControlRpc>(
        &self,
        control: &ControlGrpcClient<R>,
        mut authorization: AuthorizeSandboxJobRequestV1,
        digest: &[u8; 32],
    ) -> Result<SandboxJobStatusV1, SandboxCallError> {
        authorization.request_digest = digest.to_vec();
        authorization.audience.clone_from(&self.audience);
        authorization.cancel_only = true;
        authorization.dependency_bundle_sha256.clear();
        let response = control.authorize_sandbox_job(authorization).await?;
        if response.rejection.is_some() {
            return Err(SandboxCallError::Rejected);
        }
        self.cancel_granted(response.grant.ok_or(SandboxCallError::Rejected)?)
            .await
    }

    pub(crate) async fn cancel_granted(
        &self,
        grant: SignedSandboxJobGrantV1,
    ) -> Result<SandboxJobStatusV1, SandboxCallError> {
        if grant.signature.len() != 64
            || grant.claims_bytes.is_empty()
            || grant.claims_bytes.len() > 4096
            || grant.key_id.is_empty()
            || grant.key_id.len() > 256
        {
            return Err(SandboxCallError::Rejected);
        }
        let mut request = Request::new(CancelSandboxJobRequestV1 { grant: Some(grant) });
        request.set_timeout(self.deadline);
        let response =
            tokio::time::timeout(self.deadline, self.rpc.clone().cancel_sandbox_job(request))
                .await
                .map_err(|_| SandboxCallError::deadline())?
                .map_err(|status| SandboxCallError::submission(&status))?
                .into_inner();
        match SandboxJobStatusV1::try_from(response.status) {
            Ok(SandboxJobStatusV1::Pending) if response.cleanup_pending => {
                Err(SandboxCallError::InvalidReceipt)
            }
            Ok(SandboxJobStatusV1::Unspecified) | Err(_) => Err(SandboxCallError::InvalidReceipt),
            Ok(status) => Ok(status),
        }
    }

    #[cfg(all(test, feature = "sandbox-supervisor"))]
    pub(crate) async fn submit_granted(
        &self,
        grant: SignedSandboxJobGrantV1,
        job: &PreparedJob,
    ) -> Result<SandboxOutcome, SandboxCallError> {
        self.submit_content_granted(grant, job, None).await
    }

    async fn submit_content_granted(
        &self,
        grant: SignedSandboxJobGrantV1,
        job: &PreparedJob,
        content: Option<(SignedSandboxJobGrantV1, &DependencyBundle)>,
    ) -> Result<SandboxOutcome, SandboxCallError> {
        self.submit_content_granted_with_intent(grant, job, content, None)
            .await
    }
    async fn submit_content_granted_with_intent(
        &self,
        grant: SignedSandboxJobGrantV1,
        job: &PreparedJob,
        content: Option<(SignedSandboxJobGrantV1, &DependencyBundle)>,
        intent: Option<&[u8]>,
    ) -> Result<SandboxOutcome, SandboxCallError> {
        if job.dependency_bundle_root().is_some() != content.is_some() {
            return Err(SandboxCallError::Invalid);
        }
        if content
            .as_ref()
            .is_some_and(|(_, bundle)| job.dependency_bundle_root() != Some(bundle.root()))
        {
            return Err(SandboxCallError::Invalid);
        }
        if grant.signature.len() != 64
            || grant.claims_bytes.is_empty()
            || grant.claims_bytes.len() > 4096
            || grant.key_id.is_empty()
            || grant.key_id.len() > 256
        {
            return Err(SandboxCallError::Rejected);
        }
        let (content_grant, bundle_json) = content
            .map(|(grant, bundle)| (Some(grant), bundle.record_json().to_vec()))
            .unwrap_or_default();
        let mut request = Request::new(SubmitSandboxJobRequestV1 {
            grant: Some(grant),
            prepared_job_json: job.to_transport().map_err(|_| SandboxCallError::Invalid)?,
            dependency_content_grant: content_grant,
            dependency_bundle_json: bundle_json,
            code_execution_intent_json: intent.unwrap_or_default().to_vec(),
            skill_script: job
                .skill_script()
                .map(super::skill_script::SkillScriptSpec::to_proto),
        });
        request.set_timeout(self.deadline);
        let response =
            tokio::time::timeout(self.deadline, self.rpc.clone().submit_sandbox_job(request))
                .await
                .map_err(|_| SandboxCallError::deadline())?
                .map_err(|status| SandboxCallError::submission(&status))?
                .into_inner();
        decode(response)
    }
}

async fn consume_skill_output_stream(
    deadline: Duration,
    mut stream: tonic::Streaming<
        crate::protocol::elitea::runtime::v1::FetchSkillScriptOutputsResponseV1,
    >,
    expected_manifest_sha256: &str,
) -> Result<Vec<(String, Vec<u8>)>, SandboxCallError> {
    use super::skill_script::{
        InspectedOutputFile, SKILL_SCRIPT_MAX_OUTPUT_DEPTH, SKILL_SCRIPT_MAX_OUTPUT_FILE_BYTES,
        SKILL_SCRIPT_MAX_OUTPUT_FILES, SKILL_SCRIPT_MAX_OUTPUT_PATH_BYTES,
        SKILL_SCRIPT_MAX_OUTPUT_TOTAL_BYTES, compute_output_manifest_sha256,
        inspect_single_output_bytes, valid_clean_rel_path,
    };
    use sha2::{Digest as _, Sha256};
    use std::fmt::Write as _;

    let mut out_files: Vec<(String, Vec<u8>)> = Vec::new();
    let mut manifest_records: Vec<InspectedOutputFile> = Vec::new();
    let mut total_bytes = 0_u64;
    let mut current: Option<(String, String, u64, Vec<u8>)> = None;

    while let Some(frame) = tokio::time::timeout(deadline, stream.message())
        .await
        .map_err(|_| SandboxCallError::deadline())?
        .map_err(|status| SandboxCallError::submission(&status))?
    {
        if frame.output_manifest_sha256 != expected_manifest_sha256
            || !valid_clean_rel_path(
                &frame.path,
                SKILL_SCRIPT_MAX_OUTPUT_PATH_BYTES,
                SKILL_SCRIPT_MAX_OUTPUT_DEPTH,
            )
            || frame.total_size_bytes > SKILL_SCRIPT_MAX_OUTPUT_FILE_BYTES
        {
            return Err(SandboxCallError::InvalidReceipt);
        }
        let state = match current.take() {
            Some((p, sha, sz, mut buf))
                if p == frame.path && sha == frame.sha256 && sz == frame.total_size_bytes =>
            {
                buf.extend_from_slice(&frame.chunk);
                (p, sha, sz, buf)
            }
            None => {
                if out_files.len() >= SKILL_SCRIPT_MAX_OUTPUT_FILES {
                    return Err(SandboxCallError::InvalidReceipt);
                }
                let cap = usize::try_from(frame.total_size_bytes.min(1024 * 1024)).unwrap_or(0);
                let mut buf = Vec::with_capacity(cap);
                buf.extend_from_slice(&frame.chunk);
                (frame.path, frame.sha256, frame.total_size_bytes, buf)
            }
            Some(_) => return Err(SandboxCallError::InvalidReceipt),
        };
        if u64::try_from(state.3.len()).unwrap_or(u64::MAX) > state.2 {
            return Err(SandboxCallError::InvalidReceipt);
        }
        if frame.eof {
            let (path, expected_sha, expected_size, buf) = state;
            if u64::try_from(buf.len()).ok() != Some(expected_size) {
                return Err(SandboxCallError::InvalidReceipt);
            }
            total_bytes = total_bytes
                .checked_add(expected_size)
                .filter(|&sum| sum <= SKILL_SCRIPT_MAX_OUTPUT_TOTAL_BYTES)
                .ok_or(SandboxCallError::InvalidReceipt)?;
            let mut hex_sha = String::with_capacity(64);
            for b in Sha256::digest(&buf) {
                let _ = write!(hex_sha, "{b:02x}");
            }
            if hex_sha != expected_sha {
                return Err(SandboxCallError::InvalidReceipt);
            }
            let inspected = inspect_single_output_bytes(&path, buf.clone())
                .map_err(|_| SandboxCallError::InvalidReceipt)?;
            manifest_records.push(inspected.file);
            out_files.push((path, buf));
        } else {
            current = Some(state);
        }
    }
    if current.is_some() {
        return Err(SandboxCallError::InvalidReceipt);
    }
    let actual_manifest = compute_output_manifest_sha256(&manifest_records)
        .map_err(|_| SandboxCallError::InvalidReceipt)?;
    if actual_manifest != expected_manifest_sha256 {
        return Err(SandboxCallError::InvalidReceipt);
    }
    Ok(out_files)
}

// A wire status has no local transport source. Preserve server rejections;
// only classify a broken local HTTP connection as unavailable.
#[cfg(test)]
fn submission_code(status: &tonic::Status) -> Code {
    if local_transport_failure(status) {
        return Code::Unavailable;
    }
    status.code()
}

fn local_transport_failure(status: &tonic::Status) -> bool {
    let mut source = std::error::Error::source(status);
    while let Some(error) = source {
        if error.is::<hyper::Error>() {
            return true;
        }
        source = error.source();
    }
    false
}

/// The most characters of a failed program's stderr read from a supervisor.
/// The same bound the supervisor keeps and the model-facing tool shows.
const FAILURE_DETAIL_CHARS: usize = 1_500;

/// The supervisor's failure detail as bounded text, whatever it sent: control
/// characters removed, the last [`FAILURE_DETAIL_CHARS`] characters kept, and
/// `None` when nothing is left. An old supervisor sends nothing. A malformed
/// or oversized value is bounded here, never a reason to refuse the receipt:
/// the failure code is the receipt, the detail is only a courtesy to the model.
fn failure_detail(raw: &str) -> Option<String> {
    let clean: String = raw
        .chars()
        .filter(|c| !c.is_control() || matches!(c, '\n' | '\t'))
        .collect();
    let clean = clean.trim();
    let count = clean.chars().count();
    if count == 0 {
        return None;
    }
    Some(
        clean
            .chars()
            .skip(count.saturating_sub(FAILURE_DETAIL_CHARS))
            .collect(),
    )
}

fn decode(response: SubmitSandboxJobResponseV1) -> Result<SandboxOutcome, SandboxCallError> {
    if response.result_json.len() > 512 * 1024
        || response.failure_code.len() > 128
        || response.failure_code.chars().any(char::is_control)
    {
        return Err(SandboxCallError::InvalidReceipt);
    }
    match SandboxJobStatusV1::try_from(response.status)
        .map_err(|_| SandboxCallError::InvalidReceipt)?
    {
        SandboxJobStatusV1::Completed if response.failure_code.is_empty() => {
            let value: serde_json::Value = serde_json::from_slice(&response.result_json)
                .map_err(|_| SandboxCallError::InvalidReceipt)?;
            if value["revision"] != 1
                || value["status"] != "completed"
                || value["exit_code"] != 0
                || !value["stdout"].is_string()
                || !value["stderr"].is_string()
            {
                return Err(SandboxCallError::InvalidReceipt);
            }
            Ok(SandboxOutcome::Completed(response.result_json))
        }
        SandboxJobStatusV1::Pending
            if response.result_json.is_empty()
                && response.failure_code.is_empty()
                && !response.cleanup_pending =>
        {
            Ok(SandboxOutcome::Pending)
        }
        SandboxJobStatusV1::Failed
            if response.result_json.is_empty() && !response.failure_code.is_empty() =>
        {
            Ok(SandboxOutcome::Failed {
                code: response.failure_code,
                detail: failure_detail(&response.failure_detail),
            })
        }
        SandboxJobStatusV1::Cancelled if response.result_json.is_empty() => {
            Ok(SandboxOutcome::Cancelled)
        }
        SandboxJobStatusV1::Uncertain if response.result_json.is_empty() => {
            Ok(SandboxOutcome::Uncertain {
                code: response.failure_code,
            })
        }
        _ => Err(SandboxCallError::InvalidReceipt),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn supervisor_rejections_keep_their_status() {
        for code in [
            Code::Unknown,
            Code::Internal,
            Code::Cancelled,
            Code::Unauthenticated,
            Code::PermissionDenied,
            Code::FailedPrecondition,
            Code::DataLoss,
            Code::Aborted,
        ] {
            assert_eq!(submission_code(&tonic::Status::new(code, "rejected")), code);
        }
    }

    #[test]
    fn submission_errors_carry_only_the_supervisor_message() {
        let error = SandboxCallError::submission(&tonic::Status::unavailable(
            "Reconcile the same activation.\u{7}",
        ));
        assert!(matches!(
            error,
            SandboxCallError::Submission {
                code: Code::Unavailable,
                ..
            }
        ));
        assert_eq!(error.submission_message(), "Reconcile the same activation.");
        let long = "x".repeat(SUBMISSION_MESSAGE_LIMIT * 2);
        assert_eq!(
            SandboxCallError::submission(&tonic::Status::internal(long))
                .submission_message()
                .len(),
            SUBMISSION_MESSAGE_LIMIT
        );
        assert_eq!(SandboxCallError::deadline().submission_message(), "");
        assert_eq!(SandboxCallError::Invalid.submission_message(), "");
    }

    fn failed_with(detail: &str) -> SubmitSandboxJobResponseV1 {
        SubmitSandboxJobResponseV1 {
            status: SandboxJobStatusV1::Failed.into(),
            failure_code: "sandbox.code_failed".into(),
            failure_detail: detail.into(),
            ..Default::default()
        }
    }

    // #2223: the failed program's stderr reaches the worker, bounded; a
    // supervisor that predates the field sends none, and the failure stands.
    #[test]
    fn a_failed_receipt_carries_the_programs_bounded_stderr() {
        let SandboxOutcome::Failed { code, detail } =
            decode(failed_with("error[E0308]: mismatched types")).unwrap()
        else {
            panic!("a failed receipt decodes as Failed");
        };
        assert_eq!(code, "sandbox.code_failed");
        assert_eq!(detail.as_deref(), Some("error[E0308]: mismatched types"));
        for empty in ["", "  \n\u{1b}"] {
            assert!(matches!(
                decode(failed_with(empty)).unwrap(),
                SandboxOutcome::Failed { detail: None, .. }
            ));
        }
        let long = format!("{}THE-ERROR", "x".repeat(40_000));
        let SandboxOutcome::Failed { detail, .. } = decode(failed_with(&long)).unwrap() else {
            panic!("a failed receipt decodes as Failed");
        };
        let detail = detail.unwrap();
        assert_eq!(detail.chars().count(), FAILURE_DETAIL_CHARS);
        assert!(detail.ends_with("THE-ERROR"));
    }

    #[test]
    fn detail_on_any_other_status_is_ignored_and_never_a_result() {
        let mut cancelled = failed_with("stderr");
        cancelled.status = SandboxJobStatusV1::Cancelled.into();
        cancelled.failure_code = String::new();
        assert!(matches!(
            decode(cancelled).unwrap(),
            SandboxOutcome::Cancelled
        ));
        // A failed receipt still may not carry a result.
        let mut with_result = failed_with("stderr");
        with_result.result_json = b"{}".to_vec();
        assert!(decode(with_result).is_err());
    }

    #[test]
    fn terminal_receipts_cannot_be_confused_with_pending_or_success() {
        let receipt =
            |status: SandboxJobStatusV1, result: &[u8], code: &str| SubmitSandboxJobResponseV1 {
                status: status.into(),
                result_json: result.to_vec(),
                failure_code: code.into(),
                cleanup_pending: false,
                failure_detail: String::new(),
            };
        assert!(matches!(
            decode(receipt(
                SandboxJobStatusV1::Completed,
                br#"{"revision":1,"status":"completed","exit_code":0,"stdout":"{}","stderr":""}"#,
                ""
            ))
            .unwrap(),
            SandboxOutcome::Completed(_)
        ));
        assert!(matches!(
            decode(receipt(SandboxJobStatusV1::Failed, b"", "runtime_failed")).unwrap(),
            SandboxOutcome::Failed { detail: None, .. }
        ));
        for invalid in [
            receipt(SandboxJobStatusV1::Completed, b"partial", ""),
            receipt(SandboxJobStatusV1::Pending, b"{}", ""),
            receipt(SandboxJobStatusV1::Completed, b"{}", "failed"),
            receipt(SandboxJobStatusV1::Unspecified, b"", ""),
        ] {
            assert!(decode(invalid).is_err());
        }
    }
}

#[path = "client_workspace.rs"]
mod workspace;
pub(crate) use workspace::{WorkspaceHydrationMode, WorkspaceHydrationOutcome};
