# Change of owner of a webhook, and a new permission (#4554, ADR-0069)

**What changed.** A webhook has a new permission, `models.applications.webhooks.manage`: see every webhook of the project, pause another member's webhook,
change an owner, resume a suspended webhook, and set limits above the platform default. Shared migration 0438 gives it to the project role `admin`
and to the `admin` role of every project that saved its own permission list. Tenant migration 0278 adds four columns to `inbound_webhooks` for the request to change an owner; the two user columns take the type that the user ids have in your database at that time, so it is safe before and after the switch to GUIDs. The change of owner, the delivery list, the sample run and the per-webhook limits are available through the API now; the screens for them follow.

**Who is affected.** A project role that is not `admin` does not get the permission. Before this change only the owner could pause or resume a webhook, and an owner could not hand it to another member.
A webhook that is suspended because its owner lost access now stays stopped until an administrator (or the owner) resumes it, and the resume replaces its secret.

**What to do.** Nothing, if the project administrators are the ones who manage webhooks. To give the permission to another role, add `models.applications.webhooks.manage` to that role.
A sender that uses a webhook after a change of owner must be given the new secret: the old one stops working when the change takes effect.
