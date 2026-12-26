# Document extractor exports spans over mTLS, and project delete purges the workspace store (#3899, #3853)

What changed, for the document extractor (#3899): the `doc-extractor` container in the worker pod is now built with the OTLP/gRPC exporter and, with `otelCollector.mtls.enabled` on (the default), mounts its own collector client certificate (Secret `<collector>-client-doc-extractor`, commonName `elitea-doc-extractor`, volume `otel-client-tls-extractor`, read-only), issued like the other clients and rendered only while the extractor runs. It is not the worker's: the worker container does not mount it and the extractor does not mount the worker's. Before, the chart gave it `OTEL_EXPORTER_OTLP_PROTOCOL=grpc` and no exporter or certificate, so it logged `this build has no OTLP/gRPC exporter` at start and exported nothing. Its one span per `Extract` call now reaches the collector.

Why not plain HTTP: the collector's HTTP port 4318 is plaintext and its NetworkPolicy admits elitea-main alone. Pointing the extractor there would have meant a plaintext hop and a wider policy. The certificate has no DNS or URI name, so every other mTLS service refuses it, and it can be replaced alone. Code execution in the document parser can read only this certificate's key, which can send telemetry to the collector as `elitea-doc-extractor` and nothing else.

What changed, for project deletion (#3853): deleting a project now also removes its rows in the workspace tables (`elitea_runtime.workspace_segments`, `workspace_refs`, `workspace_handoffs`, `workspace_turn_changes`, `workspace_change_diffs`) and purges the objects of its workspace segments, from the default store or from the dedicated workspace bucket (`main.env.STORAGE_WORKSPACE_BUCKET`), whichever holds them. It is a new cleanup-journal step, `workspace_store`, that runs first, so a delete that crashes or fails part-way finishes on the journal's retry. The segment rows stay until their objects are gone, because in a dedicated bucket they are the only record of the keys. Another project's rows and objects are never touched. There is no migration.

Who is affected: operators who run the Helm chart with the collector's mTLS on (a new Certificate and Secret appear; the extractor's spans); operators who delete projects that used a cloud workspace (the leftover rows and, with a dedicated workspace bucket, objects).

What to do: nothing. The extractor image and the chart roll together. After the upgrade, a project delete that reports `workspace_store` pending means the workspace store could not delete an object; the journal retries it, and the message names the segment. Workspace objects left by projects deleted before this release are removed by the reconciler pass described below, when the deletion is recorded as completed.

During a rolling upgrade, a replica from the previous release can finish a project
deletion from its shorter step list. The deletion reconciler of the new release
therefore also looks for projects whose deletion is recorded as completed, that
have no project row, and that still have workspace objects. It removes those
objects and their workspace rows. A project that is missing with no recorded
deletion, for example after a partial restore, keeps everything.
