/**
 * Permission-string constants ported from
 * apps/elitea-ui/src/common/constants.js:521-616 (unit S3, spec §9.3).
 *
 * These are the RBAC permission-string identifiers the backend checks
 * (`configuration.*`, `models.*`) — opaque strings, not brand/design tokens
 * or route definitions. P8 in the spec notes the old app's route guards
 * never actually supplied these; unit R1/R2 are what wires real permission
 * checks — this file is just the typed string catalogue.
 */

export const PERMISSIONS = {
  chat: {
    list: 'models.chat.conversations.list',
    create: 'models.chat.conversations.create',
    canvas: {
      create: 'models.chat.canvas.create',
      update: 'models.chat.canvas.update',
    },
    folders: {
      get: 'models.chat.folders.get',
      create: 'models.chat.folders.create',
      update: 'models.chat.folders.update',
      delete: 'models.chat.folders.delete',
    },
    /**
     * Persistent, cross-conversation personal memory (#870,
     * internal/api/v2/memories). Reuses the two strings the current
     * chat-config/project-context reads and the conversation update route
     * already declare (`models.chat.conversation.details` /
     * `.update`, router.go's own comment) rather than a new memories-scoped
     * permission — memory read/write is not a wider claim than reading or
     * editing the conversation itself.
     */
    /**
     * Archive and unarchive (client contract 1.10). The archive is the
     * project's — it takes the chat out of every member's lists — so the
     * routes ask for the conversation edit right, which the RBAC seed grants
     * admins and editors, not viewers (router.go, `conversation_archive`).
     */
    archive: 'models.chat.conversation.edit',
    memories: {
      list: 'models.chat.conversation.details',
      write: 'models.chat.conversation.update',
    },
  },
  applications: {
    list: 'models.applications.public_applications.list',
    /**
     * The PROJECT-scoped agent list, as opposed to `list`'s public feed.
     *
     * Both strings exist in the legacy RBAC catalogue (`testdata/legacy/
     * legacy-rbac-static-catalog.json`), but only this one is granted by the
     * RBAC seed a fresh Go deployment ships with. See `PERMISSION_GROUPS`.
     */
    projectList: 'models.applications.applications.list',
    create: 'models.applications.applications.create',
    publish: 'models.applications.publish.post',
    export: 'models.applications.export_import.export',
    /** The import wizard's POST is mounted behind this (router.go); a Viewer holds only `export`. */
    import: 'models.applications.export_import.import',
    fork: 'models.applications.fork.post',
    delete: 'models.applications.application.delete',
    update: 'models.applications.application.update',
  },
  pipelines: {
    list: 'models.applications.public_applications.list',
    create: 'models.applications.applications.create',
    publish: 'models.applications.publish.post',
    export: 'models.applications.export_import.export',
    import: 'models.applications.export_import.import',
    fork: 'models.applications.fork.post',
    delete: 'models.applications.application.delete',
  },
  /**
   * `skills.list` gates the Workshop Skills nav row (`PERMISSION_GROUPS.skills`),
   * matching the backend's `GET /elitea_core/skills/prompt_lib/{projectId}` check.
   * `skills.publish` is the string `internal/api/router.go` mounts the four
   * project-scoped skill-publishing routes behind. The other skill verbs the
   * legacy catalogue carries (`create`/`update`/`delete`) are not declared here
   * because nothing in this app gates on them yet, and a constant with no reader
   * is what the dead-code gate exists to catch.
   */
  skills: {
    list: 'models.applications.skills.list',
    /** POST /skills: also what a fork needs to write a skill into the target project. */
    create: 'models.applications.skills.create',
    publish: 'models.applications.skills.publish',
    /** Binding an icon to a skill version (PUT upload_skill_icon); the publish check needs an icon. */
    updateIcon: 'models.applications.skills.upload_icon.update',
  },
  users: {
    view: 'configuration.users.users.view',
    edit: 'configuration.users.users.edit',
    create: 'configuration.users.users.create',
    delete: 'configuration.users.users.delete',
  },
  projectContext: {
    view: 'models.project_context.view',
    edit: 'models.project_context.edit',
  },
  /**
   * The project identity writes (name, description, icon). Admin only, from
   * shared migration 0136 (#6789). The project context stays on
   * `projectContext.edit`.
   */
  projectSettings: {
    edit: 'models.project_settings.edit',
  },
  secrets: {
    view: 'configuration.secrets.secret.view',
    list: 'configuration.secrets.secret.list',
    edit: 'configuration.secrets.secret.edit',
    create: 'configuration.secrets.secret.create',
    delete: 'configuration.secrets.secret.delete',
    hide: 'configuration.secrets.secret.hide',
    unsecret: 'configuration.secrets.secret.unsecret',
  },
  artifacts: {
    create: 'configuration.artifacts.artifacts.create',
    delete: 'configuration.artifacts.artifacts.delete',
    view: 'configuration.artifacts.artifacts.view',
    buckets: {
      delete: 'configuration.artifacts.buckets.delete',
      update: 'configuration.artifacts.buckets.update',
      create: 'configuration.artifacts.buckets.create',
      view: 'configuration.artifacts.buckets.view',
    },
  },
  toolkits: {
    list: 'models.applications.tools.list',
    details: 'models.applications.tool.details',
    create: 'models.applications.tools.create',
    update: 'models.applications.tool.update',
    delete: 'models.applications.tool.delete',
    patch: 'models.applications.tool.patch',
    fork: 'models.applications.fork.post',
    export: 'models.applications.tools.export',
  },
  configuration: {
    delete: 'configurations.configuration.delete',
    update: 'configurations.configuration.update',
  },
  litellm: {
    section: 'configuration.litellm',
    edit: 'configuration.litellm.edit',
  },
  index: {
    schedule: 'models.applications.index_meta.edit',
  },
  /**
   * Agent Evaluation — the dimension library, the datasets and the runs.
   *
   * The baseline's `EVAL_PERMISSIONS` block carries seventeen strings across
   * dimensions, suites, datasets, runs and human scores. TEN are declared here,
   * and the other seven are not: no route in this deployment gates on
   * `suite.*`, `human_score.*` or `run.delete`, nothing grants them, and a
   * constant with no reader is what the dead-code gate exists to catch. They
   * arrive with the routes.
   *
   * There is deliberately no `runCancel`. The reference declares none, and the
   * cancel route is gated on `run.create` — the right that started a run is the
   * right that stops it.
   *
   * Gated in `internal/api/router.go`, granted by
   * `migrations/shared/0104_evaluation_dimension_permissions.sql` and
   * `migrations/shared/0116_evaluation_dataset_run_permissions.sql` — reads to
   * admin/editor/viewer, writes to admin/editor.
   */
  evaluation: {
    dimensionRead: 'models.applications.evaluation.dimension.read',
    dimensionCreate: 'models.applications.evaluation.dimension.create',
    dimensionUpdate: 'models.applications.evaluation.dimension.update',
    dimensionDelete: 'models.applications.evaluation.dimension.delete',
    datasetRead: 'models.applications.evaluation.dataset.read',
    datasetCreate: 'models.applications.evaluation.dataset.create',
    datasetUpdate: 'models.applications.evaluation.dataset.update',
    datasetDelete: 'models.applications.evaluation.dataset.delete',
    runRead: 'models.applications.evaluation.run.read',
    runCreate: 'models.applications.evaluation.run.create',
    humanScoreRead: 'models.applications.evaluation.human_score.read',
    humanScoreCreate: 'models.applications.evaluation.human_score.create',
  },
  /**
   * Project monitoring of agents (ADR-0040 Amendment 1, issue 4129), granted
   * by `migrations/shared/0410_agent_monitoring.sql`: the list to project
   * admin and editor, the rest to project admin only.
   */
  monitoring: {
    read: 'models.applications.evaluation.monitoring.read',
    manage: 'models.applications.evaluation.monitoring.manage',
    consent: 'models.applications.evaluation.monitoring.consent',
    analyze: 'models.applications.evaluation.monitoring.analyze',
  },
  /**
   * See and manage every webhook of a project (ADR-0069 decision 12, issue
   * 4554), granted to the project role admin by
   * `migrations/shared/0438_webhook_manage_permission.sql`: list every
   * webhook, pause another member's, change an owner, resume a suspended one,
   * set limits above the platform default, and cancel a request.
   */
  inboundWebhooks: {
    manage: 'models.applications.webhooks.manage',
  },
  /**
   * Project backup and restore (issue 3920), granted to the project role admin
   * by `migrations/shared/0451_project_backups.sql`.
   */
  projectBackup: {
    create: 'project.backup.create',
    download: 'project.backup.download',
    restore: 'project.restore.apply',
  },
  /** The analytics reads: usage and cost, by user too. The server gates every analytics route on it. */
  analytics: {
    view: 'models.monitoring.tracing.view',
  },
  /**
   * The outbound project webhook registry (issue #876).
   *
   * These four strings are IDENTICAL to `configuration.{update,delete}` above
   * plus two more from the same family — not a coincidence. Gated in
   * `services/elitea-main/internal/api/webhook/handler.go`, which reuses the
   * `configurations.configuration*` permissions rather than inventing new
   * ones: see that file's header for why (the strings are already GRANTED by
   * migrations/shared/0072, so a webhook route never answers 403-for-everyone
   * on a clean database the way a brand-new permission name would).
   */
  webhooks: {
    list: 'configurations.configurations.list',
    details: 'configurations.configuration.details',
    create: 'configurations.configuration.create',
    update: 'configurations.configuration.update',
    delete: 'configurations.configuration.delete',
  },
  /**
   * Project HTTP action rules (T-5D). `manage` (project admins) reads and
   * writes full rules; `list` (admin, editor, viewer) reads names and the
   * enabled flag only. Granted by migrations/shared/0270.
   */
  httpActionRules: {
    manage: 'models.http_action_rules.manage',
    list: 'models.http_action_rules.list',
  },
  /**
   * Project DB action rules (T-5E 5e-2). `manage` (project admins) reads and
   * writes full rules; `list` (admin, editor, viewer) reads redacted names,
   * dialect, mode and enabled flags only. Granted by migrations/shared/0288.
   */
  dbActionRules: {
    manage: 'models.db_action_rules.manage',
    list: 'models.db_action_rules.list',
  },
} as const;

/**
 * `constants.js:609-616` — the permission a nav entity needs at minimum to
 * render.
 *
 * `agents`/`pipelines` accept EITHER the public-feed list permission the
 * baseline names or the project-scoped one (`applications.projectList`).
 * The baseline's single string is `models.applications.public_applications.
 * list`, which the Go RBAC seed does not grant to any role — so on a real
 * install both rows vanished from the rail while Chats, Skills, Toolkits,
 * MCPs, Credentials, Applications and Artifacts all rendered, and the
 * production reference shows all three of Chats/Agents/Pipelines. A caller
 * who can list the project's own agents can use both screens; gating them on
 * a permission nothing issues only ever hid working pages.
 */
export const PERMISSION_GROUPS = {
  chat: [PERMISSIONS.chat.folders.get],
  agents: [PERMISSIONS.applications.list, PERMISSIONS.applications.projectList],
  pipelines: [PERMISSIONS.pipelines.list, PERMISSIONS.applications.projectList],
  skills: [PERMISSIONS.skills.list],
  credentials: [PERMISSIONS.toolkits.list],
  artifacts: [PERMISSIONS.artifacts.view],
  toolkits: [PERMISSIONS.toolkits.list],
} as const;
