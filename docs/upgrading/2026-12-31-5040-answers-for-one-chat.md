# Answers for one chat and a check of each call under Auto-discovery (#5040)

- **What changed.**
  - Tenant migration `0291_discovery_clearances.sql` adds the tables `conversation_discovery_clearances` and `conversation_discovery_asks` and the column `chat_participant_mapping.attached_by_discovery`. The column has a constant default, so no row is written again. Each statement waits at most 5 seconds for a lock; a migration that cannot get it stops, and you can run it again.
  - Past **Legacy**, the release guard of Auto-discovery (Console › Agents › Agent rules › Approvals › Auto-discovery) makes the worker ask `elitea-main` about each call of a tool in a run that Auto-discovery starts. The request is the gRPC method `CheckDiscoveryCall` on the existing content service, so no port and no setting is new.
- **Who is affected.** Every deployment runs the migration. The check applies only to deployments that move the release guard past **Legacy**. With **Legacy**, the default, chats work as before.
- **What to do.**
  - Nothing for the upgrade itself.
  - Move the guard past **Legacy** only after every replica of `elitea-main` has this version. A replica without the method cannot confirm a call: the worker then asks the person, and an approved call does not run. Send the message again once the upgrade is complete.
