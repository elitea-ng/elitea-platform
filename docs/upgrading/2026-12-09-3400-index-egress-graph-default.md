# Helm chart: graph.microsoft.com on the default index egress allowlist; refusals name the host (#3400)

**What changes.**

- The chart's default `worker.runtime.indexEgressAllowlist` now ends with
  `graph.microsoft.com`, the fixed Microsoft Graph host of the SharePoint
  indexing family. The compose runtime files
  (`deploy/runtime/worker-runtime.rust.json` and
  `worker-runtime.rust-validate.json`) name it too.
- An index run refused by the allowlist now names each host it is
  configured to reach that the list refused, for example `SharePoint: the
  host contoso.sharepoint.com is not on the egress allowlist ...`. Only the
  host is named, never a path, a query or a credential. A host the provider
  itself sends the run to later (a redirect or an attachment link from
  GitHub, GitLab, Bitbucket or Azure DevOps) is refused without being named.

**Who is affected.** Deployments that index SharePoint. A deployment that kept
the chart default gains `graph.microsoft.com`. A deployment that sets its own
`worker.runtime.indexEgressAllowlist` keeps its value unchanged.

**What to do.** To index SharePoint, add the tenant's SharePoint host
(`<tenant>.sharepoint.com`, or `*.sharepoint.com`) and, for a client-credential
login, its identity-provider host (for example `login.microsoftonline.com`) to
`worker.runtime.indexEgressAllowlist`. If you set your own value, also add
`graph.microsoft.com`. Then roll out the worker.
