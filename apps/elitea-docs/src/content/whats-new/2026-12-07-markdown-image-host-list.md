---
date: 2026-12-07
---
## Choose the hosts that answers can show images from

Administrators can set **Configuration › Markdown Image Hosts** to `allowlist` and list the hosts that rendered answers may load images from; any other image shows as a link, so an image address written into an answer cannot send conversation data to an unknown host. New installs start in `allowlist`; upgraded deployments stay `open` until an administrator switches. Widening the list is recorded as a detection-weakening change. The mobile app never loads remote images in answers. See [Markdown image hosts](/console/enterprise-controls/content-controls#markdown-image-hosts).
