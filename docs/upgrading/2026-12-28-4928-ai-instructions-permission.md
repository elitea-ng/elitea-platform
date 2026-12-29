# AI instructions need `platform.texts.manage`

**What changed.** The AI instructions (Settings › Service Prompts) are now changed on **Console › Platform › AI instructions**. They need the new permissions `platform.texts.view` (open and read the page) and `platform.texts.manage` (change). Migration `0452` gives both to the built-in administration roles `super_admin` and `admin`, on a new and on an existing install. No data moves: the stored rows stay where they are, and reading is unchanged for every project.

**What is guaranteed now.** Every route that writes a `service_prompt` or `environment_settings` row (the configuration routes, the AI client tools and the project restore) needs `platform.texts.manage`, in every project. Holding `configurations.configuration.update` in the public project no longer changes them. No screen ever wrote these rows in a project other than the public one.

**Environment.** The values of Settings › Environment (the sender name of system messages and the error display time) had no effect in the web app. They are no longer offered; stored values stay and are not deleted.

**Who is affected.** A person who changed these settings only with a project role in the public project, and holds no administration role. Their edit now answers `403`, and the Settings rows are gone.

**What to do.** Decide who may change them. Grant `platform.texts.manage` (with `platform.texts.view`) to that person's administration role, or to a custom administration role. Nothing to do for a deployment where only global or platform administrators changed them.
