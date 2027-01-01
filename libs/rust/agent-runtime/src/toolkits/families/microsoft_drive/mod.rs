//! The files of a Microsoft drive, once for every toolkit that works on one:
//! the document libraries of a `SharePoint` site, and the `OneDrive` of a person.
//!
//! A family says which drives its toolkit may use ([`files::DriveSpace`]).
//! The tools ([`tools`]) take a path a person can read, find the real item
//! in one of those drives ([`files`]), and read it ([`reads`], [`text`]) or
//! change it ([`changes`]). [`wire`] is the call to Graph and [`transfer`] the bytes of
//! a file.

pub(in crate::toolkits) mod changes;
pub(in crate::toolkits) mod files;
pub(in crate::toolkits) mod reads;
pub(in crate::toolkits) mod text;
pub(in crate::toolkits) mod tools;
pub(in crate::toolkits) mod transfer;
pub(in crate::toolkits) mod wire;
