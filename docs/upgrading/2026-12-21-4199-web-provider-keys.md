# Admin console: platform keys for the web search providers (#4199)

Issue: #4199 (story D of the admin console redesign, #4196).

What changed: **Models and spend › Providers and models** gains a second tab, **Search and web providers**, with one row per web search provider: whether agents may use it, whether the platform holds a key for it, and the actions on that key (set or replace, test, remove). A key set there is the shared one in the public project that every project without its own credential of that type resolves to at run start; a project's own credential still wins, and Shodan still accepts only a project's own key. Before this, the only way to set such a key was to create a shared credential by hand. The Web Search section of Configuration now points at the tab.

The page is served by new admin routes under `/api/v2/admin/web-providers` (list, set or replace a key, remove a key, test the stored key). They create, update and delete the same shared configuration row, with the same vault sealing, normaliser and connection test the credential pages use; there is no second credential path. A key never appears in a response, a log, an audit entry or an error, including a failure reported by the provider. A write for Shodan is refused with the registered error code `toolkit.web_provider_not_shareable`. Switching a provider on or off writes `web_search.enabled_providers` through the existing platform configuration path, so its validation and audit apply.

Permission: none is new. The routes use the Models and spend catalogue permissions (`llm.catalogue.view` to read, `llm.catalogue.manage` to write), the same as the platform provider pages. Switching a provider on or off needs the Web Search section's own permission, so a role may set keys without being able to switch providers; the panel shows the switches read only in that case. No migration.

Critical actions: setting or replacing a key is a critical change (a reason is required, an access token is refused, and under an administrator-scope elevation it is announced like other critical changes). Removing a key is a dangerous action that needs a reason. Testing a key is an ordinary write. The three routes are in the separation matrix, the action table and the console document; the break-glass elevation table lists them.

API contract: unchanged. Admin-panel routes are not part of `v2.yaml`, so the contract version is not bumped.

Who is affected: administrators with the Models and spend permissions. The desktop app wraps the same web build and gets the tab with it. The admin console is not in the mobile app. The admin visual baselines for the new page (dark and light) are new, and the Providers and models page now carries a tab strip.

What to do: nothing. To use the new tab, set a key per provider and switch the provider on. Regenerate the admin visual baselines if you run visual regression tests against the console.
