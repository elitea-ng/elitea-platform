# Desktop and mobile apps: client contract 2 (#4791)

**What changed.** The desktop and the mobile app accept servers of client contract 2, any minor version of it. They refuse an older and a newer major, and say which side has to move. A build check (`scripts/ci/check-client-contract-major.mjs`) fails when the server and an app name different majors. The server is not changed in this respect: discovery serves `client_contract` of major 2, and the minimum version of a native client is still 2.0.0.

**Who is affected.** People with the desktop or mobile app of 9.0.0 or 9.0.1. Those apps do not connect to a server of 9.x or 10.0.

**What to do.** Tell people to install the app of the new release. Nothing changes on the server, in the chart or in the policy. The minimum version in the native client policy stays as it is: an app that cannot read the server's contract stops before the minimum is checked.
