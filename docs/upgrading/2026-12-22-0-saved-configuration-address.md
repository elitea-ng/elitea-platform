# Saved configurations and model providers ask for their values again at a new address

What changed: a saved credential value belongs to the address it was entered for. This rule holds for saved configurations and for model providers, in a project and platform-wide. A save that changes the address, host, region, location, certificate check or type and keeps a saved value is refused with status 400 and the code `secret_reentry_required`. The answer names the field. A create that names a value saved for another configuration, and a connection test of a new address with a saved value, are refused in the same way. An update of a platform provider that leaves the key out keeps the key while the address stays the same. References to named project secrets in a project configuration work as before. A provider with workload identity has no key, so nothing changes for it.

Who is affected: people who edit credentials and model providers, and API clients that update or copy them.

What to do: send the credential values in the same save as the new address.
