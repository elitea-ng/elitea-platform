//! Microsoft Teams (#2259): the teams, channels and chats of the signed-in
//! person, through Microsoft Graph.
//!
//! Seven tools: five read, two send. The toolkit acts as the person who signed
//! in with the `teams` credential (`microsoft_delegated`); it has no app-only
//! mode.
//!
//! * `catalogue` is the type's entry in Main's catalogue, and the argument
//!   schemas the tools are given with.
//! * `text` turns message HTML into plain text, a message and its mentions
//!   into the body Graph takes, and reads Graph's times.
//! * `client` makes the Graph calls. A send is one request: an unclear answer
//!   is reported as unclear and is never sent again.
//! * `tools` lists the tools and hands a call to the client.
//!
//! Ported from `elitea_sdk/tools/teams` of `EliteaAI/elitea-sdk`, commit
//! 12b25085.

pub(crate) mod catalogue;
pub(in crate::toolkits) mod client;
pub(in crate::toolkits) mod send_once;
pub(in crate::toolkits) mod text;
pub(crate) mod tools;
