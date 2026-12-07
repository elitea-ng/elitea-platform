# OCSF export: `resource.cap_reached` is a Detection Finding by class (#3316, ADR-0058)

**What changes.**

- The OCSF class table now places `resource.cap_reached` in Detection
  Finding (2004), next to `resource.breaker_tripped`, instead of API Activity
  (6003). A run cap stop is a decision Elitea made (the wall cap at the lease
  renewal that cancels the run, the spend cap in elitea-main's routine, the
  worker's own cap in the run's settled output), not a refused call, so it
  has no caller address or operation to name.
- The exported events do not change: until now such a signal could not fill
  `api` and `src_endpoint` and was already exported as a Detection Finding by
  the rule for an absent required attribute. The reference pages (OCSF
  classes, security signal types) now state the class.

**Who is affected.** Deployments that export security signals in their OCSF
form and wrote SIEM rules from the earlier class table, which named 6003 for
this type.

**What to do.** Nothing for the export itself. If a SIEM rule selects run cap
stops by `class_uid = 6003`, select them by `class_uid = 2004` and
`finding_info.types` containing `resource.cap_reached`, which is what the
export has sent all along.
