# Indexing: the document extractor sidecar is on by default (#3796)

**What changed.** `worker.extractor.enabled` is now tri-state, and its default is
`null`: the extractor follows indexing. A release that indexes
(`main.runtime.enabled` and `main.runtime.indexIngestDispatch.enabled`, with the
worker on) now renders the `doc-extractor` sidecar in every worker pod, so PDF and
Office documents (Word, Excel, PowerPoint) are read instead of being reported
skipped. Before, the default was `false` and those files were skipped as
"Unsupported format" on a default install.

**What you will see on upgrade.** One more container per worker pod. Its requests
are 100m CPU and 512Mi memory and its memory limit is 2560Mi
(`worker.extractor.resources`), so the pod's footprint grows by that much per
replica. The worker pods roll once. Nothing else is added: the sidecar listens on
no port, shares a pod-local socket with the worker, and needs no Secret, Service
or NetworkPolicy.

**To keep it off.** Set it explicitly:

```yaml
worker:
  extractor:
    enabled: false
```

`true` and `false` are always honoured. `true` without indexing is still refused
at render time. A release that does not index renders no sidecar, as before.

**Skip reason.** With the sidecar off, a PDF or Office document is now skipped as
`extractor_not_enabled` ("Document extractor not enabled on this deployment")
instead of `unsupported_type` ("Unsupported format"). `unsupported_type` stays for
file types nothing can read. Like `unsupported_type`, it does not make a run
`PARTLY_INDEXED` for a new document. The index report's `reason` for it is
`extractor_not_enabled`; API shapes are unchanged.
