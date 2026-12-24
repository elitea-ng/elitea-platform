---
date: 2026-12-24
---

## Optional native Node.js for JavaScript and TypeScript Code nodes

On Kubernetes, administrators can now run JavaScript and TypeScript Code nodes on Node.js 26 instead of Deno. It is off by default. Node.js runs the code under its permission model, so the code cannot start processes, load native addons or reach the network. TypeScript runs with the types removed only, so enums, namespaces and JSX are not available. The Deployment guide, Configuration page, lists the setting, the upgrade order and how to go back.
