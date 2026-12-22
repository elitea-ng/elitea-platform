# Admin console: Cmd/Ctrl+K command palette

Issue: #4202 (story F of the admin console redesign, #4196).

What changed: the admin console has a search, opened with Cmd+K (macOS) or Ctrl+K, with the **Search** row at the top of the sidebar, or with `/` outside a field. It finds pages, tabs, Configuration and Agent policies sections and fields, and users, projects, models, toolkit types, roles and tokens. It is built in the browser from the capability document and the list endpoints the console already reads (`search` on the users and projects lists, `q` on the model catalogue); no server endpoint, API contract, permission, setting or stored value changed. Three pages read a link the search opens: Users, Projects and Models and pricing prefill their search box from `?q=`, and Configuration opens the section named by the address `#section` (Agent policies scrolls to it).

Who is affected: administrators. Every admin page's sidebar gains the **Search** row, so a screenshot or a UI test that counts the sidebar's rows sees one more. Ctrl+K and `/` are taken by the console while it is open. The last eight results are kept in the browser's local storage under `el.admin.palette.recent.<user id>` and are removed at sign-out.

What to do: nothing. If you run visual regression tests against the console, regenerate the admin baselines.
