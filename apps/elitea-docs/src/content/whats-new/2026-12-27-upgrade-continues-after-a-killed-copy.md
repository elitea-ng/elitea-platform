---
date: 2026-12-27
---
## The upgrade from 8.x continues after its job was killed during the file copy

When the upgrade job was killed at the moment it copied stored files, the next job could take a file name of the killed job for work in progress. It then ended the maintenance window and gave the platform back in its old state, and a person had to start the upgrade again. The next job now continues with these files at once. No data was changed or lost in the old behavior. See [A job that is killed](/deployment/guid-upgrade).
