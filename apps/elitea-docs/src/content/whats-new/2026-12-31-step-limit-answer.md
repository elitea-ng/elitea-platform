---
date: 2026-12-31
---
## A run that reaches its step limit now answers

When an agent, a sub-agent or a pipeline model node has used tools and reaches its last step, that step asks the model for an answer with no tool call. The reply says what was found and what is still missing, instead of the run ending with an error. The model request of that step shows `step_limit_answer` in its trace, and the final message is marked `step_limit_answered`. If the model cannot give an answer, the run ends as before. Runs that continue at the step limit under an unattended grant are not changed. In the web app a note under such an answer says that the agent used all its steps, and tells people who may edit the agent where the limit is set.

A Map inside a loop no longer stops after about 16 rounds: the limit of 1024 children now counts the children that are alive, not the ones that have finished.
