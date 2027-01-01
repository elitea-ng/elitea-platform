# SharePoint toolkit: Access setting and file tools

What changed: the `sharepoint` toolkit has an **Access** setting, **Read only** or **Read and write**, and seven new tools: `search_files`, `get_file_info`, `save_file_to_artifacts`, `create_folder`, `move_file`, `copy_file` and `delete_file`.

- A new toolkit is **Read only**. This is also so when a client creates it over the API and does not send `access`: the tools that change the site, `upload_file` for example, are then not given to the agent.
- A toolkit that was saved before the update keeps reading and writing with the tools that are selected in it. It gets no new tool by itself.
- The bytes of a file go only to and from the two hosts of the organization of the configured site, `<name>.sharepoint.com` and `<name>-my.sharepoint.com`. A sharing link to a file of another organization is refused.

Who is affected: installations whose scripts create SharePoint toolkits over the API, and people who read files of other organizations through sharing links.

What to do:

- In a script that creates a SharePoint toolkit that must change the site, send `"access": "read_write"` in the settings.
- To take the tools that change the site away from a stored toolkit, open it and set **Access** to **Read only**.
