//! The Outlook credential of a run, and the selection of the toolkit.
//!
//! The credential reaches the worker without its client secret: Main keeps
//! it. For a credential under a Default app, Main adds the app's public client
//! id and authority; when the app cannot be used it adds neither, and the
//! toolkit is left out with [`DelegatedConfigError::AppUnavailable`].

use reqwest::Url;
use serde_json::{Map, Value};
use zeroize::Zeroizing;

use crate::toolkits::DelegatedAuthorizationRequirement;
use crate::toolkits::families::microsoft_graph_common::{
    GRAPH_ORIGIN, RequirementError, TokenLookupError, authorization_requirement, graph_token_keys,
    lookup_access_token,
};

const MAX_TEXT_BYTES: usize = 1_024;
const MAX_URL_BYTES: usize = 8 * 1_024;
const MAX_SELECTED_TOOLS: usize = 1_024;

/// Why a toolkit's settings cannot be used. It carries no value of them.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum DelegatedConfigError {
    /// The settings name no usable credential.
    CredentialMissing,
    /// The credential is under a Default app that cannot be used.
    AppUnavailable,
    Invalid,
    TooLarge,
}

/// One toolkit's settings: who it acts as, and with which tools.
pub(crate) struct DelegatedToolkitConfig {
    pub(in crate::toolkits) selected_tools: Vec<Box<str>>,
    /// The address of a shared mailbox; `None` is the person's own.
    pub(in crate::toolkits) mailbox: Option<Box<str>>,
    /// `None` when the person has not signed in.
    pub(in crate::toolkits) access_token: Option<Zeroizing<String>>,
    pub(in crate::toolkits) authorization: DelegatedAuthorizationRequirement,
}

impl DelegatedToolkitConfig {
    /// `configuration_field` is the settings field that holds the credential.
    pub(crate) fn parse(
        toolkit_type: &str,
        toolkit_name: &str,
        configuration_field: &str,
        settings: &Map<String, Value>,
        delegated_tokens: &Map<String, Value>,
    ) -> Result<Self, DelegatedConfigError> {
        let credential = settings
            .get(configuration_field)
            .and_then(Value::as_object)
            .filter(|credential| !credential.is_empty())
            .ok_or(DelegatedConfigError::CredentialMissing)?;
        if text(credential, "client_id", MAX_TEXT_BYTES)?.is_none() {
            return Err(
                if text(credential, "oauth_app_id", MAX_TEXT_BYTES)?.is_some() {
                    DelegatedConfigError::AppUnavailable
                } else {
                    DelegatedConfigError::CredentialMissing
                },
            );
        }
        let configured_authority = text(credential, "oauth_discovery_endpoint", MAX_URL_BYTES)?
            .ok_or(DelegatedConfigError::CredentialMissing)?;
        let authority = canonical_authority(configured_authority)?;
        let keys = graph_token_keys(
            text(credential, "configuration_uuid", MAX_TEXT_BYTES)?,
            configured_authority,
            &authority,
        );
        let access_token =
            lookup_access_token(delegated_tokens, &keys).map_err(|error| match error {
                TokenLookupError::TooLarge => DelegatedConfigError::TooLarge,
                TokenLookupError::Invalid => DelegatedConfigError::Invalid,
            })?;
        let authorization = authorization_requirement(
            toolkit_name,
            toolkit_type,
            GRAPH_ORIGIN.to_owned(),
            &authority,
            credential,
        )
        .map_err(|error| match error {
            RequirementError::TooLarge => DelegatedConfigError::TooLarge,
            RequirementError::Invalid => DelegatedConfigError::Invalid,
        })?;
        Ok(Self {
            selected_tools: selected_tools(settings)?,
            mailbox: mailbox(credential)?,
            access_token,
            authorization,
        })
    }

    pub(crate) fn with_toolkit_id(mut self, id: Option<elitea_object_ids::ToolkitId>) -> Self {
        self.authorization = self.authorization.with_toolkit_id(id);
        self
    }
}

/// An absent, null or blank value is `None`.
fn text<'a>(
    object: &'a Map<String, Value>,
    name: &str,
    limit: usize,
) -> Result<Option<&'a str>, DelegatedConfigError> {
    match object.get(name) {
        None | Some(Value::Null) => Ok(None),
        Some(Value::String(value)) if value.trim().is_empty() => Ok(None),
        Some(Value::String(value)) if value.len() > limit => Err(DelegatedConfigError::TooLarge),
        Some(Value::String(value)) if !value.chars().any(char::is_control) => Ok(Some(value)),
        Some(_) => Err(DelegatedConfigError::Invalid),
    }
}

fn canonical_authority(value: &str) -> Result<String, DelegatedConfigError> {
    let url = Url::parse(value.trim()).map_err(|_| DelegatedConfigError::Invalid)?;
    if value.contains(['\\', '%'])
        || url.scheme() != "https"
        || url.host_str().is_none()
        || !url.username().is_empty()
        || url.password().is_some()
        || url.port().is_some()
        || url.query().is_some()
        || url.fragment().is_some()
    {
        return Err(DelegatedConfigError::Invalid);
    }
    Ok(url.as_str().trim_end_matches('/').to_owned())
}

/// The credential's shared mailbox. It becomes one path segment of a Graph
/// URL, so only an address is taken.
fn mailbox(credential: &Map<String, Value>) -> Result<Option<Box<str>>, DelegatedConfigError> {
    let Some(address) = text(credential, "mailbox", MAX_TEXT_BYTES)?.map(str::trim) else {
        return Ok(None);
    };
    if is_address(address) {
        Ok(Some(address.into()))
    } else {
        Err(DelegatedConfigError::Invalid)
    }
}

/// Whether `value` can be a mail address: `local@domain`, with no character
/// that has a meaning in a URL or in a list of addresses.
pub(in crate::toolkits) fn is_address(value: &str) -> bool {
    value.len() <= 320
        && value
            .split_once('@')
            .is_some_and(|(local, domain)| !local.is_empty() && !domain.is_empty())
        && value.matches('@').count() == 1
        && !value.chars().any(|c| {
            c.is_control()
                || c.is_whitespace()
                || matches!(c, '/' | '\\' | '?' | '%' | ',' | ';' | '<' | '>' | '"')
        })
}

fn selected_tools(settings: &Map<String, Value>) -> Result<Vec<Box<str>>, DelegatedConfigError> {
    let selected = match settings.get("selected_tools") {
        None | Some(Value::Null) => return Ok(Vec::new()),
        Some(Value::Array(selected)) => selected,
        Some(_) => return Err(DelegatedConfigError::Invalid),
    };
    if selected.len() > MAX_SELECTED_TOOLS {
        return Err(DelegatedConfigError::TooLarge);
    }
    let mut names: Vec<Box<str>> = Vec::new();
    for name in selected {
        let name = name.as_str().ok_or(DelegatedConfigError::Invalid)?.trim();
        if !names.iter().any(|existing| existing.as_ref() == name) {
            names.push(name.into());
        }
    }
    Ok(names)
}
