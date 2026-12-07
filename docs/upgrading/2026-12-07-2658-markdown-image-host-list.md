# Markdown image host list; shared migration 0351; client contract 1.98 (#2658, #2385, ADR-0058)

**What changes.**

- A new platform setting, **Configuration › Markdown Image Hosts**
  (`markdown_images`), with `mode` (`allowlist` or `open`) and `hosts` (at
  most 64 entries: an exact host, a host with a port, or `*.domain`, which
  never matches an IP address; no scheme, path or CIDR block). It is a
  platform section: `platform.config.view` reads it and
  `platform.config.manage` (or `runtime.plugins`) saves it; no new
  permission and no grant migration.
- The platform settings route (`GET /api/v2/elitea_core/platform_settings/prompt_lib`)
  answers `markdown_image_mode` and `markdown_image_hosts` (client contract
  1.98, additive). In `allowlist` mode the list also holds the object store's
  public host that presigned artifact links name, when that host is not
  shared by every customer of the cloud. While the setting cannot be read the
  route answers `allowlist`.
- Shared migration 0351 writes `mode: allowlist` with no hosts on a **fresh
  install only** (no real account, no row of the setting). An upgraded
  deployment gets no row and keeps the default `open`: images keep loading
  from every host until an administrator switches the setting.
- Each save writes a `config.changed` audit event with the action
  `config.markdown_images.changed`. A save that switches to `open` or adds a
  host in `allowlist` mode raises `platform.control_disabled` with the new
  weakening kind `markdown_images_widened`. A receiver should accept a kind
  it does not know.
- The mobile app never loads a remote image from markdown (unchanged
  behaviour, now pinned by tests); it does not read the setting.

**What to do.**

- Decide whether to switch an upgraded deployment to `allowlist`. Before you
  do, list the hosts your users' answers show images from, or those images
  show as links. The web client applies the list when story E3.11b ships.
- Roll out elitea-main as usual; the migration runs on start.

**Rollback.** Roll back the elitea-main image. The rows of the setting stay
in `centry.platform_config` and an earlier release ignores them. Migration
0351 needs no down step.
