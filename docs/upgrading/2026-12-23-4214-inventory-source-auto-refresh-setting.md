# Inventory sources have an auto-refresh setting, off by default

What changed: the Scope dialog of an Inventory source has a switch, "Keep the graph up to date with the branch", and a field for the minimum minutes between runs. They are saved in the Inventory toolkit's `source_configs`, by source toolkit id, as `auto_refresh` (the JSON value `true`) and `min_interval_minutes`. Every source row also shows the commit and time of its last completed run, read with `get_index_status`. There is no migration and no API change. Every existing source stays off.

Who is affected: nobody has to act. A saved source that never had the setting behaves exactly as before. A client that writes `source_configs` itself must keep the two new keys and the two notes the refresh job writes (`auto_refresh_reason`, `auto_refresh_checked_at`) when it saves a toolkit; the web app does.

What to do: nothing. Turn the switch on per source only when you want that source to follow its branch, once the refresh job of issue 4213 is running and its cost has been measured (issue 4215).
