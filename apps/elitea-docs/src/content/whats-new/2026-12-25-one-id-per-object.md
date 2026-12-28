---
date: 2026-12-25
---
## One id per object in the API

An object in the API now has one id, and its name is `id`. The second fields with the same value, such as `uuid` of a chat or `uid` of a message, are gone. A request does not repeat an id that is already in its address, and the lists of projects and of platform secrets need no placeholder id in the address. Nothing changes in the apps. Scripts that read `uuid` must read `id`. See [Object ids and client contract 2.0](/reference/object-ids).
