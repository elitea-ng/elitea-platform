# Model list refresh and the duplicate model name warning

Applies to: operators of the LLM gateway.

## What changes

- When a model row, a routing rule or a provider credential row changes, every gateway replica now drops its cached model lists at once. Before, a new row could stay hidden for up to 60 seconds. It uses the credential change event that elitea-main already sends. No new subject and no new NATS permission are needed.
- When two active rows of one project have the same model name, the older row is used, as before. The gateway now logs one warning for each refresh of that project's list. It names the model names and the row ids. The new counter `gateway_model_duplicate_names_total` counts the hidden rows.

## What to do

Nothing is required. If the warning appears, rename or delete one of the two rows. The same name in a project and in the public project is not reported: the project's own row is used.

## Notes

The 60 second cache time stays as the bound when an event is lost. The gateway drops all lists, not one project's, because a published model reaches every project.
