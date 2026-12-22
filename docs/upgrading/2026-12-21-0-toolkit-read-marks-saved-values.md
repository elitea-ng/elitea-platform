# Toolkit saves keep the saved values by their mark, and a new address asks for them again

What changed: the toolkit read, list and save use the mark of the exports. `{{secret.withheld_on_export}}` stands for a saved credential value: a secret field of the toolkit type, a typed header value, a connection text, and the user part or a key parameter of an address. References to saved configurations and vault secrets stay as they are.

A save that sends the mark back unchanged keeps the saved value of that field. A mark in a field with no saved value is refused with status 400 and the code `withheld_value`.

A save that changes where the toolkit connects (its address, host, port, region, certificate check, saved configuration or type) asks for the saved values again: status 400, code `secret_reentry_required`, with the name of the field. A sealed value of one toolkit cannot be used in another toolkit: a create refuses it, and an import or a fork leaves it out and names the field.

A save that leaves out a setting with a saved value is refused with status 400 and the code `saved_value_missing`, because a save replaces the settings as a whole. To remove the value, send it empty. A `settings` value that is not an object is refused with status 400.

When the schemas of the toolkit types cannot be read, the read marks every typed value, and a save answers status 503.

Who is affected: people who edit toolkits, and API clients that read toolkit settings or copy them into a new toolkit.

What to do: when you change the address of a toolkit, enter its credential values in the same save. An API client that copies a toolkit must send the values itself, or name a project secret.
