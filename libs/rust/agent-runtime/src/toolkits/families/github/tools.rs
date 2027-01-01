use std::fmt;
use std::sync::Arc;

use adk_core::{AdkError, ErrorCategory, ErrorComponent, Tool, ToolContext};
use adk_tool::BasicToolset;
use async_trait::async_trait;
use chrono::{DateTime, NaiveDate, SecondsFormat, Utc};
use elitea_object_ids::ToolkitId;
use serde_json::{Map, Value, json};

use crate::toolkits::families::office_host::SharedOfficeToolHost;
use crate::toolkits::families::vcs_text::{
    self, MAX_BATCH_FILES, MAX_CONTEXT_LINES, MAX_OUTPUT_CHARS, MAX_PATTERN_BYTES,
    batch_skip_notice, guard_text_read, measure_result_chars, requested_label, slice_lines,
};
use crate::toolkits::invocation::{MaterializedToolsetError, admit_materialized_toolset};
use crate::toolkits::policy::ToolAdmissionPolicy;

use super::checks::{
    CHECK_RUN_STATUSES, DEFAULT_CHECK_PAGE_ITEMS, MAX_CHECK_PAGE, MAX_CHECK_PAGE_ITEMS,
    MILESTONE_STATES,
};
use super::client::{
    DEFAULT_WORKFLOW_RUNS, GitHubApi, GitHubCheckRunsQuery, GitHubClient, GitHubClientError,
    GitHubCodeSearchQuery, GitHubCommitQuery, GitHubFileScope, GitHubListingError, GitHubPage,
    GitHubWorkflowRunsQuery, MAX_WORKFLOW_RUNS, RESOURCE_EXHAUSTED_CODE, validate_repository,
};
use super::config::{GitHubToolkitConfig, GitHubToolkitConfigError};
use super::writes::{GitHubWriteTool, WriteKind};
use crate::toolkits::families::connector_client::IntoAdk;
use crate::toolkits::mcp_error::{McpErrorRedaction, family_visible_error_coded};

const GET_ME: &str = "get_me";
const LIST_BRANCHES: &str = "list_branches_in_repo";
const READ_FILE: &str = "read_file";
const READ_MULTIPLE_FILES: &str = "read_multiple_files";
const GREP_FILE: &str = "grep_file";
const LIST_MAIN_FILES: &str = "list_files_in_main_branch";
const LIST_ACTIVE_FILES: &str = "list_files_in_bot_branch";
const LIST_DIRECTORY_FILES: &str = "get_files_from_directory";
const LIST_ISSUES: &str = "get_issues";
const GET_ISSUE: &str = "get_issue";
const SEARCH_ISSUES: &str = "search_issues";
const LIST_PULL_REQUESTS: &str = "list_open_pull_requests";
const GET_PULL_REQUEST: &str = "get_pull_request";
const LIST_PULL_REQUEST_DIFFS: &str = "list_pull_request_diffs";
const LIST_COMMITS: &str = "get_commits";
const GET_COMMIT_CHANGES: &str = "get_commit_changes";
const COMPARE_COMMITS: &str = "get_commits_diff";
const SEARCH_CODE: &str = "search_code";
const GET_WORKFLOW_STATUS: &str = "get_workflow_status";
const LIST_PROJECT_ISSUES: &str = "list_project_issues";
const GET_WORKFLOW_LOGS: &str = "get_workflow_logs";
const GET_WORKFLOW_RUNS: &str = "get_workflow_runs";
const SEARCH_PROJECT_ISSUES: &str = "search_project_issues";
const GET_CHECK_RUNS_FOR_REF: &str = "get_check_runs_for_ref";
const GET_COMBINED_STATUS_FOR_REF: &str = "get_combined_status_for_ref";
const LIST_PULL_REQUEST_REVIEWS: &str = "list_pull_request_reviews";
const LIST_PULL_REQUEST_REVIEW_COMMENTS: &str = "list_pull_request_review_comments";
const LIST_MILESTONES: &str = "list_milestones";
const LIST_REPOSITORIES: &str = "list_repositories";
const MAX_DESCRIPTION_BYTES: usize = 1_000;
/// The furthest `comments_offset` a call may name (GitHub pages the thread).
const MAX_COMMENTS_OFFSET: usize = 100_000;
const WAIT_FOR_CI: &str = super::external_wait::WAIT_FOR_CI;

/// Safe failure returned while constructing the first GitHub tool subset.
pub(crate) struct GitHubToolsetError {
    code: GitHubToolsetErrorCode,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum GitHubToolsetErrorCode {
    InvalidConfiguration,
    UnsupportedSelection,
    Client,
    InvalidDefinition,
}

impl GitHubToolsetError {
    #[must_use]
    pub(crate) const fn code(&self) -> GitHubToolsetErrorCode {
        self.code
    }
}

impl fmt::Debug for GitHubToolsetError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("GitHubToolsetError")
            .field("code", &self.code)
            .finish_non_exhaustive()
    }
}

impl fmt::Display for GitHubToolsetError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str(match self.code {
            GitHubToolsetErrorCode::InvalidConfiguration => {
                "the GitHub toolkit configuration is invalid"
            }
            GitHubToolsetErrorCode::UnsupportedSelection => {
                "the selected GitHub tool profile is not supported"
            }
            GitHubToolsetErrorCode::Client => "the GitHub toolkit client could not be created",
            GitHubToolsetErrorCode::InvalidDefinition => {
                "the GitHub ADK tool definition is invalid"
            }
        })
    }
}

impl std::error::Error for GitHubToolsetError {}

impl From<GitHubToolkitConfigError> for GitHubToolsetError {
    fn from(_: GitHubToolkitConfigError) -> Self {
        Self {
            code: GitHubToolsetErrorCode::InvalidConfiguration,
        }
    }
}

impl From<GitHubClientError> for GitHubToolsetError {
    fn from(_: GitHubClientError) -> Self {
        Self {
            code: GitHubToolsetErrorCode::Client,
        }
    }
}

impl From<MaterializedToolsetError> for GitHubToolsetError {
    fn from(_: MaterializedToolsetError) -> Self {
        Self {
            code: GitHubToolsetErrorCode::InvalidDefinition,
        }
    }
}

/// The effectful half of the toolset: the client the write tools share (and
/// whose active branch the read tools follow) and the platform file store
/// they may copy from.
pub(in crate::toolkits) struct WriteBinding {
    pub(in crate::toolkits) client: Arc<GitHubClient>,
    pub(in crate::toolkits) office: Option<SharedOfficeToolHost>,
}

/// Build the GitHub toolset: the SDK's tools this runtime serves, 38 of 45,
/// and the four CI feedback reads that are this family's own (#3871). The
/// index tools are served by the index toolset; `generic_github_api_call`
/// (a `PyGithub` method dispatcher) is not ported (`SOURCE_PARITY.md`).
///
/// An empty selection means every tool served here, as for the other
/// repository families. A selection naming tools that are not served keeps
/// the ones that are, and logs the rest.
pub(crate) fn build_github_toolset(
    toolkit_name: &str,
    config: GitHubToolkitConfig,
    policy: &Arc<ToolAdmissionPolicy>,
    office: Option<SharedOfficeToolHost>,
    waits: Option<&WaitBinding>,
) -> Result<BasicToolset, GitHubToolsetError> {
    let (selected, omitted_count) = supported_selection(config.selected_tools(), waits.is_some())?;
    if omitted_count > 0 {
        tracing::warn!(
            event = "agent_toolkit_tools_skipped",
            reason_code = "unsupported_tool_selection",
            toolkit_type = "github",
            toolkit_name,
            selected_count = config.selected_tools().len(),
            materialized_count = selected.len(),
            omitted_count,
            "GitHub tools this runtime does not serve were omitted from the native toolset"
        );
    }
    let repository = config.repository().to_owned();
    let client = Arc::new(GitHubClient::new(config)?);
    let api: Arc<dyn GitHubApi> = client.clone();
    build_with_api(
        toolkit_name,
        &repository,
        &selected,
        policy,
        &api,
        Some(&WriteBinding { client, office }),
        waits,
    )
}

/// What a run lends the `wait_for_ci` tool (ADR-0045 Amendment 1): the
/// toolkit configuration whose credential polls and the run's wait
/// authority. Without it the tool is not offered at all.
pub(crate) struct WaitBinding {
    pub(crate) toolkit_id: ToolkitId,
    pub(crate) authority: super::external_wait::ExternalWaitAuthority,
}

/// The toolset of a governed run's GitHub toolkit (ADR-0045 Amendment 1,
/// A1.6): `wait_for_ci` and nothing else. It holds no client and no
/// credential; the tool only asks the platform to register the wait, and the
/// platform polls with a token the credential broker decides for each poll.
/// Every other tool of the family is absent, not offered and refused.
pub(crate) fn build_governed_wait_toolset(
    toolkit_name: &str,
    repository: &str,
    policy: &Arc<ToolAdmissionPolicy>,
    waits: &WaitBinding,
) -> Result<BasicToolset, GitHubToolsetError> {
    let tool = super::external_wait::WaitForCiTool::new(
        toolkit_name,
        repository,
        waits.toolkit_id,
        waits.authority.clone(),
    )
    .only_on_the_saved_repository(repository);
    admit_materialized_toolset(
        toolkit_name,
        "github",
        policy,
        vec![Arc::new(tool) as Arc<dyn Tool>],
    )
    .map_err(Into::into)
}

/// The tool names this family serves, reads first, then the effects, then
/// `wait_for_ci` when the run lends the wait authority.
fn served_names(waits: bool) -> Vec<String> {
    READ_NAMES
        .iter()
        .copied()
        .chain(WriteKind::ALL.iter().map(|kind| kind.name()))
        .chain(waits.then_some(WAIT_FOR_CI))
        .map(str::to_owned)
        .collect()
}

/// The names of every tool the family serves, from its own enumeration. The
/// tool category drift test (ADR-0080) holds each one declared in the
/// category contract or on its `asks_by_design` list.
#[cfg(test)]
pub(in crate::toolkits) fn served_tool_names() -> Vec<String> {
    served_names(true)
}

fn supported_selection(
    selected: &[Box<str>],
    waits: bool,
) -> Result<(Vec<String>, usize), GitHubToolsetError> {
    if selected.is_empty() {
        return Ok((served_names(waits), 0));
    }
    let supported = selected
        .iter()
        .filter(|name| is_supported(name) || (waits && name.as_ref() == WAIT_FOR_CI))
        .map(ToString::to_string)
        .collect::<Vec<_>>();
    if supported.is_empty() {
        return Err(GitHubToolsetError {
            code: GitHubToolsetErrorCode::UnsupportedSelection,
        });
    }
    let omitted_count = selected.len() - supported.len();
    Ok((supported, omitted_count))
}

const READ_NAMES: [&str; 29] = [
    GET_ME,
    LIST_BRANCHES,
    READ_FILE,
    READ_MULTIPLE_FILES,
    GREP_FILE,
    LIST_MAIN_FILES,
    LIST_ACTIVE_FILES,
    LIST_DIRECTORY_FILES,
    LIST_ISSUES,
    GET_ISSUE,
    SEARCH_ISSUES,
    LIST_PULL_REQUESTS,
    GET_PULL_REQUEST,
    LIST_PULL_REQUEST_DIFFS,
    LIST_COMMITS,
    GET_COMMIT_CHANGES,
    COMPARE_COMMITS,
    SEARCH_CODE,
    GET_WORKFLOW_STATUS,
    LIST_PROJECT_ISSUES,
    GET_WORKFLOW_LOGS,
    GET_WORKFLOW_RUNS,
    SEARCH_PROJECT_ISSUES,
    GET_CHECK_RUNS_FOR_REF,
    GET_COMBINED_STATUS_FOR_REF,
    LIST_PULL_REQUEST_REVIEWS,
    LIST_PULL_REQUEST_REVIEW_COMMENTS,
    LIST_MILESTONES,
    LIST_REPOSITORIES,
];

/// The CI feedback reads (#3871): this family's own tools, not the SDK's.
pub(in crate::toolkits) const CI_FEEDBACK_TOOLS: [&str; 4] = [
    GET_CHECK_RUNS_FOR_REF,
    GET_COMBINED_STATUS_FOR_REF,
    LIST_PULL_REQUEST_REVIEWS,
    LIST_PULL_REQUEST_REVIEW_COMMENTS,
];

fn is_supported(name: &str) -> bool {
    READ_NAMES.contains(&name) || WriteKind::from_name(name).is_some()
}

fn build_with_api(
    toolkit_name: &str,
    repository: &str,
    selected: &[String],
    policy: &Arc<ToolAdmissionPolicy>,
    client: &Arc<dyn GitHubApi>,
    writer: Option<&WriteBinding>,
    waits: Option<&WaitBinding>,
) -> Result<BasicToolset, GitHubToolsetError> {
    let mut tools: Vec<Arc<dyn Tool>> = Vec::with_capacity(selected.len());
    for name in selected {
        if name == WAIT_FOR_CI {
            let Some(waits) = waits else {
                return Err(GitHubToolsetError {
                    code: GitHubToolsetErrorCode::UnsupportedSelection,
                });
            };
            tools.push(Arc::new(super::external_wait::WaitForCiTool::new(
                toolkit_name,
                repository,
                waits.toolkit_id,
                waits.authority.clone(),
            )));
            continue;
        }
        if let Some(kind) = WriteKind::from_name(name) {
            let Some(writer) = writer else {
                return Err(GitHubToolsetError {
                    code: GitHubToolsetErrorCode::UnsupportedSelection,
                });
            };
            tools.push(Arc::new(GitHubWriteTool::new(
                kind,
                toolkit_name,
                repository,
                Arc::clone(&writer.client),
                writer.office.clone(),
            )));
            continue;
        }
        let kind = match name.as_str() {
            GET_ME => GitHubReadToolKind::GetMe,
            LIST_BRANCHES => GitHubReadToolKind::ListBranches,
            READ_FILE => GitHubReadToolKind::ReadFile,
            READ_MULTIPLE_FILES => GitHubReadToolKind::ReadMultipleFiles,
            GREP_FILE => GitHubReadToolKind::GrepFile,
            LIST_MAIN_FILES => GitHubReadToolKind::ListMainFiles,
            LIST_ACTIVE_FILES => GitHubReadToolKind::ListActiveFiles,
            LIST_DIRECTORY_FILES => GitHubReadToolKind::ListDirectoryFiles,
            LIST_ISSUES => GitHubReadToolKind::ListIssues,
            GET_ISSUE => GitHubReadToolKind::GetIssue,
            SEARCH_ISSUES => GitHubReadToolKind::SearchIssues,
            LIST_PULL_REQUESTS => GitHubReadToolKind::ListPullRequests,
            GET_PULL_REQUEST => GitHubReadToolKind::GetPullRequest,
            LIST_PULL_REQUEST_DIFFS => GitHubReadToolKind::ListPullRequestDiffs,
            LIST_COMMITS => GitHubReadToolKind::ListCommits,
            GET_COMMIT_CHANGES => GitHubReadToolKind::GetCommitChanges,
            COMPARE_COMMITS => GitHubReadToolKind::CompareCommits,
            SEARCH_CODE => GitHubReadToolKind::SearchCode,
            GET_WORKFLOW_STATUS => GitHubReadToolKind::GetWorkflowStatus,
            LIST_PROJECT_ISSUES => GitHubReadToolKind::ListProjectIssues,
            GET_WORKFLOW_LOGS => GitHubReadToolKind::GetWorkflowLogs,
            GET_WORKFLOW_RUNS => GitHubReadToolKind::GetWorkflowRuns,
            SEARCH_PROJECT_ISSUES => GitHubReadToolKind::SearchProjectIssues,
            GET_CHECK_RUNS_FOR_REF => GitHubReadToolKind::GetCheckRunsForRef,
            GET_COMBINED_STATUS_FOR_REF => GitHubReadToolKind::GetCombinedStatusForRef,
            LIST_PULL_REQUEST_REVIEWS => GitHubReadToolKind::ListPullRequestReviews,
            LIST_PULL_REQUEST_REVIEW_COMMENTS => GitHubReadToolKind::ListPullRequestReviewComments,
            LIST_MILESTONES => GitHubReadToolKind::ListMilestones,
            LIST_REPOSITORIES => GitHubReadToolKind::ListRepositories,
            _ => {
                return Err(GitHubToolsetError {
                    code: GitHubToolsetErrorCode::UnsupportedSelection,
                });
            }
        };
        tools.push(Arc::new(GitHubReadTool::new(
            kind,
            toolkit_name,
            repository,
            Arc::clone(client),
        )));
    }
    admit_materialized_toolset(toolkit_name, "github", policy, tools).map_err(Into::into)
}

#[derive(Clone, Copy)]
enum GitHubReadToolKind {
    GetMe,
    ListBranches,
    ReadFile,
    ReadMultipleFiles,
    GrepFile,
    ListMainFiles,
    ListActiveFiles,
    ListDirectoryFiles,
    ListIssues,
    GetIssue,
    SearchIssues,
    ListPullRequests,
    GetPullRequest,
    ListPullRequestDiffs,
    ListCommits,
    GetCommitChanges,
    CompareCommits,
    SearchCode,
    GetWorkflowStatus,
    ListProjectIssues,
    GetWorkflowLogs,
    GetWorkflowRuns,
    SearchProjectIssues,
    GetCheckRunsForRef,
    GetCombinedStatusForRef,
    ListPullRequestReviews,
    ListPullRequestReviewComments,
    ListMilestones,
    ListRepositories,
}

struct GitHubReadTool {
    kind: GitHubReadToolKind,
    client: Arc<dyn GitHubApi>,
    description: Box<str>,
}

impl GitHubReadTool {
    fn new(
        kind: GitHubReadToolKind,
        toolkit_name: &str,
        repository: &str,
        client: Arc<dyn GitHubApi>,
    ) -> Self {
        let action = match kind {
            GitHubReadToolKind::GetMe => {
                "Get details of the authenticated GitHub user and account context."
            }
            GitHubReadToolKind::ListBranches => {
                "List up to 100 branches in the configured GitHub repository."
            }
            GitHubReadToolKind::ReadFile => "Read a UTF-8 file or a bounded inclusive line range.",
            GitHubReadToolKind::ReadMultipleFiles => {
                "Read up to 32 UTF-8 files with one cumulative output budget."
            }
            GitHubReadToolKind::GrepFile => {
                "Search one UTF-8 file with a bounded literal or regular expression."
            }
            GitHubReadToolKind::ListMainFiles => {
                "List the file paths in the configured base branch. A list over the limits is cut and says so."
            }
            GitHubReadToolKind::ListActiveFiles => {
                "List the file paths in the configured active branch. A list over the limits is cut and says so."
            }
            GitHubReadToolKind::ListDirectoryFiles => {
                "Recursively list the file paths below one active-branch directory. A list over the limits is cut and says so."
            }
            GitHubReadToolKind::ListIssues => {
                "List up to 100 open issues and pull requests in the configured repository."
            }
            GitHubReadToolKind::GetIssue => {
                "Get one issue or pull request with bounded metadata and a window of its comments (comments_offset reads the next ones)."
            }
            GitHubReadToolKind::SearchIssues => {
                "Search issues and pull requests with bounded GitHub query syntax."
            }
            GitHubReadToolKind::ListPullRequests => {
                "List up to 100 open pull requests in the configured repository."
            }
            GitHubReadToolKind::GetPullRequest => {
                "Inspect one pull request with bounded comments and commit summaries."
            }
            GitHubReadToolKind::ListPullRequestDiffs => {
                "List bounded changed-file metadata and GitHub patch fragments for one pull request."
            }
            GitHubReadToolKind::ListCommits => {
                "List up to 100 commits using bounded repository, ref, path, date and author filters."
            }
            GitHubReadToolKind::GetCommitChanges => {
                "Inspect one commit and its bounded, complete changed-file projection."
            }
            GitHubReadToolKind::CompareCommits => {
                "Compare two refs with bounded commit and changed-file summaries."
            }
            GitHubReadToolKind::SearchCode => {
                "Search GitHub code with native qualifiers through one bounded provider page without per-result content fetches."
            }
            GitHubReadToolKind::GetWorkflowStatus => {
                "Inspect one GitHub Actions run and its first bounded page of job status details."
            }
            GitHubReadToolKind::ListProjectIssues => {
                "List one bounded GitHub Project V2 snapshot with fields and items."
            }
            GitHubReadToolKind::GetWorkflowLogs => {
                "Inspect one GitHub Actions run: its jobs and steps with status, conclusion and each job's logs_url. The log text itself is not downloaded."
            }
            GitHubReadToolKind::GetWorkflowRuns => {
                "List recent GitHub Actions workflow runs, newest first, optionally of one workflow (ID or file name) and filtered by branch, status or conclusion, and event. Use it to find the run_id for get_workflow_status and get_workflow_logs. limit is 1-100 (default 10)."
            }
            GitHubReadToolKind::SearchProjectIssues => {
                "Search one GitHub Project V2 with GitHub's item filter (for example status:Todo or label:bug) and return up to 100 matching items with fields and bodies."
            }
            GitHubReadToolKind::GetCheckRunsForRef => {
                "List the check runs (GitHub Actions jobs and other CI checks) of a branch, tag or commit SHA: name, status, conclusion, the check's summary and its URL. Filter by check_name or status; one page of up to 100 (next_page says when there are more; if entries were left out for size, resume gives the max_count and page to continue from). Read-only."
            }
            GitHubReadToolKind::GetCombinedStatusForRef => {
                "Get the combined commit status of a branch, tag or commit SHA (success, failure, pending or error) and the latest status of each context, as reported by CI systems through the commit status API. One page of up to 100 contexts (next_page says when there are more; if entries were left out for size, resume gives the max_count and page to continue from). Read-only."
            }
            GitHubReadToolKind::ListPullRequestReviews => {
                "List the reviews of a pull request: reviewer, state (APPROVED, CHANGES_REQUESTED, COMMENTED, DISMISSED, PENDING), body and commit. One page of up to 100 (next_page says when there may be more; if entries were left out for size, resume gives the max_count and page to continue from). Read-only."
            }
            GitHubReadToolKind::ListMilestones => {
                "List the milestones of a repository, by due date: number, title, state, due date, open and closed issue counts and URL. state is open (default), closed or all; one page of up to 100 (next_page says when there may be more; if entries were left out for size, resume gives the max_count and page to continue from). The number is what create_issue and update_issue take as milestone. Read-only."
            }
            GitHubReadToolKind::ListRepositories => {
                "List the repositories the credential reaches: owner/name (the `target` to pass as repo_name), default branch, and whether it is private or archived. A GitHub App lists the repositories of its installation. At most 1000 are read; a toolkit with an allowed list shows only the repositories on it. Read-only."
            }
            GitHubReadToolKind::ListPullRequestReviewComments => {
                "List the inline review comments on a pull request's diff: file path, line, the commented diff hunk, body, reviewer and the comment it replies to. One page of up to 100 (next_page says when there may be more; if entries were left out for size, resume gives the max_count and page to continue from). Read-only."
            }
        };
        let description = bounded_description(&format!(
            "Toolkit: {toolkit_name}\nRepository: {repository}\n{action}"
        ));
        Self {
            kind,
            client,
            description,
        }
    }
}

#[async_trait]
impl Tool for GitHubReadTool {
    fn name(&self) -> &str {
        match self.kind {
            GitHubReadToolKind::GetMe => GET_ME,
            GitHubReadToolKind::ListBranches => LIST_BRANCHES,
            GitHubReadToolKind::ReadFile => READ_FILE,
            GitHubReadToolKind::ReadMultipleFiles => READ_MULTIPLE_FILES,
            GitHubReadToolKind::GrepFile => GREP_FILE,
            GitHubReadToolKind::ListMainFiles => LIST_MAIN_FILES,
            GitHubReadToolKind::ListActiveFiles => LIST_ACTIVE_FILES,
            GitHubReadToolKind::ListDirectoryFiles => LIST_DIRECTORY_FILES,
            GitHubReadToolKind::ListIssues => LIST_ISSUES,
            GitHubReadToolKind::GetIssue => GET_ISSUE,
            GitHubReadToolKind::SearchIssues => SEARCH_ISSUES,
            GitHubReadToolKind::ListPullRequests => LIST_PULL_REQUESTS,
            GitHubReadToolKind::GetPullRequest => GET_PULL_REQUEST,
            GitHubReadToolKind::ListPullRequestDiffs => LIST_PULL_REQUEST_DIFFS,
            GitHubReadToolKind::ListCommits => LIST_COMMITS,
            GitHubReadToolKind::GetCommitChanges => GET_COMMIT_CHANGES,
            GitHubReadToolKind::CompareCommits => COMPARE_COMMITS,
            GitHubReadToolKind::SearchCode => SEARCH_CODE,
            GitHubReadToolKind::GetWorkflowStatus => GET_WORKFLOW_STATUS,
            GitHubReadToolKind::ListProjectIssues => LIST_PROJECT_ISSUES,
            GitHubReadToolKind::GetWorkflowLogs => GET_WORKFLOW_LOGS,
            GitHubReadToolKind::GetWorkflowRuns => GET_WORKFLOW_RUNS,
            GitHubReadToolKind::SearchProjectIssues => SEARCH_PROJECT_ISSUES,
            GitHubReadToolKind::GetCheckRunsForRef => GET_CHECK_RUNS_FOR_REF,
            GitHubReadToolKind::GetCombinedStatusForRef => GET_COMBINED_STATUS_FOR_REF,
            GitHubReadToolKind::ListPullRequestReviews => LIST_PULL_REQUEST_REVIEWS,
            GitHubReadToolKind::ListPullRequestReviewComments => LIST_PULL_REQUEST_REVIEW_COMMENTS,
            GitHubReadToolKind::ListMilestones => LIST_MILESTONES,
            GitHubReadToolKind::ListRepositories => LIST_REPOSITORIES,
        }
    }

    fn description(&self) -> &str {
        &self.description
    }

    fn is_read_only(&self) -> bool {
        true
    }

    fn is_concurrency_safe(&self) -> bool {
        true
    }

    fn parameters_schema(&self) -> Option<Value> {
        Some(match self.kind {
            GitHubReadToolKind::GetMe => get_me_schema(),
            GitHubReadToolKind::ListIssues => repository_only_schema(),
            GitHubReadToolKind::ListBranches => list_branches_schema(),
            GitHubReadToolKind::ReadFile => read_file_schema(),
            GitHubReadToolKind::ReadMultipleFiles => read_multiple_files_schema(),
            GitHubReadToolKind::GrepFile => grep_file_schema(),
            GitHubReadToolKind::ListMainFiles | GitHubReadToolKind::ListActiveFiles => {
                repository_only_schema()
            }
            GitHubReadToolKind::ListDirectoryFiles => list_directory_files_schema(),
            GitHubReadToolKind::GetIssue => get_issue_schema(),
            GitHubReadToolKind::SearchIssues => search_issues_schema(),
            GitHubReadToolKind::ListPullRequests => list_pull_requests_schema(),
            GitHubReadToolKind::GetPullRequest | GitHubReadToolKind::ListPullRequestDiffs => {
                get_pull_request_schema()
            }
            GitHubReadToolKind::ListCommits => list_commits_schema(),
            GitHubReadToolKind::GetCommitChanges => get_commit_changes_schema(),
            GitHubReadToolKind::CompareCommits => compare_commits_schema(),
            GitHubReadToolKind::SearchCode => search_code_schema(),
            GitHubReadToolKind::GetWorkflowStatus | GitHubReadToolKind::GetWorkflowLogs => {
                get_workflow_status_schema()
            }
            GitHubReadToolKind::GetWorkflowRuns => get_workflow_runs_schema(),
            GitHubReadToolKind::ListProjectIssues => list_project_issues_schema(),
            GitHubReadToolKind::SearchProjectIssues => search_project_issues_schema(),
            GitHubReadToolKind::GetCheckRunsForRef => check_runs_schema(),
            GitHubReadToolKind::GetCombinedStatusForRef => combined_status_schema(),
            GitHubReadToolKind::ListPullRequestReviews
            | GitHubReadToolKind::ListPullRequestReviewComments => pull_request_page_schema(),
            GitHubReadToolKind::ListMilestones => list_milestones_schema(),
            GitHubReadToolKind::ListRepositories => list_repositories_schema(),
        })
    }

    async fn execute(
        &self,
        _context: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_core::Result<Value> {
        let arguments = arguments.as_object().ok_or_else(invalid_arguments)?;
        match self.kind {
            GitHubReadToolKind::GetMe => {
                if !arguments.is_empty() {
                    return Err(invalid_arguments());
                }
                self.client
                    .get_authenticated_user()
                    .await
                    .map_err(GitHubClientError::into_adk)
            }
            GitHubReadToolKind::ListBranches => {
                reject_unknown_keys(arguments, &["max_count", "repo_name"])?;
                let repository = optional_text(arguments, "repo_name", 512)?;
                let max_count = match arguments.get("max_count") {
                    None => 100,
                    Some(value) => value
                        .as_u64()
                        .and_then(|value| usize::try_from(value).ok())
                        .filter(|value| (1..=100).contains(value))
                        .ok_or_else(invalid_arguments)?,
                };
                self.client
                    .list_branches(max_count, repository)
                    .await
                    .map_err(GitHubClientError::into_adk)
            }
            GitHubReadToolKind::ReadFile => self.execute_read_file(arguments).await,
            GitHubReadToolKind::ReadMultipleFiles => {
                self.execute_read_multiple_files(arguments).await
            }
            GitHubReadToolKind::GrepFile => self.execute_grep_file(arguments).await,
            GitHubReadToolKind::ListMainFiles => {
                self.execute_list_files(arguments, GitHubFileScope::BaseBranch, None)
                    .await
            }
            GitHubReadToolKind::ListActiveFiles => {
                self.execute_list_files(arguments, GitHubFileScope::ActiveBranch, None)
                    .await
            }
            GitHubReadToolKind::ListDirectoryFiles => {
                reject_unknown_keys(arguments, &["directory_path", "repo_name"])?;
                let directory = required_directory(arguments, "directory_path")?;
                self.execute_list_files(arguments, GitHubFileScope::ActiveBranch, Some(directory))
                    .await
            }
            GitHubReadToolKind::ListIssues => {
                reject_unknown_keys(arguments, &["repo_name"])?;
                let repository = optional_text(arguments, "repo_name", 512)?;
                self.client
                    .list_open_issues(repository)
                    .await
                    .map_err(GitHubClientError::into_adk)
            }
            GitHubReadToolKind::GetIssue => self.execute_get_issue(arguments).await,
            GitHubReadToolKind::SearchIssues => self.execute_search_issues(arguments).await,
            GitHubReadToolKind::ListPullRequests => {
                self.execute_list_pull_requests(arguments).await
            }
            GitHubReadToolKind::GetPullRequest => self.execute_get_pull_request(arguments).await,
            GitHubReadToolKind::ListPullRequestDiffs => {
                self.execute_list_pull_request_diffs(arguments).await
            }
            GitHubReadToolKind::ListCommits => self.execute_list_commits(arguments).await,
            GitHubReadToolKind::GetCommitChanges => {
                self.execute_get_commit_changes(arguments).await
            }
            GitHubReadToolKind::CompareCommits => self.execute_compare_commits(arguments).await,
            GitHubReadToolKind::SearchCode => self.execute_search_code(arguments).await,
            GitHubReadToolKind::GetWorkflowStatus => {
                self.execute_get_workflow_status(arguments).await
            }
            GitHubReadToolKind::ListProjectIssues => {
                self.execute_list_project_issues(arguments).await
            }
            GitHubReadToolKind::GetWorkflowLogs => self.execute_get_workflow_logs(arguments).await,
            GitHubReadToolKind::GetWorkflowRuns => self.execute_get_workflow_runs(arguments).await,
            GitHubReadToolKind::SearchProjectIssues => {
                self.execute_search_project_issues(arguments).await
            }
            GitHubReadToolKind::GetCheckRunsForRef => self.execute_check_runs(arguments).await,
            GitHubReadToolKind::GetCombinedStatusForRef => {
                self.execute_combined_status(arguments).await
            }
            GitHubReadToolKind::ListPullRequestReviews
            | GitHubReadToolKind::ListPullRequestReviewComments => {
                self.execute_pull_request_page(arguments).await
            }
            GitHubReadToolKind::ListMilestones => self.execute_list_milestones(arguments).await,
            GitHubReadToolKind::ListRepositories => {
                reject_unknown_keys(arguments, &[])?;
                self.client
                    .list_repositories()
                    .await
                    .map_err(GitHubClientError::into_adk)
            }
        }
    }
}

fn get_me_schema() -> Value {
    json!({
        "type": "object",
        "properties": {},
        "additionalProperties": false
    })
}

fn repository_only_schema() -> Value {
    json!({
        "type": "object",
        "properties": {
            "repo_name": {
                "type": ["string", "null"],
                "minLength": 3,
                "maxLength": 512,
                "description": "Optional repository in owner/name form."
            }
        },
        "additionalProperties": false
    })
}

fn list_branches_schema() -> Value {
    json!({
        "type": "object",
        "properties": {
            "max_count": {
                "type": "integer",
                "minimum": 1,
                "maximum": 100,
                "default": 100,
                "description": "Maximum number of branches to return."
            },
            "repo_name": {
                "type": ["string", "null"],
                "minLength": 3,
                "maxLength": 512,
                "description": "Optional repository in owner/name form."
            }
        },
        "additionalProperties": false
    })
}

fn read_file_schema() -> Value {
    json!({
        "type": "object",
        "properties": {
            "file_path": {
                "type": "string",
                "minLength": 1,
                "maxLength": 4096,
                "description": "Path to the file to read."
            },
            "branch": {
                "type": ["string", "null"],
                "minLength": 1,
                "maxLength": 1024,
                "description": "Branch name. Defaults to the configured active branch."
            },
            "repo_name": {
                "type": ["string", "null"],
                "minLength": 3,
                "maxLength": 512,
                "description": "Optional repository in owner/name form."
            },
            "start_line": {
                "type": ["integer", "null"],
                "minimum": 1,
                "description": "First line to read, 1-indexed and inclusive."
            },
            "end_line": {
                "type": ["integer", "null"],
                "minimum": 1,
                "description": "Last line to read, 1-indexed and inclusive."
            }
        },
        "required": ["file_path"],
        "additionalProperties": false
    })
}

fn read_multiple_files_schema() -> Value {
    json!({
        "type": "object",
        "properties": {
            "file_paths": {
                "type": "array",
                "minItems": 1,
                "maxItems": MAX_BATCH_FILES,
                "items": {"type": "string", "minLength": 1, "maxLength": 4096},
                "description": "File paths to read in order."
            },
            "branch": {
                "type": ["string", "null"],
                "minLength": 1,
                "maxLength": 1024,
                "description": "Branch name. Defaults to the configured active branch."
            },
            "offset": {
                "type": ["integer", "null"],
                "minimum": 1,
                "description": "First line to read from every file, 1-indexed."
            },
            "limit": {
                "type": ["integer", "null"],
                "minimum": 1,
                "description": "Maximum number of lines to read from every file."
            },
            "repo_name": {
                "type": ["string", "null"],
                "minLength": 3,
                "maxLength": 512,
                "description": "Optional repository in owner/name form."
            }
        },
        "required": ["file_paths"],
        "additionalProperties": false
    })
}

fn grep_file_schema() -> Value {
    json!({
        "type": "object",
        "properties": {
            "file_path": {
                "type": "string",
                "minLength": 1,
                "maxLength": 4096,
                "description": "Path to the file whose contents are searched."
            },
            "pattern": {
                "type": "string",
                "minLength": 1,
                "maxLength": MAX_PATTERN_BYTES,
                "description": "Literal text or regular expression to find."
            },
            "branch": {
                "type": ["string", "null"],
                "minLength": 1,
                "maxLength": 1024,
                "description": "Branch name. Defaults to the configured active branch."
            },
            "is_regex": {
                "type": "boolean",
                "default": true,
                "description": "Treat pattern as a regular expression."
            },
            "context_lines": {
                "type": "integer",
                "minimum": 0,
                "maximum": MAX_CONTEXT_LINES,
                "default": 2,
                "description": "Lines of context before and after each match."
            },
            "repo_name": {
                "type": ["string", "null"],
                "minLength": 3,
                "maxLength": 512,
                "description": "Optional repository in owner/name form."
            }
        },
        "required": ["file_path", "pattern"],
        "additionalProperties": false
    })
}

fn list_directory_files_schema() -> Value {
    json!({
        "type": "object",
        "properties": {
            "directory_path": {
                "type": "string",
                "maxLength": 4096,
                "description": "Directory path to list recursively, for example src/my_dir."
            },
            "repo_name": optional_string_schema(512, "Optional repository in owner/name form. A repository other than the configured one is listed at its default branch.")
        },
        "required": ["directory_path"],
        "additionalProperties": false
    })
}

fn get_issue_schema() -> Value {
    json!({
        "type": "object",
        "properties": {
            "issue_number": {
                "type": "integer",
                "minimum": 1,
                "description": "Issue or pull-request number."
            },
            "comments_offset": {
                "type": ["integer", "null"],
                "minimum": 0,
                "maximum": MAX_COMMENTS_OFFSET,
                "default": 0,
                "description": "How many comments to skip before the returned window. Use the value named in a previous response's comments_note to read the rest of a long thread."
            },
            "repo_name": {
                "type": ["string", "null"],
                "minLength": 3,
                "maxLength": 512,
                "description": "Optional repository in owner/name form."
            }
        },
        "required": ["issue_number"],
        "additionalProperties": false
    })
}

fn search_issues_schema() -> Value {
    json!({
        "type": "object",
        "properties": {
            "search_query": {
                "type": "string",
                "minLength": 1,
                "maxLength": 4096,
                "description": "GitHub issue-search query, for example is:open label:bug."
            },
            "repo_name": {
                "type": ["string", "null"],
                "minLength": 3,
                "maxLength": 512,
                "description": "Optional repository in owner/name form."
            },
            "max_count": {
                "type": ["integer", "null"],
                "minimum": 1,
                "maximum": 100,
                "default": 30,
                "description": "Maximum number of matches to return."
            }
        },
        "required": ["search_query"],
        "additionalProperties": false
    })
}

fn list_pull_requests_schema() -> Value {
    json!({
        "type": "object",
        "properties": {
            "max_count": {
                "type": "integer",
                "minimum": 1,
                "maximum": 100,
                "default": 100,
                "description": "Maximum number of open pull requests to return."
            },
            "repo_name": {
                "type": ["string", "null"],
                "minLength": 3,
                "maxLength": 512,
                "description": "Optional repository in owner/name form."
            }
        },
        "additionalProperties": false
    })
}

fn get_pull_request_schema() -> Value {
    json!({
        "type": "object",
        "properties": {
            "pr_number": {
                "type": "integer",
                "minimum": 1,
                "description": "Pull-request number."
            },
            "repo_name": {
                "type": ["string", "null"],
                "minLength": 3,
                "maxLength": 512,
                "description": "Optional repository in owner/name form."
            }
        },
        "required": ["pr_number"],
        "additionalProperties": false
    })
}

fn list_commits_schema() -> Value {
    json!({
        "type": "object",
        "properties": {
            "repo_name": optional_string_schema(512, "Optional repository in owner/name form."),
            "sha": optional_string_schema(1024, "Commit SHA, branch, or tag to list from."),
            "path": optional_string_schema(4096, "File or directory path filter."),
            "since": optional_string_schema(64, "Inclusive lower ISO-8601 date or timestamp."),
            "until": optional_string_schema(64, "Inclusive upper ISO-8601 date or timestamp."),
            "author": optional_string_schema(1024, "GitHub username or email author filter."),
            "max_count": {
                "type": ["integer", "null"],
                "minimum": 1,
                "maximum": 100,
                "default": 30,
                "description": "Maximum number of commits to return."
            }
        },
        "additionalProperties": false
    })
}

fn get_commit_changes_schema() -> Value {
    json!({
        "type": "object",
        "properties": {
            "sha": {
                "type": "string",
                "minLength": 1,
                "maxLength": 1024,
                "description": "Commit SHA, branch, or tag to inspect."
            },
            "repo_name": optional_string_schema(512, "Optional repository in owner/name form.")
        },
        "required": ["sha"],
        "additionalProperties": false
    })
}

fn compare_commits_schema() -> Value {
    json!({
        "type": "object",
        "properties": {
            "base_sha": {
                "type": "string",
                "minLength": 1,
                "maxLength": 1024,
                "description": "Base commit SHA, branch, or tag."
            },
            "head_sha": {
                "type": "string",
                "minLength": 1,
                "maxLength": 1024,
                "description": "Head commit SHA, branch, or tag."
            },
            "repo_name": optional_string_schema(512, "Optional repository in owner/name form.")
        },
        "required": ["base_sha", "head_sha"],
        "additionalProperties": false
    })
}

fn search_code_schema() -> Value {
    json!({
        "type": "object",
        "properties": {
            "query": {
                "type": "string",
                "minLength": 1,
                "maxLength": 4096,
                "description": "GitHub code-search query using qualifiers such as `language:rust`, `path:src`, `filename:Cargo.toml`, `extension:rs`, or an explicit `repo:owner/name`, `org:name`, or `user:name` scope. The configured repository scope is added only when no explicit scope is present."
            },
            "sort": {
                "type": ["string", "null"],
                "enum": ["indexed", null],
                "default": null,
                "description": "Optional GitHub code-search sort field."
            },
            "order": {
                "type": ["string", "null"],
                "enum": ["asc", "desc", null],
                "default": null,
                "description": "Optional result order. Omit it for GitHub's default descending order."
            },
            "per_page": {
                "type": ["integer", "null"],
                "minimum": 1,
                "maximum": 100,
                "default": 30,
                "description": "Results requested from one provider page. Together with page, the requested window must end at or before GitHub's first 1,000 accessible results: (page - 1) * per_page + per_page <= 1000."
            },
            "page": {
                "type": ["integer", "null"],
                "minimum": 1,
                "maximum": 1000,
                "default": 1,
                "description": "One-indexed provider page. Together with per_page, the requested window must end at or before GitHub's first 1,000 accessible results: (page - 1) * per_page + per_page <= 1000."
            }
        },
        "required": ["query"],
        "additionalProperties": false
    })
}

fn get_workflow_status_schema() -> Value {
    json!({
        "type": "object",
        "properties": {
            "run_id": {
                "type": "string",
                "minLength": 1,
                "maxLength": 19,
                "pattern": "^[0-9]+$",
                "description": "Decimal GitHub Actions workflow-run ID."
            },
            "repo_name": optional_string_schema(512, "Optional repository in owner/name form.")
        },
        "required": ["run_id"],
        "additionalProperties": false
    })
}

fn get_workflow_runs_schema() -> Value {
    json!({
        "type": "object",
        "properties": {
            "workflow_id": optional_string_schema(256, "Optional workflow ID or file name (e.g., 'build.yml', '1234567') to list runs of. If None, lists runs of all workflows in the repository."),
            "branch": optional_string_schema(256, "Only return runs for this branch."),
            "status": optional_string_schema(64, "Only return runs with this status or conclusion (e.g., 'queued', 'in_progress', 'completed', 'success', 'failure', 'cancelled')."),
            "event": optional_string_schema(64, "Only return runs triggered by this event (e.g., 'push', 'pull_request', 'workflow_dispatch', 'schedule')."),
            "limit": {
                "type": "integer",
                "minimum": 1,
                "maximum": MAX_WORKFLOW_RUNS,
                "default": DEFAULT_WORKFLOW_RUNS,
                "description": "Maximum number of runs to return (1-100). Most recent first."
            },
            "repo_name": optional_string_schema(512, "Name of the repository (e.g., 'owner/repo'). If None, uses the default repository.")
        },
        "required": [],
        "additionalProperties": false
    })
}

fn search_project_issues_schema() -> Value {
    json!({
        "type": "object",
        "properties": {
            "board_repo": {
                "type": "string",
                "minLength": 3,
                "maxLength": 512,
                "description": "The organization and repository for the board (project). Example: 'org-name/repo-name'"
            },
            "project_number": {
                "type": "integer",
                "minimum": 1,
                "maximum": i32::MAX,
                "description": "The project number as shown in the project URL"
            },
            "search_query": {
                "type": "string",
                "minLength": 1,
                "maxLength": 4_096,
                "description": "Search query for filtering issues. Examples: 'status:In Progress', 'release:v1.0'"
            },
            "items_count": {
                "type": ["integer", "null"],
                "minimum": 1,
                "maximum": 100,
                "default": 100,
                "description": "Maximum number of items to retrieve"
            }
        },
        "required": ["board_repo", "project_number", "search_query"],
        "additionalProperties": false
    })
}

fn list_project_issues_schema() -> Value {
    json!({
        "type": "object",
        "properties": {
            "board_repo": {
                "type": "string",
                "minLength": 3,
                "maxLength": 512,
                "description": "Organization and repository that owns the project, in owner/name form."
            },
            "project_number": {
                "type": "integer",
                "minimum": 1,
                "maximum": i32::MAX,
                "description": "Project V2 number shown in the GitHub project URL."
            },
            "items_count": {
                "type": ["integer", "null"],
                "minimum": 1,
                "maximum": 100,
                "default": 100,
                "description": "Maximum project items returned by one bounded GraphQL request."
            }
        },
        "required": ["board_repo", "project_number"],
        "additionalProperties": false
    })
}

/// The argument schemas of the CI feedback reads (#3871), by tool name: what
/// the model is given, and what the toolkit editor lists.
pub(in crate::toolkits) fn ci_feedback_schemas() -> Vec<(&'static str, Value)> {
    vec![
        (GET_CHECK_RUNS_FOR_REF, check_runs_schema()),
        (GET_COMBINED_STATUS_FOR_REF, combined_status_schema()),
        (LIST_PULL_REQUEST_REVIEWS, pull_request_page_schema()),
        (
            LIST_PULL_REQUEST_REVIEW_COMMENTS,
            pull_request_page_schema(),
        ),
        // The wait for the checks of a pull request or ref (ADR-0045
        // Amendment 1). Only a run that lends the wait authority is offered
        // it, but the catalogue lists it for the toolkit editor.
        (WAIT_FOR_CI, super::external_wait::schema()),
    ]
}

/// The tools of the milestone support: the read and the two writes. Like
/// the CI feedback reads they are this family's own, not the SDK's.
#[cfg(test)]
pub(in crate::toolkits) const MILESTONE_TOOLS: [&str; 3] = [
    LIST_MILESTONES,
    WriteKind::CreateMilestone.name(),
    WriteKind::UpdateMilestone.name(),
];

/// The argument schemas of the milestone tools, by tool name: what the model
/// is given, and what the toolkit editor lists.
pub(in crate::toolkits) fn milestone_schemas() -> Vec<(&'static str, Value)> {
    vec![
        (LIST_MILESTONES, list_milestones_schema()),
        (
            WriteKind::CreateMilestone.name(),
            WriteKind::CreateMilestone.schema(),
        ),
        (
            WriteKind::UpdateMilestone.name(),
            WriteKind::UpdateMilestone.schema(),
        ),
    ]
}

/// The tool that lists the repositories of the toolkit's credential (#4594):
/// this family's own, not the SDK's.
#[cfg(all(test, feature = "toolkit-office"))]
pub(in crate::toolkits) const REPOSITORY_LIST_TOOL: &str = LIST_REPOSITORIES;

/// The argument schema of `list_repositories`: what the model is given, and
/// what the toolkit editor lists.
pub(in crate::toolkits) fn list_repositories_schema() -> Value {
    json!({"type": "object", "properties": {}, "additionalProperties": false})
}

fn list_milestones_schema() -> Value {
    let (max_count, page) = page_schemas();
    json!({
        "type": "object",
        "properties": {
            "state": {
                "type": ["string", "null"],
                "enum": [MILESTONE_STATES[0], MILESTONE_STATES[1], MILESTONE_STATES[2], null],
                "default": "open",
                "description": "Which milestones to list: open (default), closed or all."
            },
            "max_count": max_count,
            "page": page,
            "repo_name": optional_string_schema(512, "Name of the repository (e.g., 'owner/repo'). If None, uses the default repository.")
        },
        "additionalProperties": false
    })
}

fn ref_schema() -> Value {
    json!({
        "type": "string",
        "minLength": 1,
        "maxLength": 1024,
        "description": "Branch name, tag or commit SHA, e.g. `main`, `feature/x` or a 40-character SHA."
    })
}

fn page_schemas() -> (Value, Value) {
    (
        json!({
            "type": ["integer", "null"],
            "minimum": 1,
            "maximum": MAX_CHECK_PAGE_ITEMS,
            "default": DEFAULT_CHECK_PAGE_ITEMS,
            "description": "Maximum number of entries to return (one page, 1-100)."
        }),
        json!({
            "type": ["integer", "null"],
            "minimum": 1,
            "maximum": MAX_CHECK_PAGE,
            "default": 1,
            "description": "One-indexed page to read; the answer's next_page names the next one."
        }),
    )
}

fn check_runs_schema() -> Value {
    let (max_count, page) = page_schemas();
    json!({
        "type": "object",
        "properties": {
            "ref": ref_schema(),
            "check_name": optional_string_schema(256, "Only return check runs with this exact name."),
            "status": {
                "type": ["string", "null"],
                "enum": [CHECK_RUN_STATUSES[0], CHECK_RUN_STATUSES[1], CHECK_RUN_STATUSES[2], null],
                "default": null,
                "description": "Only return check runs with this status."
            },
            "max_count": max_count,
            "page": page,
            "repo_name": optional_string_schema(512, "Name of the repository (e.g., 'owner/repo'). If None, uses the default repository.")
        },
        "required": ["ref"],
        "additionalProperties": false
    })
}

fn combined_status_schema() -> Value {
    let (max_count, page) = page_schemas();
    json!({
        "type": "object",
        "properties": {
            "ref": ref_schema(),
            "max_count": max_count,
            "page": page,
            "repo_name": optional_string_schema(512, "Name of the repository (e.g., 'owner/repo'). If None, uses the default repository.")
        },
        "required": ["ref"],
        "additionalProperties": false
    })
}

fn pull_request_page_schema() -> Value {
    let (max_count, page) = page_schemas();
    json!({
        "type": "object",
        "properties": {
            "pr_number": {
                "type": "integer",
                "minimum": 1,
                "description": "Pull-request number."
            },
            "max_count": max_count,
            "page": page,
            "repo_name": optional_string_schema(512, "Name of the repository (e.g., 'owner/repo'). If None, uses the default repository.")
        },
        "required": ["pr_number"],
        "additionalProperties": false
    })
}

fn optional_string_schema(max_length: usize, description: &str) -> Value {
    json!({
        "type": ["string", "null"],
        "minLength": 1,
        "maxLength": max_length,
        "description": description
    })
}

impl GitHubReadTool {
    async fn execute_read_file(&self, arguments: &Map<String, Value>) -> adk_core::Result<Value> {
        reject_unknown_keys(
            arguments,
            &["file_path", "branch", "repo_name", "start_line", "end_line"],
        )?;
        let file_path = required_text(arguments, "file_path", 4 * 1_024)?;
        let branch = optional_text(arguments, "branch", 1_024)?;
        let repository = optional_text(arguments, "repo_name", 512)?;
        let start_line = optional_positive_usize(arguments, "start_line")?;
        let end_line = optional_positive_usize(arguments, "end_line")?;
        if start_line
            .zip(end_line)
            .is_some_and(|(start, end)| end < start)
        {
            return Err(invalid_arguments());
        }
        let full_content = self
            .client
            .read_text_file(file_path, branch, repository)
            .await
            .map_err(GitHubClientError::into_adk)?;
        let content = slice_lines(&full_content, start_line, end_line);
        let requested = requested_label(start_line, end_line);
        Ok(guard_text_read(
            content,
            file_path,
            &requested,
            &full_content,
        ))
    }

    async fn execute_read_multiple_files(
        &self,
        arguments: &Map<String, Value>,
    ) -> adk_core::Result<Value> {
        reject_unknown_keys(
            arguments,
            &["file_paths", "branch", "offset", "limit", "repo_name"],
        )?;
        let repository = optional_text(arguments, "repo_name", 512)?;
        let file_paths = arguments
            .get("file_paths")
            .and_then(Value::as_array)
            .filter(|paths| !paths.is_empty() && paths.len() <= MAX_BATCH_FILES)
            .ok_or_else(invalid_arguments)?;
        let mut validated_paths = Vec::with_capacity(file_paths.len());
        for path in file_paths {
            validated_paths.push(validate_text_value(path, 4 * 1_024)?);
        }
        let branch = optional_text(arguments, "branch", 1_024)?;
        let offset = optional_positive_usize(arguments, "offset")?;
        let limit = optional_positive_usize(arguments, "limit")?;
        let end_line = match (offset, limit) {
            (Some(start), Some(count)) => Some(
                start
                    .checked_add(count.saturating_sub(1))
                    .ok_or_else(invalid_arguments)?,
            ),
            _ => None,
        };
        let mut results = Map::new();
        let mut cumulative_chars = 0_usize;
        for file_path in validated_paths {
            if cumulative_chars >= MAX_OUTPUT_CHARS {
                results.insert(file_path.to_owned(), Value::String(batch_skip_notice()));
                continue;
            }
            let result = self
                .client
                .read_text_file(file_path, branch, repository)
                .await
                .map(|full_content| {
                    let content = slice_lines(&full_content, offset, end_line);
                    let requested = requested_label(offset, end_line);
                    guard_text_read(content, file_path, &requested, &full_content)
                });
            let (value, measured) = match result {
                Ok(value) => (value, true),
                Err(_) => (
                    Value::String(
                        "Error reading file: the GitHub file could not be read".to_owned(),
                    ),
                    false,
                ),
            };
            if measured {
                cumulative_chars = cumulative_chars.saturating_add(measure_result_chars(&value));
            }
            results.insert(file_path.to_owned(), value);
        }
        Ok(Value::Object(results))
    }

    async fn execute_grep_file(&self, arguments: &Map<String, Value>) -> adk_core::Result<Value> {
        reject_unknown_keys(
            arguments,
            &[
                "file_path",
                "pattern",
                "branch",
                "is_regex",
                "context_lines",
                "repo_name",
            ],
        )?;
        let file_path = required_text(arguments, "file_path", 4 * 1_024)?;
        let pattern = required_text(arguments, "pattern", MAX_PATTERN_BYTES)?;
        let branch = optional_text(arguments, "branch", 1_024)?;
        let repository = optional_text(arguments, "repo_name", 512)?;
        let is_regex = optional_bool(arguments, "is_regex")?.unwrap_or(true);
        let context_lines = optional_nonnegative_usize(arguments, "context_lines")?.unwrap_or(2);
        if context_lines > MAX_CONTEXT_LINES {
            return Err(invalid_arguments());
        }
        // The one deliberate difference from `vcs_text`'s SDK behaviour: an
        // invalid regular expression is refused as invalid arguments here
        // (the GitHub family's established contract) instead of answering
        // "no matches".
        let expression =
            vcs_text::compile_pattern(pattern, is_regex).ok_or_else(invalid_arguments)?;
        let content = self
            .client
            .read_text_file(file_path, branch, repository)
            .await
            .map_err(GitHubClientError::into_adk)?;
        vcs_text::grep_content(
            &content,
            file_path,
            pattern,
            Some(&expression),
            context_lines,
        )
        .map(Value::String)
        .map_err(|vcs_text::OutputExhausted| output_resource_exhausted())
    }

    async fn execute_list_files(
        &self,
        arguments: &Map<String, Value>,
        scope: GitHubFileScope,
        directory: Option<&str>,
    ) -> adk_core::Result<Value> {
        if directory.is_none() {
            reject_unknown_keys(arguments, &["repo_name"])?;
        }
        let repository = optional_text(arguments, "repo_name", 512)?;
        self.client
            .list_repository_files(scope, directory, repository)
            .await
            .map_err(|error| listing_error(error, directory.unwrap_or("")))
    }

    async fn execute_get_issue(&self, arguments: &Map<String, Value>) -> adk_core::Result<Value> {
        reject_unknown_keys(arguments, &["issue_number", "comments_offset", "repo_name"])?;
        let issue_number = required_positive_u64(arguments, "issue_number")?;
        let comments_offset =
            optional_nonnegative_usize(arguments, "comments_offset")?.unwrap_or(0);
        if comments_offset > MAX_COMMENTS_OFFSET {
            return Err(invalid_arguments());
        }
        let repository = optional_text(arguments, "repo_name", 512)?;
        self.client
            .get_issue(issue_number, comments_offset, repository)
            .await
            .map_err(GitHubClientError::into_adk)
    }

    async fn execute_search_issues(
        &self,
        arguments: &Map<String, Value>,
    ) -> adk_core::Result<Value> {
        reject_unknown_keys(arguments, &["search_query", "repo_name", "max_count"])?;
        let search_query = required_text(arguments, "search_query", 4 * 1_024)?;
        if !valid_issue_search_query(search_query) {
            return Err(invalid_arguments());
        }
        let repository = optional_text(arguments, "repo_name", 512)?;
        let max_count = optional_positive_usize(arguments, "max_count")?.unwrap_or(30);
        if max_count > 100 {
            return Err(invalid_arguments());
        }
        self.client
            .search_issues(search_query, repository, max_count)
            .await
            .map_err(GitHubClientError::into_adk)
    }

    async fn execute_list_pull_requests(
        &self,
        arguments: &Map<String, Value>,
    ) -> adk_core::Result<Value> {
        reject_unknown_keys(arguments, &["max_count", "repo_name"])?;
        let repository = optional_text(arguments, "repo_name", 512)?;
        if arguments.get("max_count").is_some_and(Value::is_null) {
            return Err(invalid_arguments());
        }
        let max_count = optional_positive_usize(arguments, "max_count")?.unwrap_or(100);
        if max_count > 100 {
            return Err(invalid_arguments());
        }
        self.client
            .list_open_pull_requests(max_count, repository)
            .await
            .map_err(GitHubClientError::into_adk)
    }

    async fn execute_get_pull_request(
        &self,
        arguments: &Map<String, Value>,
    ) -> adk_core::Result<Value> {
        let (number, repository) = pull_request_arguments(arguments)?;
        self.client
            .get_pull_request(number, repository)
            .await
            .map_err(GitHubClientError::into_adk)
    }

    async fn execute_list_pull_request_diffs(
        &self,
        arguments: &Map<String, Value>,
    ) -> adk_core::Result<Value> {
        let (number, repository) = pull_request_arguments(arguments)?;
        self.client
            .list_pull_request_files(number, repository)
            .await
            .map_err(GitHubClientError::into_adk)
    }

    async fn execute_list_commits(
        &self,
        arguments: &Map<String, Value>,
    ) -> adk_core::Result<Value> {
        reject_unknown_keys(
            arguments,
            &[
                "repo_name",
                "sha",
                "path",
                "since",
                "until",
                "author",
                "max_count",
            ],
        )?;
        let repository = optional_text(arguments, "repo_name", 512)?.map(ToOwned::to_owned);
        let reference = optional_text(arguments, "sha", 1_024)?.map(ToOwned::to_owned);
        let path = optional_text(arguments, "path", 4 * 1_024)?.map(ToOwned::to_owned);
        let author = optional_text(arguments, "author", 1_024)?.map(ToOwned::to_owned);
        let since = optional_commit_boundary(arguments, "since")?;
        let until = optional_commit_boundary(arguments, "until")?;
        if since
            .as_ref()
            .zip(until.as_ref())
            .is_some_and(|(since, until)| since.0 > until.0)
        {
            return Err(invalid_arguments());
        }
        let max_count = optional_positive_usize(arguments, "max_count")?.unwrap_or(30);
        if max_count > 100 {
            return Err(invalid_arguments());
        }
        self.client
            .list_commits(GitHubCommitQuery {
                repository,
                reference,
                path,
                since: since.map(|boundary| boundary.1),
                until: until.map(|boundary| boundary.1),
                author,
                max_count,
            })
            .await
            .map_err(GitHubClientError::into_adk)
    }

    async fn execute_get_commit_changes(
        &self,
        arguments: &Map<String, Value>,
    ) -> adk_core::Result<Value> {
        reject_unknown_keys(arguments, &["sha", "repo_name"])?;
        let reference = required_text(arguments, "sha", 1_024)?;
        let repository = optional_text(arguments, "repo_name", 512)?;
        self.client
            .get_commit_changes(reference, repository)
            .await
            .map_err(GitHubClientError::into_adk)
    }

    async fn execute_compare_commits(
        &self,
        arguments: &Map<String, Value>,
    ) -> adk_core::Result<Value> {
        reject_unknown_keys(arguments, &["base_sha", "head_sha", "repo_name"])?;
        let base = required_text(arguments, "base_sha", 1_024)?;
        let head = required_text(arguments, "head_sha", 1_024)?;
        let repository = optional_text(arguments, "repo_name", 512)?;
        self.client
            .compare_commits(base, head, repository)
            .await
            .map_err(GitHubClientError::into_adk)
    }

    async fn execute_search_code(&self, arguments: &Map<String, Value>) -> adk_core::Result<Value> {
        reject_unknown_keys(arguments, &["query", "sort", "order", "per_page", "page"])?;
        let query = required_text(arguments, "query", 4 * 1_024)?;
        if query.trim().is_empty() {
            return Err(invalid_arguments());
        }
        let query = query.to_owned();
        let sort = optional_text(arguments, "sort", 32)?.map(ToOwned::to_owned);
        if sort.as_deref().is_some_and(|sort| sort != "indexed") {
            return Err(invalid_arguments());
        }
        let order = optional_text(arguments, "order", 32)?.map(ToOwned::to_owned);
        if order
            .as_deref()
            .is_some_and(|order| !matches!(order, "asc" | "desc"))
        {
            return Err(invalid_arguments());
        }
        let per_page = optional_positive_usize(arguments, "per_page")?.unwrap_or(30);
        let page = optional_positive_usize(arguments, "page")?.unwrap_or(1);
        let within_window = page
            .checked_sub(1)
            .and_then(|page| page.checked_mul(per_page))
            .and_then(|offset| offset.checked_add(per_page))
            .is_some_and(|end| per_page <= 100 && end <= 1_000);
        if !within_window {
            return Err(invalid_arguments());
        }
        self.client
            .search_code(GitHubCodeSearchQuery {
                query,
                sort,
                order,
                per_page,
                page,
            })
            .await
            .map_err(GitHubClientError::into_adk)
    }

    async fn execute_get_workflow_status(
        &self,
        arguments: &Map<String, Value>,
    ) -> adk_core::Result<Value> {
        let (run_id, repository) = workflow_run_arguments(arguments)?;
        self.client
            .get_workflow_status(run_id, repository)
            .await
            .map_err(GitHubClientError::into_adk)
    }

    async fn execute_get_workflow_logs(
        &self,
        arguments: &Map<String, Value>,
    ) -> adk_core::Result<Value> {
        let (run_id, repository) = workflow_run_arguments(arguments)?;
        self.client
            .get_workflow_logs(run_id, repository)
            .await
            .map_err(GitHubClientError::into_adk)
    }

    async fn execute_get_workflow_runs(
        &self,
        arguments: &Map<String, Value>,
    ) -> adk_core::Result<Value> {
        reject_unknown_keys(
            arguments,
            &[
                "workflow_id",
                "branch",
                "status",
                "event",
                "limit",
                "repo_name",
            ],
        )?;
        let text = |key: &str, max_bytes: usize| {
            optional_text(arguments, key, max_bytes).map(|value| value.map(ToOwned::to_owned))
        };
        // The SDK's `limit` is `ge=1, le=100` with a default of 10.
        let limit = match arguments.get("limit") {
            None | Some(Value::Null) => DEFAULT_WORKFLOW_RUNS,
            Some(value) => integer_value(value)
                .and_then(|value| usize::try_from(value).ok())
                .filter(|value| (1..=MAX_WORKFLOW_RUNS).contains(value))
                .ok_or_else(invalid_arguments)?,
        };
        self.client
            .get_workflow_runs(GitHubWorkflowRunsQuery {
                repository: text("repo_name", 512)?,
                workflow_id: text("workflow_id", 256)?,
                branch: text("branch", 256)?,
                status: text("status", 64)?,
                event: text("event", 64)?,
                limit,
            })
            .await
            .map_err(GitHubClientError::into_adk)
    }

    async fn execute_search_project_issues(
        &self,
        arguments: &Map<String, Value>,
    ) -> adk_core::Result<Value> {
        reject_unknown_keys(
            arguments,
            &[
                "board_repo",
                "project_number",
                "search_query",
                "items_count",
            ],
        )?;
        let board_repository = required_text(arguments, "board_repo", 512)?;
        validate_repository(board_repository).map_err(GitHubClientError::into_adk)?;
        let project_number = required_positive_u64(arguments, "project_number")?;
        let project_number = u32::try_from(project_number)
            .ok()
            .filter(|number| i32::try_from(*number).is_ok())
            .ok_or_else(invalid_arguments)?;
        let search_query = required_text(arguments, "search_query", 4 * 1_024)?;
        let items_count = optional_positive_usize(arguments, "items_count")?.unwrap_or(100);
        if items_count > 100 {
            return Err(invalid_arguments());
        }
        self.client
            .search_project_issues(board_repository, project_number, items_count, search_query)
            .await
            .map_err(GitHubClientError::into_adk)
    }

    async fn execute_list_project_issues(
        &self,
        arguments: &Map<String, Value>,
    ) -> adk_core::Result<Value> {
        reject_unknown_keys(arguments, &["board_repo", "project_number", "items_count"])?;
        let board_repository = required_text(arguments, "board_repo", 512)?;
        validate_repository(board_repository).map_err(GitHubClientError::into_adk)?;
        let project_number = required_positive_u64(arguments, "project_number")?;
        let project_number = u32::try_from(project_number)
            .ok()
            .filter(|number| i32::try_from(*number).is_ok())
            .ok_or_else(invalid_arguments)?;
        let items_count = optional_positive_usize(arguments, "items_count")?.unwrap_or(100);
        if items_count > 100 {
            return Err(invalid_arguments());
        }
        self.client
            .list_project_issues(board_repository, project_number, items_count)
            .await
            .map_err(GitHubClientError::into_adk)
    }
}

impl GitHubReadTool {
    async fn execute_check_runs(&self, arguments: &Map<String, Value>) -> adk_core::Result<Value> {
        reject_unknown_keys(
            arguments,
            &[
                "ref",
                "check_name",
                "status",
                "max_count",
                "page",
                "repo_name",
            ],
        )?;
        let reference = required_ref(arguments)?;
        let check_name = optional_text(arguments, "check_name", 256)?.map(ToOwned::to_owned);
        let status = optional_text(arguments, "status", 32)?.map(ToOwned::to_owned);
        if status
            .as_deref()
            .is_some_and(|status| !CHECK_RUN_STATUSES.contains(&status))
        {
            return Err(invalid_arguments());
        }
        let repository = optional_text(arguments, "repo_name", 512)?.map(ToOwned::to_owned);
        self.client
            .get_check_runs_for_ref(GitHubCheckRunsQuery {
                repository,
                reference: reference.to_owned(),
                check_name,
                status,
                page: page_arguments(arguments)?,
            })
            .await
            .map_err(GitHubClientError::into_adk)
    }

    async fn execute_list_milestones(
        &self,
        arguments: &Map<String, Value>,
    ) -> adk_core::Result<Value> {
        reject_unknown_keys(arguments, &["state", "max_count", "page", "repo_name"])?;
        let state = optional_text(arguments, "state", 16)?.unwrap_or(MILESTONE_STATES[0]);
        if !MILESTONE_STATES.contains(&state) {
            return Err(invalid_arguments());
        }
        let repository = optional_text(arguments, "repo_name", 512)?;
        self.client
            .list_milestones(state, repository, page_arguments(arguments)?)
            .await
            .map_err(GitHubClientError::into_adk)
    }

    async fn execute_combined_status(
        &self,
        arguments: &Map<String, Value>,
    ) -> adk_core::Result<Value> {
        reject_unknown_keys(arguments, &["ref", "max_count", "page", "repo_name"])?;
        let reference = required_ref(arguments)?;
        let repository = optional_text(arguments, "repo_name", 512)?;
        self.client
            .get_combined_status_for_ref(reference, repository, page_arguments(arguments)?)
            .await
            .map_err(GitHubClientError::into_adk)
    }

    async fn execute_pull_request_page(
        &self,
        arguments: &Map<String, Value>,
    ) -> adk_core::Result<Value> {
        reject_unknown_keys(arguments, &["pr_number", "max_count", "page", "repo_name"])?;
        let number = required_positive_u64(arguments, "pr_number")?;
        let repository = optional_text(arguments, "repo_name", 512)?;
        let page = page_arguments(arguments)?;
        let answer = if matches!(self.kind, GitHubReadToolKind::ListPullRequestReviews) {
            self.client
                .list_pull_request_reviews(number, repository, page)
                .await
        } else {
            self.client
                .list_pull_request_review_comments(number, repository, page)
                .await
        };
        answer.map_err(GitHubClientError::into_adk)
    }
}

/// `ref`: a branch, tag or SHA, one URL path segment (`.` and `..` would be
/// dropped from the URL).
fn required_ref(arguments: &Map<String, Value>) -> adk_core::Result<&str> {
    let reference = required_text(arguments, "ref", 1_024)?;
    if reference.trim().is_empty() || matches!(reference, "." | "..") {
        return Err(invalid_arguments());
    }
    Ok(reference)
}

/// `max_count` (1-100, default 100) and `page` (1-100, default 1).
fn page_arguments(arguments: &Map<String, Value>) -> adk_core::Result<GitHubPage> {
    let per_page =
        optional_positive_usize(arguments, "max_count")?.unwrap_or(DEFAULT_CHECK_PAGE_ITEMS);
    let page = optional_positive_usize(arguments, "page")?.unwrap_or(1);
    if per_page > MAX_CHECK_PAGE_ITEMS || page > MAX_CHECK_PAGE {
        return Err(invalid_arguments());
    }
    Ok(GitHubPage { per_page, page })
}

fn reject_unknown_keys(arguments: &Map<String, Value>, allowed: &[&str]) -> adk_core::Result<()> {
    if arguments.keys().any(|key| !allowed.contains(&key.as_str())) {
        return Err(invalid_arguments());
    }
    Ok(())
}

fn required_text<'a>(
    arguments: &'a Map<String, Value>,
    key: &str,
    max_bytes: usize,
) -> adk_core::Result<&'a str> {
    let value = arguments.get(key).ok_or_else(invalid_arguments)?;
    validate_text_value(value, max_bytes)
}

fn optional_text<'a>(
    arguments: &'a Map<String, Value>,
    key: &str,
    max_bytes: usize,
) -> adk_core::Result<Option<&'a str>> {
    match arguments.get(key) {
        None | Some(Value::Null) => Ok(None),
        Some(value) => validate_text_value(value, max_bytes).map(Some),
    }
}

fn optional_commit_boundary(
    arguments: &Map<String, Value>,
    key: &str,
) -> adk_core::Result<Option<(DateTime<Utc>, String)>> {
    let Some(raw) = optional_text(arguments, key, 64)? else {
        return Ok(None);
    };
    let timestamp = if let Ok(date) = NaiveDate::parse_from_str(raw, "%Y-%m-%d") {
        let midnight = date.and_hms_opt(0, 0, 0).ok_or_else(invalid_arguments)?;
        DateTime::<Utc>::from_naive_utc_and_offset(midnight, Utc)
    } else {
        DateTime::parse_from_rfc3339(raw)
            .map_err(|_| invalid_arguments())?
            .with_timezone(&Utc)
    };
    let canonical = timestamp.to_rfc3339_opts(SecondsFormat::Secs, true);
    Ok(Some((timestamp, canonical)))
}

fn validate_text_value(value: &Value, max_bytes: usize) -> adk_core::Result<&str> {
    value
        .as_str()
        .filter(|value| {
            !value.is_empty()
                && value.len() <= max_bytes
                && !value.chars().any(|character| character.is_ascii_control())
        })
        .ok_or_else(invalid_arguments)
}

fn required_directory<'a>(
    arguments: &'a Map<String, Value>,
    key: &str,
) -> adk_core::Result<&'a str> {
    arguments
        .get(key)
        .and_then(Value::as_str)
        .filter(|value| {
            value.len() <= 4 * 1_024 && !value.chars().any(|character| character.is_ascii_control())
        })
        .ok_or_else(invalid_arguments)
}

fn integer_value(value: &Value) -> Option<u64> {
    crate::toolkits::families::integer_like::unsigned_like(value)
}

fn optional_positive_usize(
    arguments: &Map<String, Value>,
    key: &str,
) -> adk_core::Result<Option<usize>> {
    match arguments.get(key) {
        None | Some(Value::Null) => Ok(None),
        Some(value) => integer_value(value)
            .and_then(|value| usize::try_from(value).ok())
            .filter(|value| *value > 0)
            .map(Some)
            .ok_or_else(invalid_arguments),
    }
}

fn required_positive_u64(arguments: &Map<String, Value>, key: &str) -> adk_core::Result<u64> {
    arguments
        .get(key)
        .and_then(integer_value)
        .filter(|value| *value > 0 && i64::try_from(*value).is_ok())
        .ok_or_else(invalid_arguments)
}

fn workflow_run_arguments(arguments: &Map<String, Value>) -> adk_core::Result<(u64, Option<&str>)> {
    reject_unknown_keys(arguments, &["run_id", "repo_name"])?;
    let run_id = required_text(arguments, "run_id", 19)?;
    if !run_id.bytes().all(|byte| byte.is_ascii_digit()) {
        return Err(invalid_arguments());
    }
    let run_id = run_id
        .parse::<u64>()
        .ok()
        .filter(|value| *value > 0 && i64::try_from(*value).is_ok())
        .ok_or_else(invalid_arguments)?;
    let repository = optional_text(arguments, "repo_name", 512)?;
    Ok((run_id, repository))
}

fn pull_request_arguments(arguments: &Map<String, Value>) -> adk_core::Result<(u64, Option<&str>)> {
    reject_unknown_keys(arguments, &["pr_number", "repo_name"])?;
    let number = required_positive_u64(arguments, "pr_number")?;
    let repository = optional_text(arguments, "repo_name", 512)?;
    Ok((number, repository))
}

fn valid_issue_search_query(query: &str) -> bool {
    const DANGEROUS: &[&str] = &[
        "<script",
        "javascript:",
        "onerror=",
        "onclick=",
        "data:text/html",
        "alert(",
        "eval(",
    ];
    let normalized = query.to_ascii_lowercase();
    !query.trim().is_empty() && !DANGEROUS.iter().any(|pattern| normalized.contains(pattern))
}

fn optional_nonnegative_usize(
    arguments: &Map<String, Value>,
    key: &str,
) -> adk_core::Result<Option<usize>> {
    match arguments.get(key) {
        None | Some(Value::Null) => Ok(None),
        Some(value) => value
            .as_u64()
            .and_then(|value| usize::try_from(value).ok())
            .map(Some)
            .ok_or_else(invalid_arguments),
    }
}

fn optional_bool(arguments: &Map<String, Value>, key: &str) -> adk_core::Result<Option<bool>> {
    match arguments.get(key) {
        None | Some(Value::Null) => Ok(None),
        Some(value) => value.as_bool().map(Some).ok_or_else(invalid_arguments),
    }
}

fn output_resource_exhausted() -> AdkError {
    // A limit, not the caller's arguments (#4116): see `into_adk`.
    family_visible_error_coded(
        ErrorCategory::Unsupported,
        "github.output.resource_exhausted",
        "The GitHub tool output is larger than this tool returns. Repeating the call fails the same way; use a narrower pattern or fewer context lines",
        &McpErrorRedaction::new(std::iter::empty(), ""),
    )
}

/// A file listing's failure, told so the model can act on it (#4116): a tree
/// that cannot be read names the tools that answer instead; a folder that is
/// not there says so. Both keep a stable code.
fn listing_error(error: GitHubListingError, directory: &str) -> AdkError {
    let directory = directory.trim_matches('/');
    let redaction = McpErrorRedaction::new(std::iter::empty(), "");
    let alternatives = "find files with search_code, or read a file you know with read_file";
    match error {
        GitHubListingError::Client(error) => error.into_adk(),
        GitHubListingError::DirectoryNotFound => family_visible_error_coded(
            ErrorCategory::NotFound,
            "github.resource.not_found",
            &format!(
                "There is no folder `{directory}` on this branch. Paths are relative to the repository root; list a parent folder with get_files_from_directory, or {alternatives}"
            ),
            &redaction,
        ),
        GitHubListingError::Submodule => family_visible_error_coded(
            ErrorCategory::NotFound,
            "github.resource.not_found",
            &format!(
                "`{directory}` is a git submodule: its files are in another repository, and this toolkit lists only its own. List a folder of this repository with get_files_from_directory, or {alternatives}"
            ),
            &redaction,
        ),
        GitHubListingError::PathUnreadable => family_visible_error_coded(
            ErrorCategory::Unsupported,
            RESOURCE_EXHAUSTED_CODE,
            &format!(
                "A folder on the path to `{directory}` holds more entries than GitHub returns in one answer, so `{directory}` could not be found. Do not repeat the call: {alternatives}"
            ),
            &redaction,
        ),
        GitHubListingError::TreeUnreadable => {
            let what = if directory.is_empty() {
                "The repository's file tree on this branch".to_owned()
            } else {
                format!("The file tree of the folder `{directory}`")
            };
            family_visible_error_coded(
                ErrorCategory::Unsupported,
                RESOURCE_EXHAUSTED_CODE,
                &format!(
                    "{what} is too large to read in one listing: GitHub returns it only in parts, and it has more folders than one listing reads. Do not repeat the call: list a smaller folder with get_files_from_directory, or {alternatives}"
                ),
                &redaction,
            )
        }
    }
}

pub(super) fn bounded_description(value: &str) -> Box<str> {
    if value.len() <= MAX_DESCRIPTION_BYTES {
        return value.to_owned().into_boxed_str();
    }
    let mut end = MAX_DESCRIPTION_BYTES;
    while !value.is_char_boundary(end) {
        end -= 1;
    }
    value[..end].to_owned().into_boxed_str()
}

fn invalid_arguments() -> AdkError {
    AdkError::new(
        ErrorComponent::Tool,
        ErrorCategory::InvalidInput,
        "github.arguments.invalid",
        "the GitHub tool arguments are invalid",
    )
}

/// The names of `names` this family serves (the SDK gate selects them).
#[cfg(test)]
pub(in crate::toolkits) fn test_supported_names(names: &[String]) -> Vec<String> {
    names
        .iter()
        .filter(|name| is_supported(name))
        .cloned()
        .collect()
}

#[cfg(test)]
pub(in crate::toolkits) fn test_build_with_api(
    toolkit_name: &str,
    repository: &str,
    selected: &[String],
    policy: &Arc<ToolAdmissionPolicy>,
    client: &Arc<dyn GitHubApi>,
) -> Result<BasicToolset, GitHubToolsetError> {
    build_with_api(
        toolkit_name,
        repository,
        selected,
        policy,
        client,
        None,
        None,
    )
}

/// The reads over `client` with the wait authority a cloud run lends.
#[cfg(test)]
pub(in crate::toolkits) fn test_build_with_waits(
    toolkit_name: &str,
    repository: &str,
    selected: &[String],
    policy: &Arc<ToolAdmissionPolicy>,
    client: &Arc<dyn GitHubApi>,
    waits: &WaitBinding,
) -> Result<BasicToolset, GitHubToolsetError> {
    build_with_api(
        toolkit_name,
        repository,
        selected,
        policy,
        client,
        None,
        Some(waits),
    )
}

/// The full toolset over `client` for the reads and `writer` for the effects.
#[cfg(test)]
pub(in crate::toolkits) fn test_build_with_writer(
    toolkit_name: &str,
    repository: &str,
    selected: &[String],
    policy: &Arc<ToolAdmissionPolicy>,
    client: &Arc<dyn GitHubApi>,
    writer: &WriteBinding,
) -> Result<BasicToolset, GitHubToolsetError> {
    build_with_api(
        toolkit_name,
        repository,
        selected,
        policy,
        client,
        Some(writer),
        None,
    )
}

#[cfg(test)]
pub(in crate::toolkits) fn test_served_names() -> Vec<String> {
    served_names(false)
}

/// Every tool this family serves, with whether it needs the run's file store
/// (`materialize::omitted_selection` reads it for the run's notice).
pub(crate) fn tool_catalog() -> Vec<(&'static str, bool)> {
    READ_NAMES
        .iter()
        .copied()
        .chain(WriteKind::ALL.iter().map(|kind| kind.name()))
        .chain(std::iter::once(WAIT_FOR_CI))
        .map(|name| (name, false))
        .collect()
}
