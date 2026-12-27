---
date: 2026-12-17
---
## Images from other sites show as links unless an administrator allows them

A deployment that never saved **Configuration › Markdown Image Hosts** now uses `allowlist`, the same as a new install: an image in an answer loads only from this deployment and the hosts an administrator lists, and any other image shows as a link. Upgraded deployments used to load images from every host until an administrator switched the setting. A saved setting, including `open`, is kept. The mobile app never loads remote images in answers. See [Markdown image hosts](/console/enterprise-controls/content-controls#markdown-image-hosts).
