pub(crate) mod ado;
pub(crate) mod ado_boards;
pub(crate) mod ado_plans;
pub(crate) mod ado_repos;
pub(crate) mod ado_wiki;
pub(crate) mod aha;
pub(crate) mod analyse_jira;
pub(crate) mod analysis_core;
pub(crate) mod attachment_host;
// Public only to the worker's composition suites (`test-support`).
#[cfg(any(test, feature = "test-support"))]
pub mod artifact;
#[cfg(not(any(test, feature = "test-support")))]
pub(crate) mod artifact;
pub(crate) mod azure;
pub(crate) mod azure_search;
pub(crate) mod bigquery;
pub(crate) mod bitbucket;
pub mod browser;
pub(crate) mod carrier;
pub(crate) mod confluence;
pub(crate) mod connector_client;
pub mod console_assistant;
#[cfg(feature = "toolkit-data-analysis")]
pub mod data_analysis;
#[cfg(feature = "toolkit-delta-lake")]
pub(crate) mod delta_lake;
#[cfg(feature = "toolkit-office")]
pub(crate) mod docx;
pub(crate) mod elastic;
pub(crate) mod figma;
pub(crate) mod gcp;
pub(crate) mod github;
pub(crate) mod gitlab;
pub(crate) mod gitlab_changes;
pub(crate) mod gitlab_org;
pub(crate) mod google_places;
pub(crate) mod https_base_url;
pub(crate) mod imagegen;
#[cfg(feature = "toolkit-office")]
pub(crate) mod office_common;
pub mod office_host;
pub mod provider;
// Public only to the worker's composition suites (`test-support`).
#[cfg(any(test, feature = "test-support"))]
pub mod index_tools;
#[cfg(not(any(test, feature = "test-support")))]
pub(crate) mod index_tools;
pub(crate) mod jira;
pub(crate) mod keycloak;
pub(crate) mod microsoft_delegated;
pub(crate) mod microsoft_drive;
// The Outlook family (#2258) uses its client; the Teams, ms_graph and Dataverse
// families (#2257 to #2260) are the callers of its rules and batch;
// `SharePoint` uses its token lookup and requirement.
#[allow(
    dead_code,
    reason = "the rules and the batch are used by the Microsoft families that land after it"
)]
pub(crate) mod microsoft_graph_common;
// Public only to the worker's composition suites (`test-support`).
pub(crate) mod kubernetes;
#[cfg(any(test, feature = "test-support"))]
pub mod memory;
#[cfg(not(any(test, feature = "test-support")))]
pub(crate) mod memory;
// Public only to the worker's composition suites (`test-support`).
pub(crate) mod integer_like;
pub(crate) mod onedrive;
#[cfg(any(test, feature = "test-support"))]
pub mod openapi;
#[cfg(not(any(test, feature = "test-support")))]
pub(crate) mod openapi;
pub(crate) mod outlook;
pub(crate) mod outlook_calendar;
pub(crate) mod postman;
#[cfg(feature = "toolkit-office")]
pub(crate) mod pptx;
pub(crate) mod python_repr;
pub(crate) mod qtest;
pub(crate) mod rally;
pub(crate) mod report_portal;
pub(crate) mod salesforce;
pub(crate) mod service_now;
pub(crate) mod sharepoint;
pub(crate) mod slack;
pub(crate) mod sonar;
#[cfg(feature = "toolkit-sql")]
pub(crate) mod sql;
pub(crate) mod teams;
pub(crate) mod testio;
pub(crate) mod testrail;
pub(crate) mod vcs_text;
pub(crate) mod web;
#[cfg(feature = "toolkit-office")]
pub(crate) mod xlsx;
pub(crate) mod xray_cloud;
pub(crate) mod yagmail;
pub(crate) mod zephyr;
pub(crate) mod zephyr_enterprise;
pub(crate) mod zephyr_essential;
pub(crate) mod zephyr_rest;
pub(crate) mod zephyr_scale;
pub(crate) mod zephyr_squad;

/// A configured setting the SDK honours and this runtime deliberately
/// refuses (#1207 review round 2). A family that refuses one names it, so the
/// refusal reaches the user as a sentence rather than as a toolkit that is
/// listed as enabled and silently does nothing (see
/// `materialize::RefusedToolkit`). The security policy itself is unchanged:
/// these stay refused until the owner decides otherwise.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum UnsupportedSetting {
    /// A plain `http://` base URL.
    PlainHttp,
    /// `verify_ssl: false`.
    VerifySslDisabled,
    /// A custom header that would replace the credential, carry platform
    /// identity or change request framing.
    ReservedHeader,
    /// A `SharePoint` credential with no OAuth discovery endpoint: the
    /// app-only (client secret) mode.
    SharePointAppOnly,
    /// A `memory` toolkit whose `namespace` is blank, too long or holds a
    /// control character.
    MemoryNamespace,
    /// A `memory` toolkit whose `memory_scope` is not `personal`, `project`
    /// or `both`.
    MemoryScope,
    /// A `memory` toolkit whose `selected_tools` is not a list of names.
    MemorySelection,
    /// A toolkit that stores its files in a bucket (`artifact`, `pptx`,
    /// `docx`, `xlsx`) saved without one, or with a name no bucket can have.
    BucketName,
    /// A governed run (#1120) and a toolkit no credential adapter governs.
    ToolkitNotGovernable,
    /// A `github` toolkit saved with no repository, or one that is not
    /// `owner/name` (#1978).
    GitHubRepository,
    /// A `github` toolkit with no usable credential configuration (#1978).
    GitHubCredential,
    /// A `github` credential whose base URL is not a usable `https://` URL
    /// (#1978).
    GitHubBaseUrl,
    /// A `github` credential whose token, username/password or GitHub App
    /// parts are incomplete (#1978).
    GitHubAuthentication,
    /// Any other unusable `github` toolkit setting — a non-text value, a
    /// branch name or selected tool the runtime cannot use (#1978).
    GitHubSettings,
    /// A toolkit saved with no usable credential: the credential is not
    /// selected, or the one it names has no URL or secret (#3578).
    CredentialMissing,
    /// The credential the toolkit uses was deleted, or is not shared with the
    /// person running the turn: Main left the toolkit out at admission
    /// (#4028).
    CredentialUnavailable,
    /// Any other unusable setting of a toolkit whose family has no more
    /// precise sentence for it (#3578). The toolkit is left out of the run
    /// and named, never the reason the whole turn fails.
    ToolkitSettings,
    /// A provider toolkit (#3992) the platform refused for the run's user:
    /// no access to the toolkit or its provider, or its type is not
    /// available to them.
    ProviderToolkitRefused,
    /// A provider toolkit (#3992) whose tools the platform could not list.
    ProviderToolkitUnavailable,
    /// A provider toolkit (#3992) on a run whose host lends no provider
    /// bridge (a worker with no platform channel, or a claim whose
    /// credential cannot travel). Nested agents and pipelines, and the
    /// desktop app's remote calls, reach the bridge since #4015.
    ProviderToolkitNotLent,
    /// A provider toolkit (#4015) on a governed run (ADR-0039 A1.6) with no
    /// tool on the governed allowlist: the run's token reaches only the
    /// provider bridge's index reads, so the toolkit is left out.
    ProviderToolkitNotGoverned,
    /// A Microsoft credential under a Default app that cannot be used, so the
    /// platform added no app to it.
    MicrosoftAppUnavailable,
    /// A read only toolkit whose selected tools all change something
    /// (`toolkits::toolkit_access`).
    AccessReadOnly,
    /// A type that must have the Access setting and has no rules for it in
    /// this build (`toolkits::toolkit_access`): never built without a limit.
    AccessRulesMissing,
}

impl UnsupportedSetting {
    /// A setting that is missing or malformed rather than deliberately
    /// unsupported: a caller that cannot report a left-out toolkit keeps
    /// the `InvalidConfiguration` code for it, so status handling still
    /// reads it as user-fixable configuration, not a missing capability.
    #[must_use]
    pub(crate) const fn is_invalid_configuration(self) -> bool {
        matches!(
            self,
            Self::GitHubRepository
                | Self::GitHubCredential
                | Self::GitHubBaseUrl
                | Self::GitHubAuthentication
                | Self::GitHubSettings
                | Self::CredentialMissing
                | Self::CredentialUnavailable
                | Self::ToolkitSettings
                | Self::MicrosoftAppUnavailable
                | Self::AccessReadOnly
        )
    }

    /// Whether this refusal leaves only its own toolkit out of a run that
    /// can leave one out (a pipeline, a nested agent), naming it, rather than
    /// refusing the whole build: an unusable configuration, or a provider
    /// toolkit (#3992) the platform refused or this run cannot reach.
    pub(crate) const fn leaves_only_its_toolkit_out(self) -> bool {
        self.is_invalid_configuration()
            || matches!(
                self,
                Self::AccessRulesMissing
                    | Self::ProviderToolkitRefused
                    | Self::ProviderToolkitUnavailable
                    | Self::ProviderToolkitNotLent
                    | Self::ProviderToolkitNotGoverned
            )
    }

    /// The reason, as the user and the model read it. Carries no
    /// configuration value.
    #[must_use]
    pub(crate) const fn reason(self) -> &'static str {
        match self {
            Self::PlainHttp => {
                "a plain http:// base URL is not supported by the Rust worker; configure an https:// URL"
            }
            Self::VerifySslDisabled => {
                "verify_ssl=false is not supported by the Rust worker; TLS certificates are always verified"
            }
            Self::ReservedHeader => {
                "a custom header that overrides the credential or request framing (Authorization, Cookie, Host, Content-Type, Accept or a platform header) is not supported by the Rust worker"
            }
            Self::MemoryNamespace => {
                "the memory toolkit's namespace must be a non-blank text of at most 256 bytes without control characters; edit the toolkit and save it again"
            }
            Self::MemoryScope => {
                "the memory toolkit's memory scope must be personal, project or both; edit the toolkit and save it again"
            }
            Self::MemorySelection => {
                "the memory toolkit's selected tools must be a list of tool names; edit the toolkit and save it again"
            }
            Self::BucketName => {
                "the toolkit has no usable bucket: set its bucket to a name of lowercase letters, digits and hyphens that starts with a letter, then save it again"
            }
            Self::GitHubRepository => {
                "the GitHub toolkit has no usable repository: set it to owner/name (for example EliteaAI/elitea-platform) or the repository URL, then save the toolkit again"
            }
            Self::GitHubCredential => {
                "the GitHub toolkit has no usable GitHub credential: select a GitHub configuration in the toolkit, then save it again"
            }
            Self::GitHubBaseUrl => {
                "the GitHub credential's base URL is not a valid https:// URL: use https://api.github.com or your GitHub Enterprise API URL, then save the configuration again"
            }
            Self::GitHubAuthentication => {
                "the GitHub credential is incomplete: provide an access token, a username with its password, or a GitHub App id with its private key, then save the configuration again"
            }
            Self::GitHubSettings => {
                "a GitHub toolkit setting is not usable: check the repository, the branch names and the selected tools in the toolkit, and the GitHub credential it uses, then save them again"
            }
            Self::CredentialMissing => {
                "the toolkit has no usable credential: select a credential in the toolkit, or complete the one it uses, then save it again"
            }
            Self::CredentialUnavailable => {
                "the credential this toolkit uses was deleted or is not shared with you: select an available credential in the toolkit, then save it again"
            }
            Self::ToolkitSettings => {
                "the toolkit's settings or its credential are not usable: check the credential it uses and its settings, then save the toolkit again"
            }
            Self::MicrosoftAppUnavailable => {
                "the Default app of the toolkit's Microsoft credential cannot be used: it was turned off or removed, or it allows none of the permissions of the credential; choose another Default app in the credential, or ask an administrator to check the app"
            }
            Self::AccessRulesMissing => {
                "this version of the platform does not say which tools of this toolkit type only read, so the toolkit was left out; tell an administrator"
            }
            Self::AccessReadOnly => {
                "the toolkit's Access is Read only and every tool it selects changes something, so no tool is left: set Access to Read and write, or select a tool that reads, then save the toolkit again"
            }
            Self::ProviderToolkitRefused => {
                "the platform refused this provider toolkit for this conversation's user: check that they can open the toolkit and use its provider's app in this project"
            }
            Self::ProviderToolkitNotLent => {
                "this worker has no connection to the platform's provider bridge for this run, so this provider toolkit's tools were left out; check that the worker's platform channel is configured"
            }
            Self::ProviderToolkitNotGoverned => {
                "this run is governed by the enterprise credential profile, which lets DeepWiki and Inventory toolkits only search and read an already generated wiki or graph; this toolkit has none of those tools, so it was left out (asking, research and reading the repository need a run without the governed profile)"
            }
            Self::ProviderToolkitUnavailable => {
                "the platform could not list this provider toolkit's tools; try again, and if it persists check that the provider is enabled in this deployment"
            }
            Self::ToolkitNotGovernable => {
                "this run is governed by the enterprise credential profile, and this toolkit has no governed credential adapter yet, so its tools were left out"
            }
            Self::SharePointAppOnly => {
                "a SharePoint credential without an OAuth discovery endpoint (app-only access with a client secret) is not supported by the Rust worker: its SharePoint tools act as the signed-in person with a delegated token, so set the credential's OAuth discovery endpoint. Microsoft retired app-only access to the OneNote Graph API (MC1011142), so the OneNote tools cannot run on an app-only credential at all"
            }
        }
    }
}

/// The Office families' tools as elitea-main's `rust_only_toolkit_tools.json`
/// carries them (ADR-0032 P3, P4): the `pptx` tools the SDK does not declare
/// under `types`, and the whole `docx`, `xlsx`, `web`, `host_intel` and `browser` types
/// (they have no SDK counterpart) under `new_types`. The Go catalogue merges both into its pinned
/// SDK snapshot; the test that compares this document with the file there
/// (`ELITEA_WRITE_RUST_ONLY_TOOLS=1` rewrites it) is what keeps the two equal.
#[cfg(all(test, feature = "toolkit-office"))]
fn rust_only_types() -> serde_json::Value {
    // The tools the SDK gained after the pinned snapshot (S10 #2265) sit with
    // the `pptx` authoring tools: both are tools of an SDK type that the pinned
    // SDK does not have.
    let mut types: serde_json::Map<String, serde_json::Value> =
        crate::toolkits::sdk_conformance::post_pin_tools()
            .into_iter()
            .map(|(sdk_type, tools)| (sdk_type, serde_json::Value::Object(tools)))
            .collect();
    types.insert(
        "pptx".to_owned(),
        serde_json::Value::Object(pptx::schema::rust_only_catalogue_tools()),
    );
    // The GitHub family's own CI feedback reads (#3871) sit beside the
    // SDK's post-pin `get_workflow_runs`.
    let github = types
        .entry("github".to_owned())
        .or_insert_with(|| serde_json::Value::Object(serde_json::Map::new()))
        .as_object_mut()
        .expect("the github tools are an object");
    for (name, schema) in github::tools::ci_feedback_schemas() {
        github.insert(
            name.to_owned(),
            office_common::catalogue_schema(name, schema),
        );
    }
    // The milestone tools (the read and the two writes) are this family's
    // own too.
    for (name, schema) in github::tools::milestone_schemas() {
        github.insert(
            name.to_owned(),
            office_common::catalogue_schema(name, schema),
        );
    }
    // The file tools of SharePoint are this platform's own (#5064).
    types.insert(
        "sharepoint".to_owned(),
        serde_json::Value::Object(
            sharepoint::tools::added_tool_schemas()
                .into_iter()
                .map(|(name, schema)| {
                    (
                        name.to_owned(),
                        office_common::catalogue_schema(name, schema),
                    )
                })
                .collect(),
        ),
    );
    // The list of repositories or projects (#4594) of each family with
    // targets is this family's own tool too, but for `ado_repos`, whose
    // `list_repositories` is the SDK's post-pin tool.
    for (sdk_type, name, schema) in [
        (
            "github",
            github::tools::REPOSITORY_LIST_TOOL,
            github::tools::list_repositories_schema(),
        ),
        (
            "bitbucket",
            "list_repositories",
            bitbucket::tools::list_repositories_schema(),
        ),
        (
            "qtest",
            "list_projects",
            qtest::tools::list_projects_schema(),
        ),
        (
            "ado_boards",
            "list_projects",
            ado_boards::tools::list_projects_schema(),
        ),
        (
            "ado_wiki",
            "list_projects",
            ado_wiki::tools::list_projects_schema(),
        ),
        (
            "ado_plans",
            "list_projects",
            ado_plans::tools::list_projects_schema(),
        ),
    ] {
        types
            .entry(sdk_type.to_owned())
            .or_insert_with(|| serde_json::Value::Object(serde_json::Map::new()))
            .as_object_mut()
            .expect("the tools of a type are an object")
            .insert(
                name.to_owned(),
                office_common::catalogue_schema(name, schema),
            );
    }
    serde_json::Value::Object(types)
}

/// The tools whose argument schema upstream changed after the pin: the SDK's
/// current schema replaces the pinned one in the Go catalogue.
///
/// `github/create_pull_request` is the family's own additive change (#3870):
/// the SDK's schema with the optional `draft` flag, so the toolkit editor's
/// test pane and pipeline mappings can pass it. `github/create_issue` and
/// `github/update_issue` gain `milestone` the same way.
#[cfg(all(test, feature = "toolkit-office"))]
fn rust_only_overrides() -> serde_json::Value {
    let mut overrides: serde_json::Map<String, serde_json::Value> =
        crate::toolkits::sdk_conformance::post_pin_overrides()
            .into_iter()
            .map(|(sdk_type, tools)| (sdk_type, serde_json::Value::Object(tools)))
            .collect();
    let github = overrides
        .entry("github".to_owned())
        .or_insert_with(|| serde_json::Value::Object(serde_json::Map::new()))
        .as_object_mut()
        .expect("the github overrides are an object");
    for (tool, property, schema) in [
        (
            "create_pull_request",
            "draft",
            serde_json::json!({
                "anyOf": [{"type": "boolean"}, {"type": "null"}],
                "default": false,
                "description": "Open the pull request as a draft. When the toolkit's always-draft setting is on, the pull request is a draft whatever this says.",
                "title": "Draft"
            }),
        ),
        (
            "create_issue",
            "milestone",
            serde_json::json!({
                "anyOf": [{"type": "integer"}, {"type": "null"}],
                "default": null,
                "description": "Number of the milestone to put the issue in (see list_milestones). Must be an existing milestone of the repository.",
                "title": "Milestone"
            }),
        ),
        (
            "update_issue",
            "milestone",
            serde_json::json!({
                "anyOf": [{"type": "integer"}, {"type": "null"}],
                "description": "Number of the milestone to put the issue in (see list_milestones). Pass 0 to remove the issue from its milestone; leave it out to keep it.",
                "title": "Milestone"
            }),
        ),
    ] {
        let mut sdk = crate::toolkits::sdk_conformance::sdk_tool_schema("github", tool)
            .unwrap_or_else(|| panic!("the SDK declares github/{tool}"));
        sdk.get_mut("properties")
            .and_then(serde_json::Value::as_object_mut)
            .unwrap_or_else(|| panic!("{tool} properties"))
            .insert(property.to_owned(), schema);
        github.insert(tool.to_owned(), serde_json::Value::Object(sdk));
    }
    // `ado_repos/list_pull_request_files` pages and filters the files (#4536):
    // the editor lists the schema that the model is given.
    let (tool, schema) = ado_repos::tools::pull_request_files_schema();
    overrides
        .entry("ado_repos".to_owned())
        .or_insert_with(|| serde_json::Value::Object(serde_json::Map::new()))
        .as_object_mut()
        .expect("the ado_repos overrides are an object")
        .insert(
            tool.to_owned(),
            office_common::catalogue_schema(tool, schema),
        );
    serde_json::Value::Object(overrides)
}

#[cfg(all(test, feature = "toolkit-office"))]
fn optional_project(label: &str) -> serde_json::Value {
    serde_json::json!({
        "anyOf": [{"type": "string"}, {"type": "null"}],
        "default": null,
        "description": format!("{label}. Optional: leave it empty and every call names its own project."),
        "title": "Project"
    })
}

/// The settings of the families whose default project or repository is
/// optional (#2282, #4584): the form stops asking for them.
#[cfg(all(test, feature = "toolkit-office"))]
fn optional_default_overrides() -> serde_json::Value {
    serde_json::json!({
        "bitbucket": {
            "properties": {
                "project": {
                    "anyOf": [{"type": "string"}, {"type": "null"}],
                    "default": null,
                    "description": "Project/Workspace. Optional: leave it empty and every call names its own project and repository.",
                    "title": "Project"
                },
                "repository": {
                    "anyOf": [{"type": "string"}, {"type": "null"}],
                    "default": null,
                    "description": "Repository. Optional: leave it empty and every call names its own project and repository.",
                    "title": "Repository"
                }
            },
            "required": ["bitbucket_configuration"]
        },
        // A toolkit may have no default project or repository (#2282,
        // #4584): the settings form stops asking for them, and every call
        // then names its own.
        "ado_boards": {
            "properties": {"project": optional_project("ADO project name")},
            "required": ["ado_configuration"]
        },
        "ado_plans": {
            "properties": {"project": optional_project("ADO project name")},
            "required": ["ado_configuration"]
        },
        "ado_repos": {
            "properties": {
                "project": optional_project("ADO project name"),
                "repository_id": {
                    "anyOf": [{"type": "string"}, {"type": "null"}],
                    "default": null,
                    "description": "ADO repository ID or name. Optional: leave it empty and every call names its own project and repository.",
                    "title": "Repository Id"
                }
            },
            "required": []
        },
        "ado_wiki": {
            "properties": {"project": optional_project("ADO project name")},
            "required": ["ado_configuration"]
        },
        "qtest": {
            "properties": {
                "qtest_project_id": {
                    "anyOf": [{"type": "integer"}, {"type": "null"}],
                    "default": null,
                    "description": "QTest project id. Optional: leave it empty and every call names its own project_id.",
                    "title": "Qtest Project Id"
                }
            },
            "required": ["qtest_configuration"]
        }
    })
}

/// The settings forms the pinned catalogue changes for the rust-only
/// catalogue:
///
/// - Bitbucket's `project` and `repository`, which upstream made optional
///   (S10-f, #2283). A call then names its own repository; the toolkit's own
///   `BitbucketToolkitConfig` accepts both left out.
/// - The default project (and repository) of the Azure DevOps families and the
///   default project of qTest, which are optional too (#2282, #4584): a call
///   then names its own.
/// - The optional `allowed_targets` list of every family that has targets
///   (ADR-0044 amendment 2, #4582): the repositories or projects a toolkit may
///   reach. An empty list is no restriction; `toolkits::target_scope` reads it.
/// - The Access setting of `SharePoint` (#5064).
#[cfg(all(test, feature = "toolkit-office"))]
fn rust_only_settings_overrides() -> serde_json::Value {
    let mut overrides = optional_default_overrides();
    let object = overrides
        .as_object_mut()
        .expect("the settings overrides are an object");
    for (family, item_type, description) in [
        (
            "ado_boards",
            "string",
            "Projects this toolkit may reach. Leave it empty to allow every project the credential reaches.",
        ),
        (
            "ado_plans",
            "string",
            "Projects this toolkit may reach. Leave it empty to allow every project the credential reaches.",
        ),
        (
            "ado_repos",
            "string",
            "Projects this toolkit may reach, as a project name, or project/repository for one repository. Leave it empty to allow every repository the credential reaches.",
        ),
        (
            "ado_wiki",
            "string",
            "Projects this toolkit may reach. Leave it empty to allow every project the credential reaches.",
        ),
        (
            "bitbucket",
            "string",
            "Repositories this toolkit may reach, as workspace/repository, or workspace/* for every repository of a workspace. Leave it empty to allow every repository the credential reaches.",
        ),
        (
            "github",
            "string",
            "Repositories this toolkit may reach, as owner/name, or owner/* for every repository of an owner. Leave it empty to allow every repository the credential reaches.",
        ),
        (
            "qtest",
            "integer",
            "Project ids this toolkit may reach. Leave it empty to allow every project the credential reaches.",
        ),
    ] {
        object
            .entry(family.to_owned())
            .or_insert_with(|| serde_json::json!({}))
            .as_object_mut()
            .expect("a settings override is an object")
            .insert(
                "added_properties".to_owned(),
                serde_json::json!({
                    "allowed_targets": {
                        "anyOf": [{"items": {"type": item_type}, "type": "array"}, {"type": "null"}],
                        "default": null,
                        "description": description,
                        "title": "Allowed Targets"
                    }
                }),
            );
    }
    // The Access setting of an SDK type (#5064); a type of this platform has
    // it in its own settings.
    object.insert(
        "sharepoint".to_owned(),
        serde_json::json!({
            "added_properties": {
                "access": crate::toolkits::toolkit_access::settings_property("sharepoint")
                    .expect("SharePoint has the Access setting"),
            }
        }),
    );
    overrides
}

#[cfg(all(test, feature = "toolkit-office"))]
pub(crate) fn rust_only_catalogue_document() -> serde_json::Value {
    serde_json::json!({
        "schema_version": "elitea.rust-only-toolkit-tools.v1",
        "types": rust_only_types(),
        "overrides": rust_only_overrides(),
        "settings_overrides": rust_only_settings_overrides(),
        "new_types": {
            "docx": docx::schema::type_entry(),
            "xlsx": xlsx::schema::type_entry(),
            "web": web::catalogue::web_type_entry(),
            "host_intel": web::catalogue::host_intel_type_entry(),
            "browser": browser::catalogue::browser_type_entry(),
            // The catalogue entry of an SDK type newer than the pinned
            // snapshot (the worked example of docs/contributing/adding-types.md),
            // built by `web::tavily_toolkit` (#2261).
            "tavily": web::tavily_catalogue::tavily_type_entry(),
            "teams": teams::catalogue::teams_type_entry(),
            // The Jira analysis toolkit (#2263), authored here: its upstream
            // wrapper is not public (see `analyse_jira::catalogue`).
            "analyse_jira": analyse_jira::catalogue::analyse_jira_type_entry(),
            // The mail of the signed-in Microsoft person (#2258), an SDK type
            // newer than the pinned snapshot.
            "outlook": outlook::catalogue::outlook_type_entry(),
            // The calendar of the same person (#5058), a type of this platform.
            "outlook_calendar": outlook_calendar::catalogue::outlook_calendar_type_entry(),
            // The files of the same person (#5065), a type of this platform.
            "onedrive": onedrive::catalogue::onedrive_type_entry(),
        },
    })
}
