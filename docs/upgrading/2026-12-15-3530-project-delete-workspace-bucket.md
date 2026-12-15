# Project deletion: hidden workspace bucket (#3530)

Deleting a project that had used a conversation workspace could never finish.
The project's hidden workspace bucket was not among the buckets deletion
purged, but the step that checks nothing is left counted it, so the
`artifact_buckets` step failed with "N live bucket(s) left to purge" and the
cleanup journal retried it forever, while the workspace objects stayed in
storage.

Deletion now purges every live bucket of the project, the workspace bucket and
the index-artifacts bucket included, and the check counts exactly the same set.

Who is affected: deployments with a project whose deletion is stuck on the
`artifact_buckets` step. What to do: nothing. The cleanup journal retries the
stuck deletion after the upgrade, purges the workspace objects held in the deployment's object store and finishes it.
No migration, no setting.
