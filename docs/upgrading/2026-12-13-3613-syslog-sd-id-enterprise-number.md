# Syslog export: the structured data id uses the registered enterprise number (#3613)

**What changes.**

- The syslog export sink's structured data element is now
  `[elitea@44984 …]`, not `[elitea@32473 …]`. RFC 5424 wants an SD-ID of
  the form `name@<private enterprise number>`. 44984 is the IANA Private
  Enterprise Number of the product's publisher, EPAM Systems. 32473 was the
  number RFC 5612 reserves for documentation, used until now.
- The parameter names (`event_id`, `event_type`, `source`, `outcome`, …)
  and the rest of the message are unchanged.
- A sink whose `options.structured_data_id` is set keeps that value.

**What you do.**

- A SIEM parser or rule that keys on the parameter names needs no change.
- One that matches the SD-ID itself (for example `_SDATA.elitea@32473.*` in
  syslog-ng, or `elitea@32473` in a Splunk or Sentinel transform) must match
  `elitea@44984`. During the rollout, match both.
- To keep sending the old id for a while, set the sink's
  `options.structured_data_id` to `elitea@32473`, and remove it once the
  receivers match the new one.
