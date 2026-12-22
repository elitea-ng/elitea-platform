# Credential governance gets a stored runtime mode (Off, Audit only, Enforce)

What changed: shared migration 0404 adds three tables: the mode state, its history, and the would-deny records. It also adds two permissions, `models.credential_governance.mode.manage` and `models.credential_governance.mode.approve`. Both go to `super_admin` and `admin` in administration mode. There is no tenant migration.

With the flag `ELITEA_ENTERPRISE_CREDENTIAL_GOVERNANCE_ENABLED` on, Main reads a stored mode before each new run. The mode is Off, Audit only or Enforce. Three new optional variables set it at boot: `ELITEA_CREDENTIAL_GOVERNANCE_MODE`, `ELITEA_CREDENTIAL_GOVERNANCE_BOOT_GENERATION` and `ELITEA_CREDENTIAL_GOVERNANCE_MODE_LOCK`. With the flag off, nothing changes and no mode is read.

Who is affected: operators who run with the flag on.

What to do: nothing. With none of the new variables set, a deployment that has governed runs, or that has no mode yet, boots as Enforce, as before. To start in a lower mode, set `ELITEA_CREDENTIAL_GOVERNANCE_MODE` and raise `ELITEA_CREDENTIAL_GOVERNANCE_BOOT_GENERATION` above every earlier value. A mode variable without a raised generation is ignored and logged. A value that is not `off`, `audit` or `enforce` refuses boot. This release adds no route to change the mode: a later release adds it.
