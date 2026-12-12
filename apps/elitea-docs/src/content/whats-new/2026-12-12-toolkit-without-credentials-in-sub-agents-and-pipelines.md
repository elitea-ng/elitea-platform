---
date: 2026-12-12
---
## A toolkit with no credential no longer stops sub-agents and pipelines

A toolkit saved without its credential, such as a Jira toolkit with none selected, used to end the run with "The runtime operation failed." This happened when an agent called another agent that had the toolkit, and in pipelines. Now the other agent, and a pipeline's Agent and LLM nodes, run without the toolkit, and the "Some tools were not available in this reply" notice names it. A pipeline Toolkit node on such a toolkit stops the pipeline before any node runs. It says its selected tool cannot run. A tool run from the toolkit page now says the credential is missing. Select a credential in the toolkit to use its tools again.
