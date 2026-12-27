# Upgrade to GUIDs: the stop finds the sandbox supervisor, and files can be deleted after the upgrade (#4765, #4766)

**What changed.** Version 9.0.1 fixes two faults of 9.0.0. Upgrade directly to 9.0.1 and do not stop at 9.0.0.

- **The upgrade job stops exactly the platform (#4766).** The job now finds a Deployment by the label `app.kubernetes.io/instance=<release>` on the Deployment or on its pod template. The sandbox supervisor had the label on its pods only, so 9.0.0 counted its pod as a writer, never stopped it, and returned to the old version after five minutes (exit `6`, no data changed). The chart now sets the label on the supervisor Deployment (`metadata.labels` only; `spec.selector` is unchanged, so the Deployment is not recreated). The new value `upgrade.exempt` names Deployments of other charts with the same release name that must keep running. In step A1 the job refuses, before anything stops, when a writer pod belongs to nothing that it stops, and when a Deployment that it would stop is not rendered by the new chart, asks for replicas and has a `helm.sh/chart` label of a chart that is not one of ours (for example `rustfs-0.8.0`). It writes a warning for any other Deployment that it stops and the new chart does not render, and a Deployment of an older release of our own charts is still stopped.
- **Deleting files after the upgrade (#4765).** In 9.0.0 deleting a stored file failed in a project whose GUID begins with a digit, because the wrapper of the file copy stayed active after the conversion and read the GUID as a number. On a converted database 9.0.1 does not use that wrapper and no longer logs "the setting is off but copies exist". `STORAGE_GUID_COPIES=copy` or `remove` is ignored there: the server logs one warning and starts no background copy. `elitea-main storage-guid-copies --run` is refused, and without `--run` it prints the status with `"converted": true`. The state tables stay until the clean-up after `upgrade.keepDays`, which still removes the old file names.

**Migrations.** None.

**What to do.**

- Before the upgrade, if another chart is installed in the namespace under the same release name (an object store, for example), set `upgrade.exempt` to the names of its Deployments, for example `upgrade.exempt: [rustfs]`. Without it the job refuses in step A1 and names the Deployment. If the Deployment writes to the platform's stores, scale it to 0 instead.
- Installations already on 9.0.0: upgrade to 9.0.1. Nothing else is needed, and no data has to be repaired. Do not drop the `elitea_storage.guid_*` tables.
- Remove `STORAGE_GUID_COPIES` from `main.env` after the upgrade. It is ignored there.
- If you must start the upgrade with 9.0.0, follow "Known faults of 9.0.0" in the page [Upgrade to 9.0.0](/deployment/upgrade-to-9): label the supervisor Deployment, and put `elitea.ai/upgrade-exempt=true` on the Deployment and pods of the other chart.
