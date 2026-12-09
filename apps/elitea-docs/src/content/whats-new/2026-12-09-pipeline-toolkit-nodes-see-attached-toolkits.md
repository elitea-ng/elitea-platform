---
date: 2026-12-09
---
## A pipeline's toolkit node finds the toolkit attached to the pipeline

A toolkit node could refuse to start with "not attached to this pipeline" although **Tools** listed the toolkit, when the toolkit had been attached through the API with the entity type `pipeline`. Agents imported from a file or forked from another project had the same problem: they listed their toolkits and ran without them. Every attachment is now stored the way a run reads it, and existing attachments are converted on upgrade. See [Pipelines](/menus/pipelines).
