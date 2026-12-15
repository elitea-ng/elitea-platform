# Keyless platform LLM providers work on AWS, Azure and any Kubernetes (#3887)

**What changed.** A platform LLM provider can sign in with the identity of the
gateway's pod on more than Google Cloud. The gateway now has six identity
sources, and one provider type per cloud can use them. This applies from the
first chart release after 7.11.0 (the one whose changelog lists #3887).

- New chart values under `llmGateway.workloadIdentity`: `source`, `gcp`
  (`serviceAccount`, `awsAudience`, `azureAudience`), `kubernetes`
  (`audiences.aws|azure|gcp`, `expirationSeconds`), `awsIrsa.roleArn`,
  `awsPodIdentity`, `azureWorkloadIdentity` (`clientId`, `tenantId`) and
  `azureManagedIdentity.clientId`. The values are inert while
  `llmGateway.workloadIdentity.enabled` is `false`.
- The chart now renders `GATEWAY_WORKLOAD_IDENTITY_SOURCE`. The default is
  `gcp`, the earlier behaviour. An install that already uses workload identity
  on GKE needs no change. The chart refuses `GATEWAY_WORKLOAD_IDENTITY_*` names
  in `llmGateway.env`. An unknown source, or a source without its required
  value, fails the render. An unknown source value stops the gateway at start.
- New provider types accept `auth_mode: workload_identity`: Amazon Bedrock
  (`aws_region_name`, `aws_role_arn`, `aws_role_session_name`), Azure OpenAI
  (`api_base`, `azure_tenant_id`, `azure_client_id`) and, with the new
  `vertex_workload_identity_provider` and `vertex_service_account` fields,
  Vertex AI outside GKE. Such a row must not hold a key.
- Two new refusal reasons in the gateway log:
  `WORKLOAD_IDENTITY_SOURCE_UNSUPPORTED` (the source cannot serve the type, or
  a field is missing) and `WORKLOAD_IDENTITY_EXCHANGE_FAILED` (AWS, Entra ID or
  Google refused the token or was not reachable). There is no fallback to
  another credential.
- The chart's NetworkPolicy opens only the link-local endpoint of the chosen
  source: `169.254.169.254` for `gcp` and `azure-managed-identity`,
  `169.254.170.23` for `aws-pod-identity`.

**Who is affected.** Operators who want keyless Bedrock or Azure OpenAI
providers, or keyless Vertex AI outside GKE. Nobody else has to act.

**What to do.** If you set `GATEWAY_EGRESS_ALLOWLIST` or `egress_allowlist`
rows, add the sign-in hosts of the clouds you use:
`sts.<REGION>.amazonaws.com`, `login.microsoftonline.com`, `sts.googleapis.com`
and `iamcredentials.googleapis.com`, plus the provider hosts. Set up the cloud
side as described in [Keyless LLM providers](/deployment/keyless-providers).

No database migration. No client contract change.
