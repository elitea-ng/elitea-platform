//! IPC for trusted folders (ADR-0061 decision 5i; `IPC.md`, "Trusted
//! folders"): `trust_status`, `trust_grant`, `trust_revoke`, `trust_list`;
//! and for additional folders (`IPC.md`, "Additional folders"):
//! `additional_folders_status`, `additional_folder_pick`,
//! `additional_folder_add`, `additional_folder_remove`,
//! `additional_folders_list`. Changes are announced on `trust://event`.

use tauri::{AppHandle, State};

use crate::local_commands::{IpcError, LocalState};
use crate::trust::{
    AdditionalFolders, FolderPick, FoldersEntry, Refusal, TrustEntry, TrustStatus, TrustStore,
};

impl From<Refusal> for IpcError {
    fn from(refusal: Refusal) -> Self {
        Self::new(refusal.code, refusal.message)
    }
}

fn store(state: &LocalState) -> Result<std::sync::Arc<TrustStore>, IpcError> {
    state
        .agents
        .trust_store()
        .cloned()
        .ok_or_else(|| IpcError::new("internal", "trusted folders are not available"))
}

/// Run `work` with the store and the policy off the async runtime (the
/// store reads and writes files).
async fn blocking<T: Send + 'static>(
    state: &LocalState,
    work: impl FnOnce(&TrustStore, &elitea_local_tools::policy::LocalWorkPolicy) -> Result<T, Refusal>
    + Send
    + 'static,
) -> Result<T, IpcError> {
    let store = store(state)?;
    let policy = state.agents.local_work_policy();
    tokio::task::spawn_blocking(move || work(&store, &policy).map_err(IpcError::from))
        .await
        .map_err(|_| IpcError::new("internal", "the trust store stopped unexpectedly"))?
}

/// `trust_status`: a folder's trust, and whether it can be granted.
#[tauri::command(rename_all = "snake_case")]
pub async fn trust_status(
    state: State<'_, LocalState>,
    workspace_id: String,
) -> Result<TrustStatus, IpcError> {
    blocking(&state, move |store, policy| {
        store.status(&workspace_id, policy)
    })
    .await
}

/// `trust_grant`: trust a folder, after the person confirmed the text of
/// `confirmation_version`.
#[tauri::command(rename_all = "snake_case")]
pub async fn trust_grant(
    state: State<'_, LocalState>,
    workspace_id: String,
    confirmation_version: u32,
    ask_every_command: bool,
) -> Result<TrustStatus, IpcError> {
    blocking(&state, move |store, policy| {
        store.grant(
            &workspace_id,
            policy,
            confirmation_version,
            ask_every_command,
        )
    })
    .await
}

/// `trust_revoke`: stop trusting a folder (its host processes stop).
#[tauri::command(rename_all = "snake_case")]
pub async fn trust_revoke(
    state: State<'_, LocalState>,
    workspace_id: String,
) -> Result<TrustStatus, IpcError> {
    blocking(&state, move |store, policy| {
        store.revoke(&workspace_id, policy)
    })
    .await
}

/// `trust_list`: the trusted and suspended folders (Settings › Trusted
/// folders).
#[tauri::command(rename_all = "snake_case")]
pub async fn trust_list(state: State<'_, LocalState>) -> Result<Vec<TrustEntry>, IpcError> {
    blocking(&state, |store, policy| store.list(policy)).await
}

/// `additional_folders_status`: a folder's additional folders (a task
/// worktree: its folder's, read only).
#[tauri::command(rename_all = "snake_case")]
pub async fn additional_folders_status(
    state: State<'_, LocalState>,
    workspace_id: String,
) -> Result<AdditionalFolders, IpcError> {
    blocking(&state, move |store, policy| {
        store.folders(&workspace_id, policy)
    })
    .await
}

/// `additional_folder_pick`: the native folder picker, opened by the host
/// (the webview never names the path); `null` when the person cancelled.
/// The answer's token is what `additional_folder_add` takes after the
/// person confirmed the folder.
#[tauri::command(rename_all = "snake_case")]
pub async fn additional_folder_pick(
    app: AppHandle,
    state: State<'_, LocalState>,
    workspace_id: String,
) -> Result<Option<FolderPick>, IpcError> {
    let id = workspace_id.clone();
    blocking(&state, move |store, policy| {
        store.can_add_folder(&id, policy)
    })
    .await?;
    let Some(picked) = crate::local_commands::pick_folder(&app).await else {
        return Ok(None);
    };
    blocking(&state, move |store, policy| {
        store.folder_picked(&workspace_id, policy, &picked)
    })
    .await
    .map(Some)
}

/// `additional_folder_add`: add the picked folder, after the person
/// confirmed the text of `confirmation_version`.
#[tauri::command(rename_all = "snake_case")]
pub async fn additional_folder_add(
    state: State<'_, LocalState>,
    workspace_id: String,
    token: String,
    confirmation_version: u32,
) -> Result<AdditionalFolders, IpcError> {
    blocking(&state, move |store, policy| {
        store.folder_add(&workspace_id, policy, &token, confirmation_version)
    })
    .await
}

/// `additional_folder_remove`: stop letting the agent read a folder.
#[tauri::command(rename_all = "snake_case")]
pub async fn additional_folder_remove(
    state: State<'_, LocalState>,
    workspace_id: String,
    path: String,
) -> Result<AdditionalFolders, IpcError> {
    blocking(&state, move |store, policy| {
        store.folder_remove(&workspace_id, policy, &path)
    })
    .await
}

/// `additional_folders_list`: every folder's additional folders (Settings ›
/// Additional folders).
#[tauri::command(rename_all = "snake_case")]
pub async fn additional_folders_list(
    state: State<'_, LocalState>,
) -> Result<Vec<FoldersEntry>, IpcError> {
    blocking(&state, |store, policy| store.folders_list(policy)).await
}
