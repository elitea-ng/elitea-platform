# Audit export webhook: static headers, body framings, a byte limit and Retry-After (#2391, #2661)

**What changes.**

- A webhook sink of `main.auditExport.sinks[]` can authenticate with
  static headers. `authMode: static_header` sends one to four headers from
  the file `headersFile` names (a JSON object of names to values, for
  example an API key). `static_header_hmac` sends those headers and the
  HMAC signature. `hmac` stays the default and still needs `keysFile`.
- A webhook sink can frame its body as `json_array` (a bare array) or
  `ndjson` (one event per line). These two framings carry the batch id in
  the header `X-Elitea-Batch-Id`. `envelope` stays the default.
- `maxBatchBytes` (16384 to 4194304, default 524288) limits the body of one
  request. A larger batch is split into more requests, in order. With
  `maxBatchBytes` set, a single event larger than the limit is
  dead-lettered on its own after five passes. Without it, such an event is
  sent in a request of its own, as before, so an upgrade dead-letters
  nothing. The default limit also applies to the existing webhook sinks: a
  batch above 512 KiB is now sent as more than one request.
- A `Retry-After` header (seconds or an HTTP date) on a 429 or a 503 is now
  honoured, up to 5 minutes, in place of the backoff. Nothing is
  dead-lettered while the sink waits.
- A 413 stays a content refusal, like a 400 and a 422: the batch is split
  in halves, down to single events.

**Who is affected.** Nobody needs to act. Existing sinks keep `hmac` and
`envelope`, and their bytes and headers on the wire do not change.
A webhook entry that names a secret file its `authMode` does not read now
refuses the start: remove that key from the entry.

**What to do.** Nothing, unless you want a new mode. To use static headers,
add the headers file to the Secret `main.auditExport.secretName` and set
`authMode` and `headersFile` on the entry. The values are checked at start:
a reserved name (`Content-Type`, `Content-Length`, `Content-Encoding`,
`Host`, `Transfer-Encoding`, `Connection`, `Keep-Alive`,
`Proxy-Connection`, `User-Agent`, `Expect`, `TE`, `Trailer`, `Upgrade`,
`X-Elitea-*`), more than four headers, a value shorter than 8 bytes, or a
value with a line break refuses the start. No migration.
