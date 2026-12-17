# Markdown images: a deployment that never saved the setting is allowlist (#3938)

**What changed.** The server now answers `markdown_image_mode: allowlist` for
a deployment that has never saved **Configuration › Markdown Image Hosts**
(`markdown_images` in `centry.platform_config`). Until now it answered `open`
for such a deployment, so the web and desktop apps loaded images from any host
in answers, while the documentation and the client's own rule (#3758) said
those images show as links. A new install was already `allowlist` (shared
migration 0351); an upgraded install is now the same.

**Who is affected.** Every deployment upgraded from a release before the
setting existed, unless an administrator saved the section since:

- **Never saved:** after this upgrade, an image in an answer, a message, tool
  output or a DeepWiki page loads only from this deployment's own address, the
  object store's public host when artifacts use presigned links, and
  `data:image/` addresses. An image from any other host shows as a link that
  opens after a click.
- **Saved `allowlist`:** no change.
- **Saved `open`:** no change. A saved value always wins.

The mobile app never loads remote images in answers and is not affected.

**What to do.** If your users rely on images from known outside hosts, open
**Configuration › Markdown Image Hosts** and either list those hosts
(`images.example.com`, `*.cdn.example.com`) or, if you accept the risk, set
the mode to `open`. Because the starting point is now `allowlist` with no
hosts, the first save that adds a host or switches to `open` raises the
`platform.control_disabled` security signal (`change:markdown_images_widened`),
like any later widening.

**No migration.** The change is in the server's default;
no row is written, so the section still reads as "never saved" until an
administrator saves it. A database that cannot be read still answers
`allowlist`, as before.

The OpenAPI description of `markdown_image_mode` still says a deployment that
never saved the setting is `open`; that is contract text and is corrected in a
separate contract change.
