# The receipts of launches can name a toolkit (#5041)

- **What changed.**
  - Shared migration `0475_toolkit_launch_receipts.sql` replaces the check of the column `kind` of `elitea_runtime.execution_delegated_launches`. It allows `agent`, `pipeline` and `toolkit`. Every row that is there stays valid. The migration waits at most 5 seconds for the lock of the table and then reads the table once. A migration that cannot get the lock stops, and you can run it again.
  - With the release guard of Auto-discovery (Console › Agents › Agent rules › Approvals › Auto-discovery) at **Governed, with toolkits**, `elitea-main` accepts the launch of a toolkit from a chat: one run with this one toolkit, inside the run of the chat.
  - A launch is refused with `TOOLKIT_LAUNCH_NOT_AVAILABLE` while the database still has numbers for ids, before the switch to GUIDs.
- **Who is affected.** Every deployment runs the migration. The launch applies only to deployments that set the release guard to **Governed, with toolkits**. With **Legacy**, the default, chats work as before.
- **What to do.**
  - Nothing for the upgrade itself.
  - Set the guard to **Governed, with toolkits** only after every replica of `elitea-main` has this version. An older replica answers the launch of a toolkit with "not found".
