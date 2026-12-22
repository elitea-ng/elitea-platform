# A refused terminal is abandoned after ten deliveries, and a bad ask_user call is retried by the model

What changed: when elitea-main refuses the terminal output of an agent command with an answer that is not retryable, the worker used to redeliver the command about once a minute for ever (#3945). It now abandons the command on the tenth delivery: it writes one `agent_delivery.terminal_abandoned` error line with the run's support reference, adds one to the new counter `elitea_worker_terminal_recoveries_abandoned_total`, and dead-letters the delivery with the reason `agent_delivery.terminal_abandoned`. A temporary failure (elitea-main unreachable, a restarting database) is retryable and never counts toward the ten. Separately, an `ask_user` call whose arguments cannot be read no longer ends the turn as "The runtime operation failed." (#3944): the model receives a tool error that names the expected arguments and can send the call again, within the turn's step limit.

Who is affected: operators who read the worker metrics or the dead-letter bucket `ELITEA_RT_V1_DEADLETTER`. Nothing changes in the API or in a stored agent.

What to do: nothing. If you alert on dead-letter records, expect the new reason; the runbook entry for `EliteaRuntimeCommandDeadLettered` describes it. The new counter is listed in the deployment configuration guide.
