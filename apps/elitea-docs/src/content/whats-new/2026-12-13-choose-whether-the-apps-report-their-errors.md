---
date: 2026-12-13
---
## Choose whether the apps report their errors

**For administrators: a Client Telemetry policy.** **Admin › Configuration › Client Telemetry** sets, for the web application, the desktop app and the mobile app, whether the app may report its own errors to your deployment: `forbidden`, `default_off`, `default_on` or `required`, and the level an app reports at when it is on. The web application is `default_on`, and the desktop and mobile apps are `default_off`. A report goes to your deployment only, never to anyone else. Reading the section needs `platform.config.view`, and saving it needs `platform.config.manage`. See [Client telemetry](/console/enterprise-controls/client-telemetry#the-policy).
