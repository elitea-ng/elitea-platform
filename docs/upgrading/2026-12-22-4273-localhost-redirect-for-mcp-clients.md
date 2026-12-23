# `localhost` return addresses for MCP clients that cannot send an IP address (#4273)

**What changes.** A client of the kind `mcp` that sends `http://localhost:PORT/...`
as its return address (Claude Code and Gemini CLI do) can now sign in, when its
entry in the `NATIVE_CLIENTS_PATH` file sets the new key
`allow_localhost_redirect: true`. The entry then lists `http://localhost/<path>`
among its `redirect_uris`: no port, no query, no fragment; the client may use
any port at sign-in, and the path must match exactly.

**Nothing changes unless you opt in.** The key defaults to off. Without it,
`localhost` is refused exactly as before for every client, and it is always
refused for an `app` client. Also unchanged: `https` return addresses stay
`mcp`-only and private-use schemes stay `app`-only.

**Who is affected.**

- Operators who run Claude Code or Gemini CLI against the MCP endpoints can set
  the key on the client's file entry (see Agentic administration in the admin
  guide).
- A file entry that sets the key on an `app` client, or that lists `localhost`
  without the key, stops `elitea-main` from starting (the file is validated at
  boot, as before). Existing files are not affected: none could list
  `localhost`.
- The admin console and the admin API cannot set the key and still refuse
  `localhost`; the Native clients editor shows the refusal reason. The key is
  not stored in the database, so there is no migration and no API change.

**Only the exact host `localhost` is accepted.** `localhost.`,
`localhost.example.com`, `127.0.0.2`, decimal, hex or octal spellings of
`127.0.0.1` and IPv6 forms other than `[::1]` stay refused. A registered
`localhost` does not match `127.0.0.1` or `[::1]`, and the reverse. The token
request must still present the exact return address used at sign-in.

**Risk, stated plainly.** `localhost` is resolved on the machine that runs the
client. On a machine whose name resolution or hosts file was tampered with, the
sign-in code can be sent to another host. What bounds it: PKCE `S256`, the
single-use code that lives 60 seconds, the person's approval on the consent
page and the exact path. Set the key only for a client that cannot send an IP
address.

**New refusal codes.** A sign-in that is refused for its return address shows
`native_auth.redirect_not_registered` (the address is not registered) or
`native_auth.redirect_host_refused` (it uses `localhost` and the client may not).
Both are in the error guide.

**Rollback.** Remove the key from the entry (or the entry) and restart
`elitea-main`; clients that used `localhost` then cannot sign in again.
