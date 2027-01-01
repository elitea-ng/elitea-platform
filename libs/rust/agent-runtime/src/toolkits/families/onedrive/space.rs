//! The one drive this toolkit changes: the person's own.

use async_trait::async_trait;
use reqwest::Url;
use tokio::sync::OnceCell;

use crate::toolkits::families::microsoft_drive::files::{DriveSpace, Place};
use crate::toolkits::families::microsoft_drive::wire::{
    DriveError, DriveErrorCode, GraphWire, graph_url, no_own_drive, required_json_text, set_query,
};

const MAX_DRIVE_ID_BYTES: usize = 4 * 1_024;
const MAX_ADDRESS_BYTES: usize = 16 * 1_024;

pub(super) struct OwnDrive {
    wire: GraphWire,
    id: OnceCell<String>,
}

impl OwnDrive {
    pub(super) fn new(wire: GraphWire) -> Self {
        Self {
            wire,
            id: OnceCell::new(),
        }
    }

    async fn find_id(&self) -> Result<String, DriveError> {
        let mut url = graph_url(&["me", "drive"])?;
        set_query(&mut url, &[("$select", "id,webUrl")]);
        let drive = self.wire.get_json(url).await.map_err(|error| {
            if error.code() == DriveErrorCode::NotFound {
                no_own_drive()
            } else {
                error
            }
        })?;
        // The drive's own address names the organization, and only its hosts
        // give and take the bytes of a file.
        let address = required_json_text(&drive, "webUrl", MAX_ADDRESS_BYTES)?;
        if let Some(host) = Url::parse(address).ok().as_ref().and_then(Url::host_str) {
            self.wire.trust_tenant_of(host);
        }
        Ok(required_json_text(&drive, "id", MAX_DRIVE_ID_BYTES)?.to_owned())
    }
}

#[async_trait]
impl DriveSpace for OwnDrive {
    fn wire(&self) -> &GraphWire {
        &self.wire
    }

    fn address_prefix(&self) -> &'static str {
        ""
    }

    async fn places(&self) -> Result<Vec<Place>, DriveError> {
        let id = self.id.get_or_try_init(|| self.find_id()).await?;
        Ok(vec![Place {
            drive_id: id.clone(),
            label: String::new(),
            title: String::new(),
        }])
    }

    fn opens_shared(&self) -> bool {
        true
    }
}
