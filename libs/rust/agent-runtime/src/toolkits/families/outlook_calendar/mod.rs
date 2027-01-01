//! The `outlook_calendar` toolkit family: the calendar of the signed-in
//! person, or of a shared mailbox they may open, through Microsoft Graph. It
//! uses the Outlook credential with a calendar permission.
//!
//! Times: a time without an offset is a local time in the `time_zone` of the
//! call, else in the zone of the person who runs the agent, else UTC. Every
//! answer names the zone, and every time in it has its offset. Repeating
//! events are read through the calendar view, which gives each occurrence.
//!
//! There is no upstream SDK toolkit for a calendar: the tools, their
//! arguments and their answers are this platform's.

pub(in crate::toolkits) mod catalogue;
pub(in crate::toolkits) mod changes;
pub(in crate::toolkits) mod free_time;
pub(in crate::toolkits) mod reads;
pub(in crate::toolkits) mod times;
pub(in crate::toolkits) mod tools;
