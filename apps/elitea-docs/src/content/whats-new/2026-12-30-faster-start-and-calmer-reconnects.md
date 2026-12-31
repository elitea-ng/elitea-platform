---
date: 2026-12-30
---
## Smaller language files, and calmer reconnects when the connection drops

The language files of the web app are smaller. Each language other than English is about 17 KiB smaller to download, and the texts are the same. The web server of the app now sends script, style and icon files already compressed, so it uses less processor time for each page, and it answers a plain health check at `/healthz`. The files of your brand, such as the logo, are checked again by the browser each time and are only downloaded again when they changed.

When the connection of a chat is lost, the app now waits a random time before it tries again, so many people who lost the connection together do not all come back in the same second. If the server asks the app to wait, the app waits at least that long. When the connection stays lost longer than a short time, the chat shows "Connection interrupted. Reconnecting to the existing run." with a **Retry** button that tries again at once. The answer of the run is not lost: the chat continues from where it stopped. The budget warning of a project is now read when you open the app and when the live connection comes back, and it is updated when the project reports a budget alert. With a live connection it also checks the budget when you return to the tab and every 15 minutes, so the warning goes away after the budget is raised. Without a live connection it checks every minute.
