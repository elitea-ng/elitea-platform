# Settings for long responses at the edge, and a guide to the trusted proxy list (#4856, ADR-0076)

**What changed.** Two optional chart settings, both empty by default: `main.ingress.streamAnnotations` (annotations added to the standard Ingress, for example the read timeout and buffering of ingress-nginx) and `main.ingress.gateway.timeouts.request` / `.backendRequest` (timeouts on the `HTTPRoute` rule). With neither set, the rendered Ingress and HTTPRoute are the same as before. The deployment guide gains two sections: how `global.trustedProxyCidrs` decides which peers may set the client address (an installation setting with no chart default), and which synchronous routes can wait longer than 100 seconds, for operators whose CDN ends a response that sends no bytes for about that long.

**Who is affected.** Operators behind a CDN or a proxy with a response-idle limit, and operators who have not set `global.trustedProxyCidrs`. A list that is too short gives many people one client address, so they share the per-address login limits.

**What to do.** Read the two new sections of the Helm install guide. If a long synchronous call is cut, set the annotations or timeouts for your controller. Nothing else changes; no value is renamed.
