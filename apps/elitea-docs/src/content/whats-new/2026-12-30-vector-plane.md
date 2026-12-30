---
date: 2026-12-30
---
## The vector service reacts faster to a lost pod and to a withdrawn right

Calls from the worker and the engines to the vector service now notice a vector pod that disappeared without closing its connection in about 15 seconds, and use a new connection. A callback token that was minted for a person is now checked again after 5 seconds at most, as worker tokens already were, so a withdrawn right stops working sooner.
