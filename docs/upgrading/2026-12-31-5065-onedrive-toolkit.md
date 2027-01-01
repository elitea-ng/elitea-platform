# OneDrive toolkit

What changed: a new toolkit type, `onedrive`. It uses the Microsoft 365 sign-in of the person who runs the agent, through the Outlook credential. The credential lists three more permissions: `Files.Read`, `Files.ReadWrite` and `Files.Read.All`. None is ticked by default, and a stored credential does not change. The toolkit has the **Access** setting; **Read only** is the default. A deletion always asks the person in the chat.

Who is affected: installations that want to use this toolkit, or that want to keep it out.

What to do:

- To use it with a Default app that is registered already: add the file permissions to the app in Microsoft Entra, then add them to the permissions of the app in the console, on the Microsoft apps page. People who signed in before sign in again. A Custom app needs the permissions in Microsoft Entra only.
- If outgoing traffic goes through your own firewall, allow `graph.microsoft.com` and the two hosts of your organization, `<name>.sharepoint.com` and `<name>-my.sharepoint.com`, for the workers. The allowed hosts of a run show `*.sharepoint.com`, because the credential does not name your organization. The toolkit itself connects only to the two hosts of the signed-in person's organization.
- To keep the toolkit out, switch the type `onedrive` off in the toolkit type policy of the console.

Not available yet: sign-in from the desktop and mobile apps, and scheduled runs.
