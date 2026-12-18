# Agents: an avatar pack with no slot is "no avatar chosen" (#4110)

**What changed.** A version write (`PUT`/`POST .../elitea_core/version/prompt_lib/...`,
the application create's initial version) and an import (`import_wizard`,
`team_import`, Marketplace install) accept an `avatar_pack` that has the
`elitea.avatar_pack/v1` schema and no slot (`"slots": {}`, or no `slots` key).
Before, it was refused with 400 `avatar_pack_invalid` ("the avatar pack needs a
still").

- A version write treats it as if `avatar_pack` were absent: the stored pack
  and `meta.icon_meta` are left as they are. Send `null` to remove a pack.
- An import stores no pack for that version.
- A pack that names any slot still needs a `still`, and is refused as before
  when it has none.

**Why.** The agent editor sent such a pack on every save of an agent whose
still is a drawn default (`default:<name>`: a blueprint import, a hired
sub-agent), so those agents could not be saved at all. The editor now sends the
default still. The server accepts the empty pack too, so an editor page opened
before the upgrade can still save.

**Stored data.** No repair is needed and none runs. The save and import paths
have always refused a pack with no still, so no stored version holds an empty
pack; the affected agents hold a valid `default:<name>` pack, which the fixed
editor saves unchanged.

**Action.** None. Reload open agent editor pages after the upgrade to get the
fixed editor.
