---
date: 2026-12-25
---

## A Code node on Node.js says which import was refused

When a JavaScript or TypeScript Code node runs on the optional native Node.js runtime and its code has an import that the runtime does not support, the message of the run now names that import and says what to write instead. A package that is written without its source, or with two different versions, has its own message that names the package. Before, both gave a general message about dependency preparation.
