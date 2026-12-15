# Web and desktop: a missing image mode is allowlist (#3758)

**What changed.** The web application, and the desktop app that renders it,
now load images from other sites in an answer only when the platform settings
say `markdown_image_mode: open` explicitly. A missing, null or unknown mode, a
settings read that fails, and the time before the first read completes all
mean `allowlist` with no listed hosts: an image from another site shows as a
link that needs a click. Before, a response without the key was read as
`open`.

**Who is affected.** A deployment whose server is older than the setting
(#2658) or answers without `markdown_image_mode` now shows outside images as
links until the server is upgraded. A current server always sends the key, so
nothing changes there: an upgraded deployment that never saved the setting
still answers `open`. The mobile app never loads remote images and is not
affected. No server, database or nginx change.

The rule applies inside the signed-in app, which provides the policy; markdown
rendered with no policy provider (stories, tests) loads every image. The
OpenAPI description of `markdown_image_mode` still says only that an unknown
value reads as `allowlist`; it is a contract text and is updated in a separate
contract change.
