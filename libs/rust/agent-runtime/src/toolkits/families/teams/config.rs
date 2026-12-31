//! The settings of a Teams toolkit, and the token its credential was signed in
//! with.
//!
//! Main keeps the client secret and the refresh token of a `teams` credential
//! out of the claim, so neither is asked for here. The credential names its
//! authority and client, its own (Custom app) or the ones Main writes for the
//! shared app it uses (Default app). With no token the run raises the sign-in
//! request; a credential that names no authority cannot be used.

use reqwest::Url;
use serde_json::{Map, Value};
use zeroize::Zeroizing;

use crate::toolkits::DelegatedAuthorizationRequirement;
use crate::toolkits::families::microsoft_graph_common::{
    GRAPH_ORIGIN, RequirementError, TokenLookupError, authorization_requirement, graph_token_keys,
    lookup_access_token,
};

const LOGIN_HOST: &str = "login.microsoftonline.com";
const MAX_TEXT_BYTES: usize = 8 * 1_024;
const MAX_SELECTED_TOOLS: usize = 1_024;

/// Why a Teams toolkit cannot be built.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum TeamsBuildError {
    InvalidConfiguration,
    ResourceExhausted,
    UnsupportedSelection,
    InvalidDefinition,
}

pub(crate) struct TeamsToolkitConfig {
    pub(super) selected_tools: Vec<Box<str>>,
    pub(super) access_token: Option<Zeroizing<String>>,
    pub(super) requirement: DelegatedAuthorizationRequirement,
}

impl TeamsToolkitConfig {
    pub(crate) fn parse(
        toolkit_name: &str,
        settings: &Map<String, Value>,
        delegated_tokens: &Map<String, Value>,
    ) -> Result<Self, TeamsBuildError> {
        let credential = settings
            .get("teams_configuration")
            .and_then(Value::as_object)
            .ok_or(TeamsBuildError::InvalidConfiguration)?;
        let endpoint = optional_text(credential, "oauth_discovery_endpoint")?
            .ok_or(TeamsBuildError::InvalidConfiguration)?;
        let authority = canonical_authority(endpoint)?;
        let keys = graph_token_keys(
            optional_text(credential, "configuration_uuid")?,
            endpoint,
            &authority,
        );
        let access_token =
            lookup_access_token(delegated_tokens, &keys).map_err(|error| match error {
                TokenLookupError::TooLarge => TeamsBuildError::ResourceExhausted,
                TokenLookupError::Invalid => TeamsBuildError::InvalidConfiguration,
            })?;
        let requirement = authorization_requirement(
            toolkit_name,
            "teams",
            GRAPH_ORIGIN.to_owned(),
            &authority,
            credential,
        )
        .map_err(|error| match error {
            RequirementError::TooLarge => TeamsBuildError::ResourceExhausted,
            RequirementError::Invalid => TeamsBuildError::InvalidConfiguration,
        })?;
        Ok(Self {
            selected_tools: selected_tools(settings)?,
            access_token,
            requirement,
        })
    }

    pub(crate) fn with_toolkit_id(mut self, id: Option<elitea_object_ids::ToolkitId>) -> Self {
        self.requirement = self.requirement.with_toolkit_id(id);
        self
    }
}

fn canonical_authority(endpoint: &str) -> Result<String, TeamsBuildError> {
    let url = Url::parse(endpoint).map_err(|_| TeamsBuildError::InvalidConfiguration)?;
    let plain = !endpoint.contains(['\\', '%'])
        && url.scheme() == "https"
        && url.host_str() == Some(LOGIN_HOST)
        && url.username().is_empty()
        && url.password().is_none()
        && url.port().is_none()
        && url.query().is_none()
        && url.fragment().is_none();
    if plain {
        Ok(url.as_str().trim_end_matches('/').to_owned())
    } else {
        Err(TeamsBuildError::InvalidConfiguration)
    }
}

fn selected_tools(settings: &Map<String, Value>) -> Result<Vec<Box<str>>, TeamsBuildError> {
    let values = match settings.get("selected_tools") {
        None | Some(Value::Null) => return Ok(Vec::new()),
        Some(Value::Array(values)) => values,
        Some(_) => return Err(TeamsBuildError::InvalidConfiguration),
    };
    if values.len() > MAX_SELECTED_TOOLS {
        return Err(TeamsBuildError::ResourceExhausted);
    }
    values
        .iter()
        .map(|value| {
            value
                .as_str()
                .map(Into::into)
                .ok_or(TeamsBuildError::InvalidConfiguration)
        })
        .collect()
}

fn optional_text<'a>(
    object: &'a Map<String, Value>,
    name: &str,
) -> Result<Option<&'a str>, TeamsBuildError> {
    match object.get(name) {
        None | Some(Value::Null) => Ok(None),
        Some(Value::String(value)) if value.trim().is_empty() => Ok(None),
        Some(Value::String(value)) if value.len() > MAX_TEXT_BYTES => {
            Err(TeamsBuildError::ResourceExhausted)
        }
        Some(Value::String(value)) if !value.chars().any(char::is_control) => Ok(Some(value)),
        Some(_) => Err(TeamsBuildError::InvalidConfiguration),
    }
}
