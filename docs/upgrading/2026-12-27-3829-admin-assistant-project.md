# The hidden project of the admin assistant (#3829, #3830, ADR-0064)

**What changed.** The first start of this release creates one hidden project, named *Admin Assistant*, for the conversations of the admin assistant. It is created at first start whether or not agentic administration or the assistant is switched on. It has no members, no global administrator opens it, and it is absent from every project listing, count, budget table, usage table and export. You will not see it in the console. One migration (shared 0448, additive) adds the tables of the hidden project and of the read-only grant of one assistant turn (fifteen minutes at most, stored as a digest), and triggers that end a grant in the transaction of the event that ends it.

The assistant reads for the person who asked, with that person's own permissions, and changes nothing: every tool that changes something is refused. The workers and elitea-main of this release must run together.

**What to do.** Nothing is needed from you. Two things to know:

- During a rolling upgrade, replicas of the older release do not know the hidden project and still list it, in listings, counts and exports, until the last one is replaced.
- If a report reads the database directly and counts projects, expect one more row until it leaves out the project named in `elitea_auth.admin_assistant_project`.

Upgrade every elitea-main replica before you turn the assistant on.
