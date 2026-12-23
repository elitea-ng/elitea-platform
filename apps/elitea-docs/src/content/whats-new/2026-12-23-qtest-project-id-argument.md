---
date: 2026-12-23
---

## QTest: pick the project of a call

Every QTest tool now takes an optional **project id** to run one call in another project of the same QTest. Leave it empty to use the toolkit's project. **Update test run status** also accepts a decimal version name such as `2.0` as the test case version, and looks up its id. See [QTest toolkit](/integrations/toolkits/qtest_toolkit#using-another-project).
