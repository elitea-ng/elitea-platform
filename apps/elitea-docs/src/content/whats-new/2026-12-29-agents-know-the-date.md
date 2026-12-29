---
date: 2026-12-29
---
## Every agent knows today's date

An agent no longer guesses the date. Each message you send carries one short platform note with the day, the weekday and the time zone, for example "sent on Monday, 2026-12-28 (America/New_York)". The web, desktop and mobile apps send the zone of the device; a schedule uses its own zone; a webhook, a heartbeat, an evaluation and an API call use UTC. The note is not shown in the chat, an export, copied text or search, and a message keeps the same note every time it is sent again. A sub-agent, a nested agent and a pipeline model node of the same run get the same date. `{{current_date}}` in instructions renders the same date, in the same zone. See **Instructions, variables, and mentions** in the **Agents** menu.
