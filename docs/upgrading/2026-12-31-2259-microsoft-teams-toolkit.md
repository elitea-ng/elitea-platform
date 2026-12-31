# Toolkits: Microsoft Teams (issue 2259, ADR-0057)

**What changed.** The toolkit type `teams` is new. It has five tools that read (`list_teams`, `list_channels`,
`list_chats`, `find_chat_messages`, `search_teams_messages`) and two that send (`send_chat_message`,
`send_channel_message`). The setting Access is Read only by default; Read and write adds the two that send,
and both always ask a person first. The toolkit uses the `teams` credential that exists already. There is no
database migration and no new configuration value.

**Who is affected.** Operators who want to offer the toolkit. Nothing changes for a deployment that does not.

**What to do.**

1. Give the Microsoft Entra app these delegated Microsoft Graph permissions. For Read only:
   `User.ReadBasic.All`, `Chat.Read`, `Team.ReadBasic.All`, `Channel.ReadBasic.All`. For Read and write, also:
   `ChatMessage.Send`, `Chat.Create`, `ChannelMessage.Send`.
2. `search_teams_messages` also needs `ChannelMessage.Read.All`. An Entra administrator must consent to it.
   Without it the other six tools work.
3. If you use a Default app, add the same permissions to its ceiling for the type Teams (Console, Microsoft
   apps).
4. The worker must reach `graph.microsoft.com`. If your cluster limits outbound traffic by host, allow it.
5. To keep the toolkit out of the pickers, restrict the type `teams` in the console.

A sign-in lasts about one hour, and scheduled runs cannot use the toolkit until a stored sign-in ships.
