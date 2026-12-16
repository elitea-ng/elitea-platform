# Inventory: a source id as a digit string, and line-separated scope patterns (#3901)

**What changed.**

- elitea-main's Inventory facade reads `parameters.toolkit_id` (and the
  invoking toolkit's `application_id`) of `run_ingestion`, `delta_update` and
  `remove_source_entities` as a row id given as a JSON number OR a string of
  ASCII digits with no leading zero (`12` or `"12"`). Anything else is refused as before, with the
  same 400. The web app now sends the number.
- The Inventory engine splits a source's `file_patterns` and
  `exclude_patterns` (a string, or each item of a list) on line breaks as well
  as on commas, trims each
  pattern and drops empty ones. Before, a scope saved one glob per line reached
  the file selector as one glob containing a line break and selected no files.

**Who is affected.** Deployments on 7.12.0, where Run ingestion and its
estimate answered 400 for every source; agents and API clients that named a
source with a string id; and any `source_configs` entry whose patterns are
separated by line breaks. Such a scope now selects files on its next run, which
may read much more than the runs before it did: check the estimate first.

**What to do.** Nothing. Upgrade elitea-main, the web app and the Inventory
engine together; an older engine still treats line-separated patterns as one.
