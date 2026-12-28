---
date: 2026-12-11
---
## Export to Splunk over HEC

**Export sinks can send to the Splunk HTTP Event Collector.** A webhook sink with the format `splunk_hec` sends each event as a HEC event object with the token as `Authorization: Splunk <token>`. You choose how delivery is confirmed with the required `ack` option: `required` for Splunk Enterprise waits for the indexer acknowledgement and sends a batch again on a new channel if none arrives in time; `off` for Splunk Cloud Platform counts HTTP 200. The token is sealed (or a mounted file) and never shown. See [Splunk HTTP Event Collector](/console/audit-trail#splunk-http-event-collector).
