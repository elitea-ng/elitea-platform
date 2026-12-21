# OCSF 1.1.0, vendored for the security signal export

`schema.json` is part of the OCSF 1.1.0 schema. The security signal export of
ADR-0058 (decision 1, "OCSF"; issue #2627) is checked against it. It is
generated data: it was exported from the public OCSF schema server and pruned
by `prune.mjs`, never written by hand. Review a change to it against its
recorded source, not line by line.

| | |
| --- | --- |
| Source | `https://schema.ocsf.io/1.1.0/export/schema` (the server's own JSON shape, not JSON Schema) |
| Version | `1.1.0` (the export's `version`; `https://schema.ocsf.io/api/1.1.0/version` answers the same) |
| Exported | 2026-12-03; Authorize Session (3003) added 2026-12-20 from a new export |
| Export SHA-256 | `664dce9fe1882409b68ad9d15d8b42f138ceff310d9942557b70bb81cab70449` (1,313,538 bytes) |
| `schema.json` SHA-256 | `f3fc6701b48b90574df26241622c629eed6b6ffc33ee0631758f647f917c173b` |
| Licence | Apache-2.0, `https://github.com/ocsf/ocsf-schema` (tag `v1.1.0`). The upstream `NOTICE` is copied beside this file, byte for byte, and the repository's root `NOTICE` names this directory. |

## Pruning

`prune.mjs` makes `schema.json` from the export. It keeps:

- the export's `version` and its scalar `types`;
- the seven classes of the class table: Detection Finding (2004),
  Authentication (3002), Authorize Session (3003), Entity Management (3004),
  User Access Management (3005), Network Activity (4001) and API Activity
  (6003);
- every object those classes reach, at any depth (70 of 106).

It drops the base event, the dictionary, the other classes and objects, and
every `description` and `references` text. It also drops each attribute that
a profile adds (an attribute whose `profile` is set, such as `cloud` or
`datetime`): the security signal export applies no profile. The server's own no-profile
export (`?profiles=`) is not used, because it also drops the core attributes
whose `profile` is null, and one of them is `api`, a required attribute of
API Activity. Everything else is the export's, unchanged.

To reproduce it, from the repository root:

```bash
curl -sS -o /tmp/ocsf-1.1.0.json 'https://schema.ocsf.io/1.1.0/export/schema'
shasum -a 256 /tmp/ocsf-1.1.0.json      # the export SHA-256 above
node libs/jsonschema/audit/v1/ocsf/1.1.0/prune.mjs /tmp/ocsf-1.1.0.json
git diff --exit-code libs/jsonschema/audit/v1/ocsf/1.1.0/schema.json
```

The server may change its export over time, for example its descriptions. A
new digest of the export with the same `schema.json` is not a change.

## What the tests check

`services/elitea-main/internal/securitysignal/ocsf` reads this file. The
export does not hold every OCSF constraint, so the tests check only these:

- each class of the class table exists, with its caption, its category and
  its required attributes;
- an event has every required attribute of its class, and each object in it
  has every required attribute of its object;
- an event sets no attribute outside its class, and an object sets none
  outside its object. The exception is the generic `object`, the type of
  `unmapped`, which holds anything;
- the `at_least_one` and `just_one` constraints of a class or an object hold;
- each value has its attribute's type (string, integer, float, boolean,
  object or array), with a derived type such as `timestamp_t` resolved to its
  base type;
- an enum value (`activity_id`, `severity_id`, `status_id`,
  `confidence_id`, ...) is one of the enum's values.

These checks are not made: the regular expressions of the derived string
types, `sibling` consistency (`severity` against `severity_id`), deprecation,
and the constraints the server does not export.

## Moving the version

The version is one constant, `securitysignal.OCSFVersion`. Moving it is a
contract change with an upgrade note, never a patch release (ADR-0058). Add
the new version in a directory of its own, next to this one, and change the
constant and the test's path in the same change.
