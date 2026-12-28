---
date: 2026-12-07
---
## The web application reports its own errors

When the web application hits an error (a page that fails to draw, an uncaught exception), it now sends a short error report to your deployment, and to nobody else: the kind of error, its message and stack with addresses, home folders and tokens removed, the app version and the route template, never the page address or conversation text. It is on by default at the `errors` level, at most a few reports a minute. An administrator turns it off by setting **Web Application** to `default_off` or `forbidden` in **Admin › Configuration › Client Telemetry**. See [The web application's reporter](/console/enterprise-controls/client-telemetry#the-web-applications-reporter).
