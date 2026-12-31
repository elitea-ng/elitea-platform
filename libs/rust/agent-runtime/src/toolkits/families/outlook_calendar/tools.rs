//! The nine Calendar tools, and which part of the family answers each.

use std::sync::Arc;

use async_trait::async_trait;
use chrono::Utc;
use serde_json::Value;

use super::catalogue::tool_args_schema;
use super::reads::Calendar;
use super::times::Zone;
use crate::toolkits::families::microsoft_delegated::arguments::Arguments;
use crate::toolkits::families::microsoft_delegated::config::DelegatedToolkitConfig;
use crate::toolkits::families::microsoft_delegated::graph::GraphAccount;
use crate::toolkits::families::microsoft_delegated::toolset::{
    DelegatedToolsetError, Failure, Family, MaterializedDelegatedToolset, Service, ToolSpec, build,
};
use crate::toolkits::policy::ToolAdmissionPolicy;

const TOOLS: &[ToolSpec] = &[
    ToolSpec {
        name: "list_calendars",
        effect: false,
        action: "list the calendars",
        description: "List the calendars of the account, with the ID of each. Needed only to work in a calendar that is not the main one",
    },
    ToolSpec {
        name: "list_events",
        effect: false,
        action: "list the events",
        description: "List the events between two times, in the order they start. A repeating event is there once for each time it takes place. Times are in the time zone of the person who runs the agent, or in time_zone. For one day, give the next day as end",
    },
    ToolSpec {
        name: "get_event",
        effect: false,
        action: "read the event",
        description: "Get one event by its ID: times, place, link to join, attendees with their answers, and the text as plain text, capped at 8000 characters by default (max_body_chars)",
    },
    ToolSpec {
        name: "search_events",
        effect: false,
        action: "search the events",
        description: "Find events by words in the title, the place, the start of the text, the organizer or the attendees, from 30 days ago to 180 days ahead unless start and end say otherwise. Every word must be found. Each time a repeating event takes place is one result",
    },
    ToolSpec {
        name: "find_free_time",
        effect: false,
        action: "find free time",
        description: "Find when the person is free, and other people of the organization too when attendees names them. Looks at 09:00 to 17:00 of working days unless day_start, day_end and include_weekends say otherwise. Tentative events count as busy. not_checked names the people whose time could not be read",
    },
    ToolSpec {
        name: "create_event",
        effect: true,
        action: "create the event",
        description: "Create an event. Microsoft sends an invitation to each attendee at once. For an event of whole days, end is the day after the last day",
    },
    ToolSpec {
        name: "update_event",
        effect: true,
        action: "update the event",
        description: "Change an event that the person organizes: title, time, place, text or attendees. What is not given stays. Microsoft tells the attendees. The ID of one occurrence changes only that occurrence; series_id changes all of them",
    },
    ToolSpec {
        name: "respond_to_event",
        effect: true,
        action: "answer the invitation",
        description: "Accept, tentatively accept or decline an invitation, with an optional comment to the organizer",
    },
    ToolSpec {
        name: "cancel_event",
        effect: true,
        action: "cancel the event",
        description: "Cancel an event that the person organizes, and tell the attendees. The ID of one occurrence cancels only that occurrence; series_id cancels all of them. To leave an event of another person, use respond_to_event with decline",
    },
];

const FAMILY: Family = Family {
    toolkit_type: "outlook_calendar",
    tools: TOOLS,
    schema: tool_args_schema,
};

/// Every tool this family serves; none needs the run's file store.
pub(crate) fn tool_catalog() -> Vec<(&'static str, bool)> {
    TOOLS.iter().map(|tool| (tool.name, false)).collect()
}

#[cfg(test)]
pub(in crate::toolkits) fn served_tool_names() -> Vec<String> {
    TOOLS.iter().map(|tool| tool.name.to_owned()).collect()
}

/// The zone of the person who runs the agent, which the run carries for its
/// date.
fn run_zone(policy: &ToolAdmissionPolicy) -> Zone {
    Zone::of_run(
        policy
            .content_controls()
            .run_clock()
            .map(crate::run_clock::RunClock::zone),
    )
}

pub(crate) fn build_outlook_calendar_toolset(
    toolkit_name: &str,
    config: DelegatedToolkitConfig,
    policy: &Arc<ToolAdmissionPolicy>,
) -> Result<MaterializedDelegatedToolset, DelegatedToolsetError> {
    let zone = run_zone(policy);
    build(&FAMILY, toolkit_name, config, policy, |account| {
        Ok(Arc::new(Calendar::new(
            GraphAccount::new(account)?,
            zone,
            Utc::now,
        )))
    })
}

/// The toolset over a mocked Graph and a fixed clock.
#[cfg(test)]
pub(in crate::toolkits) fn test_build(
    config: DelegatedToolkitConfig,
    policy: &Arc<ToolAdmissionPolicy>,
    transport: Arc<dyn crate::toolkits::families::microsoft_graph_common::GraphTransport>,
    now: fn() -> chrono::DateTime<Utc>,
) -> Result<MaterializedDelegatedToolset, DelegatedToolsetError> {
    let zone = run_zone(policy);
    build(&FAMILY, "calendar", config, policy, |account| {
        Ok(Arc::new(Calendar::new(
            GraphAccount::with_transport(account, transport),
            zone,
            now,
        )))
    })
}

#[async_trait]
impl Service for Calendar {
    async fn call(&self, tool: &'static str, arguments: &Arguments) -> Result<Value, Failure> {
        match tool {
            "list_calendars" => self.list_calendars(arguments).await,
            "list_events" => self.list_events(arguments).await,
            "get_event" => self.get_event(arguments).await,
            "search_events" => self.search_events(arguments).await,
            "find_free_time" => self.find_free_time(arguments).await,
            "create_event" => self.create_event(arguments).await,
            "update_event" => self.update_event(arguments).await,
            "respond_to_event" => self.respond_to_event(arguments).await,
            "cancel_event" => self.cancel_event(arguments).await,
            _ => Err(Failure::Input("the tool is not served".to_owned())),
        }
    }
}
