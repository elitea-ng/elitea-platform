---
date: 2026-12-16
---
## Resume a stopped Inventory ingestion without paying twice

Inventory now keeps what the model extracted from each file as soon as the file is done. If a run fails, is stopped or is interrupted, the previous graph stays as it was, and a source whose run stopped short offers **Resume** in the Sources tab. Resume starts an ordinary run, which sends only the unfinished files to the model. A file that the model could not fully read is never kept, so the next run reads it again. See [Resume a stopped run](/integrations/apps/inventory#resume-a-stopped-run).
