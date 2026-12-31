# Project delete: files without a bucket row are removed too (#4516, ADR-0063)

What changed: deleting a project now removes every file of the project in the object store, also the files that no bucket row names: icons, avatars, agent media and skill files, and the run evidence, the code-execution frames and the sandbox packages of the project. Before, only the buckets that had a row were purged. The delete journal has a new step, `project_content`, which runs after `artifact_buckets`. It lists by the project prefix, so it needs no row, and a repeat finds only what is left. A failed step stays pending and is retried like the other steps.

Who is affected: operators who delete projects. A project that was deleted by an earlier release can still have such files in the bucket. They are not removed by this change, because the project has no delete journal row any more.

What to do: nothing. There is no migration. A delete that shows `project_content` as pending means the object store refused a delete; the journal retries it. The agent media of a deleted project is removed with it. A copy of one of its agents in another project that still shows the picture by the address of the source project loses that picture.
