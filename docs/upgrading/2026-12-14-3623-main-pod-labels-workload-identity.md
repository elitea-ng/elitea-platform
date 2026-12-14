# Chart: `main.podLabels` for Azure Workload Identity, and the Sentinel recipe's federated token (#3623, ADR-0058)

**What changes.**

- New value `main.podLabels` (default `{}`): extra labels on the elitea-main
  pod template, merged with the chart's own. A key the chart sets
  (`app.kubernetes.io/name`, `app.kubernetes.io/instance`, the selector)
  fails the render with an error naming the key; it is never overridden.
  A value is a string or a boolean (rendered `"true"`/`"false"`); quote a
  number, which the schema refuses unquoted.
- The Microsoft Sentinel recipe recommends `clientAuth: client_assertion_file`
  with the Azure Workload Identity token
  (`/var/run/secrets/azure/tokens/azure-identity-token`). The certificate
  (`client_assertion_certificate`) is the alternative.

**Who is affected.**

- Nobody, by default: with `main.podLabels` empty the pod template carries
  the same labels as before, so the pods do not roll.
- Installs that send to Sentinel with a certificate or a client secret: they
  keep working unchanged.

**What to do.**

- To move a Sentinel sink to the federated token: install the Azure Workload
  Identity webhook, add a federated credential for the elitea-main
  ServiceAccount, set `main.serviceAccount.annotations` with
  `azure.workload.identity/client-id` and `main.podLabels` with
  `azure.workload.identity/use: "true"`, then change the sink's
  `clientAuth` and `clientAssertionFile` as the recipe shows. Setting the
  label rolls the elitea-main pods.
