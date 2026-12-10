# Web and desktop: markdown images follow the image host list (#2384, ADR-0058 E3.11b)

**What changed.** The web application, and the desktop app that renders it,
now apply the platform setting **Markdown Image Hosts** (`markdown_images`,
#2658) to every image they render from markdown: in `allowlist` mode an image
loads only from the deployment's own address, a `data:image/` address or a host
on the list, and any other image shows as a link that needs a click. Literal
HTML `<img>` tags, `srcset` and `<picture>` sources follow the same rule. Until
the app has read the setting after sign-in, it loads only same-origin and
`data:` images. The nginx content security policy is unchanged (`img-src`
still allows `https:`); the list is enforced in the client.

**Who is affected.**

- **A fresh install** starts in `allowlist` with no configured hosts (shared
  migration 0351): images from other sites show as links from the first day.
- **An upgraded deployment** has no row of the setting and keeps `open`:
  nothing changes for users until an administrator switches it to `allowlist`.

**What to do.** Before you switch an upgraded deployment to `allowlist`, add
the hosts your users' answers show images from (an internal wiki, a diagram
service) under **Configuration › Markdown Image Hosts**, or those images become
links. Artifact images served through the deployment, or from the object
store's own public host, need no entry. See the content controls page,
"Markdown image hosts".
