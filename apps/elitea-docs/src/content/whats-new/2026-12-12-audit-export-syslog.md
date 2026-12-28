---
date: 2026-12-12
---
## Export to a syslog receiver over TLS

**Export sinks can send to syslog.** A sink of type `syslog` sends each event as one RFC 5424 message over TLS to `syslog+tls://<host>:6514`, with a CEF line or the JSON event as the message. Plain TCP and UDP are refused, the receiver's certificate is always checked, and a client certificate is optional. After a reconnect the sink sends the last minute of events again, so expect duplicates and deduplicate on `event_id`. See [Syslog sink](/console/audit-trail#syslog-sink).
