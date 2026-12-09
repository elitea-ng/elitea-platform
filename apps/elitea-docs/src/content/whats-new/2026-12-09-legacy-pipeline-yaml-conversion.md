---
date: 2026-12-09
---
## Legacy pipeline YAML is converted when you import or paste it

Pipelines from the legacy platform no longer fail on node ids such as `LLM 1`. When you import an export file or paste YAML into the pipeline YAML editor, Elitea renames ids that are not valid to the names the legacy runtime used, updates every reference to them, and fills a missing entry point. You see the list of changes before anything is saved, and you can undo a paste or cancel an import. Discard now also works while YAML edits are unsaved. See [Import pipelines from the legacy platform](/menus/pipelines#import-pipelines-from-the-legacy-platform).
