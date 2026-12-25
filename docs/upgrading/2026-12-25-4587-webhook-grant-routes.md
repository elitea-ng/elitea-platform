# Grants for inbound webhooks: routes and run-time checks (#4587, ADR-0069)

**What changed.** The owner of an agent webhook can now make a grant that lets named tools run without asking. There are seven new routes: make, read, renew and withdraw a grant of a webhook, withdraw every grant of a project, and read and set the switch of a project. Before every run of an agent webhook the server reads the grant again and ends it when something it was made for has changed.

**Who is affected.** Nobody on upgrade. The platform setting **Webhook Grants** is `forbidden` by default, and every grant is refused until an administrator sets it to `allowed` and a project turns it on. Every webhook asks for approval as before.

**What to do.** Nothing, unless you want webhook grants. Before you set **Webhook Grants** to `allowed`, check these:

- A grant covers only tools that write or send. A delete, a payment and a code run always ask.
- An agent at the critical tier cannot have a grant.
- A toolkit with a list of allowed targets needs that list set before an owner can name its tools.
- Making a grant replaces the secret of the webhook with no overlap. Tell the owner to update the sender at once.

No migration is added by this change. It uses the tables of tenant migration 0279, described in the note for #4559.
