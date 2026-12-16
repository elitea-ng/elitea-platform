---
date: 2026-12-15
---
## Keyless platform LLM providers on AWS, Azure and any Kubernetes

**A platform provider can sign in without a stored key on more than GKE.** Choose the identity source with `llmGateway.workloadIdentity.source`: `gcp` (the default), `kubernetes`, `aws-irsa`, `aws-pod-identity`, `azure-workload-identity` or `azure-managed-identity`. Amazon Bedrock, Azure OpenAI and Vertex AI providers can then use **Workload identity** in **Administration › LLM providers**. The gateway never falls back to another credential, and it names the reason when it refuses a request. See [Keyless LLM providers](/deployment/keyless-providers).
