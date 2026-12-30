---
date: 2026-12-30
---
## Publishing a skill keeps its files and run settings

When you publish a skill version, the published version now keeps the package files, the front matter, the run settings (for example **Ignore project context**) and the icon of the version. **Add to Agent** copies all of them into your project. Before this change, a published version and its copy had no files, and the run settings were off.

Skills that you published before this change stay without files in the catalog. To repair one, select **Unpublish**, then publish the version again. Copies that people already made with **Add to Agent** stay as they are. To get the files, remove the copy from the agent, delete it, and add the skill from the catalog again.

If a stored file of the version is missing, or the package is over the limits (500 files, 30 MB), Publish stops and says why. It no longer publishes a version without its files. The JSON fork export of a skill now includes the front matter and the run settings. Package files travel in the ZIP export.
