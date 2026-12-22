# Admin Configuration: correct rows, texts and menu paths

Issue: #4197 (the Admin console redesign milestone).

What changed: on **Admin › Configuration**, the **LLM Governance** and **Service Descriptors** rows no longer read "Not available here". Each is now a link to its own page, as Authentication, LLM Proxy, Native clients and Microsoft apps already were. The server's explanations for the sections that live on other pages now name the page in the console (for example "Admin › Platform › Client applications") instead of an API route. The Help Center empty-state text says "Admin › Configuration › Help Center", the place the section is edited. The admin docs, the web search, cloud browser, from-scratch and GCP guides use the current menu paths (Admin › Models and spend › Tool prices, Admin › Models and spend › Providers and models).

Who is affected: administrators reading the Configuration page and the docs. No setting, permission, route or stored value changes.

What to do: nothing. The schema list gains a `managed_surface` word on the `governance` (`llm_governance`) and `service_descriptors` sections; a client that does not know it keeps showing the section's reason, as before.
