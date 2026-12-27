# The hidden project of the admin assistant (#3829, ADR-0064)

**What changed.** The first start of this release creates one hidden project, named *Admin Assistant*, for the conversations of the admin assistant. It has no members, no global administrator opens it, and it is absent from every project listing, count, budget table, usage table and export. You will not see it in the console. A migration adds two tables, `elitea_auth.admin_assistant_project` and `elitea_auth.admin_assistant_grants` (the read-only grant of one assistant turn: fifteen minutes at most, stored as a digest), and triggers that end a grant in the transaction of the event that ends it.

**Migrations.** One, additive: shared 0448. Nothing is needed from you.

**What to do.** Nothing. If you count projects outside the console (a report that reads the database), expect one more row until you leave out the project named in `elitea_auth.admin_assistant_project`. Upgrade every elitea-main replica before you turn the assistant on.
