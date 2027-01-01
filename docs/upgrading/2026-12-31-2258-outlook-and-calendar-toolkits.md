# Outlook and Calendar toolkits

What changed: two toolkit types are new, `outlook` and `outlook_calendar`. They use the Microsoft 365 sign-in of the person who runs the agent, through the Outlook credential. The credential lists four more permissions: `Calendars.Read`, `Calendars.ReadWrite`, `Calendars.Read.Shared` and `Calendars.ReadWrite.Shared`. None is ticked by default, and a stored credential does not change.

A toolkit has an **Access** setting: **Read only** (the default) or **Read and write**. Sending, replying, deleting and each calendar change ask the person in the chat before each call, whatever the approval policy says.

Who is affected: installations that want to use these toolkits, or that want to keep them out.

What to do:

- To use the calendar with a Default app that is registered already: add the calendar permissions to the app in Microsoft Entra, then add them to the permissions of the app in the console, on the Microsoft apps page. People who signed in before sign in again. A Custom app needs the permissions in Microsoft Entra only.
- If outgoing traffic goes through your own firewall, allow `graph.microsoft.com` for the workers and `login.microsoftonline.com` for the main service.
- To keep the toolkits out, switch the types `outlook` and `outlook_calendar` off in the toolkit type policy of the console (see "App requests and toolkit types" in the documentation).

Not available yet: sign-in from the desktop and mobile apps, and scheduled runs.
