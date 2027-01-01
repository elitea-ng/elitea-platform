import type { NavTab } from '../nav-types';

/** The Deployment tab (production Kubernetes deployment) — see `../nav.ts`
 * for how this is assembled and enforced. */
export const deploymentTab: NavTab = {
  kind: 'tab',
  title: 'Deployment',
  groups: [
    {
      kind: 'group',
      title: 'Plan',
      pages: [
        { kind: 'page', slug: 'deployment/overview', title: 'Production deployment overview' },
      ],
    },
    {
      kind: 'group',
      title: 'Install',
      pages: [
        { kind: 'page', slug: 'deployment/from-scratch', title: 'Deploy from scratch' },
        { kind: 'page', slug: 'deployment/gcp', title: 'Deploy on Google Cloud (GKE)' },
        { kind: 'page', slug: 'deployment/gke-argocd', title: 'Deploy on GKE with Argo CD' },
        { kind: 'page', slug: 'deployment/keyless-providers', title: 'Keyless LLM providers (workload identity)' },
        { kind: 'page', slug: 'deployment/helm-install', title: 'Install with Helm' },
        { kind: 'page', slug: 'deployment/argocd', title: 'GitOps with ArgoCD' },
        { kind: 'page', slug: 'deployment/cloud-executor-kubernetes', title: 'Cloud executor on Kubernetes' },
        { kind: 'page', slug: 'deployment/cloud-executor-staging', title: 'Cloud executor on GKE: staging runbook' },
        { kind: 'page', slug: 'deployment/cloud-browser-kubernetes', title: 'Cloud browser on Kubernetes' },
        { kind: 'page', slug: 'deployment/code-sandboxes-kubernetes', title: 'Code sandboxes on Kubernetes' },
      ],
    },
    {
      kind: 'group',
      title: 'Operate',
      pages: [
        { kind: 'page', slug: 'deployment/configuration', title: 'Post-install configuration' },
        { kind: 'page', slug: 'deployment/operations', title: 'Day-2 operations' },
        { kind: 'page', slug: 'deployment/monitoring', title: 'Monitoring' },
        { kind: 'page', slug: 'deployment/scaling', title: 'Scaling' },
        { kind: 'page', slug: 'deployment/credential-governance', title: 'Enterprise credential governance' },
        { kind: 'page', slug: 'deployment/credential-governance-runbook', title: 'Credential governance runbook' },
        { kind: 'page', slug: 'deployment/hardening-checklist', title: 'Hardening checklist' },
        { kind: 'page', slug: 'deployment/verify-artifacts', title: 'Verify release artifacts' },
        { kind: 'page', slug: 'deployment/emergency-stop-runbook', title: 'Emergency stop runbook' },
        { kind: 'page', slug: 'deployment/break-glass-runbook', title: 'Break-glass runbook' },
        { kind: 'page', slug: 'deployment/vault-key-rotation-runbook', title: 'Vault key rotation runbook' },
        { kind: 'page', slug: 'deployment/object-encryption-roots', title: 'Root of the project keys' },
        { kind: 'page', slug: 'deployment/upgrade-to-9', title: 'Upgrade to 9.0.0: the checklist' },
        { kind: 'page', slug: 'deployment/guid-upgrade', title: 'GUID upgrade: what it does and its log' },
        { kind: 'page', slug: 'deployment/security-signals-runbook', title: 'Security signals runbook' },
        { kind: 'page', slug: 'deployment/operations-alerts-runbook', title: 'Operations alerts runbook' },
        { kind: 'page', slug: 'deployment/upgrade-administrative-roles', title: 'Upgrade: administrative roles' },
      ],
    },
  ],
};
