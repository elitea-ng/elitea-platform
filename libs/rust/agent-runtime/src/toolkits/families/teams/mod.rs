//! Microsoft Teams (#2259): the teams, channels and chats of the signed-in
//! person, through Microsoft Graph.
//!
//! Seven tools: five read, two send. The toolkit acts as the person who signed
//! in with the `teams` credential, with the delegated token of the claim
//! (`microsoft_graph_common`); it has no app-only mode.
//!
//! * `catalogue` is the type's entry in Main's catalogue, and the argument
//!   schemas the tools are given with.
//! * `config` finds the token, or says how the person signs in.
//! * `text` turns message HTML into plain text, a message and its mentions
//!   into the body Graph takes, and reads Graph's times.
//! * `client` makes the Graph calls. A send is one request: an unclear answer
//!   is reported as unclear and is never sent again.
//! * `tools` checks the arguments and calls the client.
//!
//! Ported from `elitea_sdk/tools/teams` of `EliteaAI/elitea-sdk`, commit
//! 12b25085.

pub(crate) mod catalogue;
pub(crate) mod client;
pub(crate) mod config;
mod error;
pub(crate) mod send_once;
pub(crate) mod text;
pub(crate) mod tools;
