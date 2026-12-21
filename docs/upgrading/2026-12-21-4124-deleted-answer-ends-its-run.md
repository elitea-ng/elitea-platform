# Agent runs: a run whose chat answer was deleted now ends (#4124)

What changed: a user or the conversation retention sweep can delete an answer while its run is live. Before, the run stayed `RUNNING`, and `elitea-main` refused each terminal frame of it (`output.frame_rejected`, "current agent terminal response message group is unavailable"). The worker sent the frame again on each new claim. Now the delete also asks the run to stop. A terminal frame whose answer is deleted settles the run, writes no message and logs the new code `output.response_missing`. A frame for an answer that belongs to another run, generation or conversation is still refused.

Who is affected: operators who see `output.frame_rejected` followed by `agent_terminal_recovery.output_rejected` repeat for one execution. API clients: a delete request has the same response, and the run behind the deleted answer now ends as `CANCELLED`.

What to do: nothing. There is no migration and no setting. Only `elitea-main` changes, and it works with the current and the previous worker. While old and new replicas run together, a delete that an old replica serves can still leave a run open. A new replica settles that run, and runs that were already open, when the worker next sends the terminal frame.
