# Exports follow the toolkit settings schema

What changed: an exported agent, pipeline or toolkit keeps the toolkit settings that the toolkit type declares as ordinary values, and references to saved configurations and vault secrets. The mark `{{secret.withheld_on_export}}` stands in the place of each other value. The agent read and the published agent detail use the same rule for the settings of an attached toolkit.

An import and a fork leave out the marked values. The answer sets `needs_connection` on the toolkit and names the fields in `dropped_settings`. The import summary in the web client shows these names. Files from older releases import as before. A toolkit save refuses the mark with status 400 and the code `withheld_value`, and names the field. An export answers an error when the settings schemas cannot be read.

Who is affected: people who move agents, pipelines or toolkits with an export file, and API clients that read toolkit settings from an export or from an agent read.

What to do: after an import, open each toolkit that the summary names and enter the fields. An API client must not send the mark back as a value.
