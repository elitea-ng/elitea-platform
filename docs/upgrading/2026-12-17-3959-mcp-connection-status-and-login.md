# MCP connection status and Log in where an MCP is used (#3959, #3961)

**What changed.** The web app now shows whether this browser is connected to
an MCP, with **Log in** and **Log out**, where the MCP is used: the agent
**Tools** card, the chat **Participants** panel and the pipeline MCP node and
pickers. "Connected" is the state the MCP's own page shows as **Connected!**: a
stored OAuth login, or a successful tools load for a server that needs no
login. **Log in** runs the same tools load as the MCP page's **Login**, so a
server that needs OAuth opens the authorization dialog and one that needs no
login is connected once its tools load.

Before, the agent card and the chat panel had no **Log in** (the slots for it
were never filled), and the pipeline MCP node said "The *name* server is
disconnected. Log in to use it." for every MCP, a connected one and one that
needs no login included, because the server reports no connection state
(`online` is always null) and the node read anything but `true` as
disconnected.

**Who is affected.** Users of the web app and of the desktop app, which wraps
the web build. The mobile app has no MCP login screen and is not changed.

**What to do.** Nothing. No configuration, migration, API or contract change;
the server still sends `online: null`. The state is kept per browser, so a user
opening an agent in a new browser sees **Log in** until they log in or load the
MCP's tools there.
