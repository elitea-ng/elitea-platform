# Notification stream caps are settings (#4859, ADR-0076)

**What changed.** The most notification streams one elitea-main pod keeps open (64) and the most one person may hold on one pod (4) were written into the source. They are now settings: `notifications.sse.maxStreams` and `notifications.sse.maxStreamsPerUser` in the chart, `ELITEA_NOTIFICATION_SSE_MAX_STREAMS` and `ELITEA_NOTIFICATION_SSE_MAX_PER_USER` in the environment. The defaults are the old numbers, so nothing changes until you set them. A per-person cap above the pod cap, a zero, a negative number or text is refused at render time by the chart, and at start by elitea-main with a message that names the setting.

**Who is affected.** Operators of installations with more than a few hundred people on a pod: a pod past 64 streams refuses new ones with `429`. The browser tries again up to 4 times with growing waits, then gives up on that stream until the browser comes back online or the tab becomes visible again; it then tries once more from the start. The cap is per pod, so a cluster admits the number times its replicas.

**What to do.** Nothing, unless you saw notification streams refused. Then raise `notifications.sse.maxStreams` in your values (a pod holds a stream for a connection and a goroutine, a few kilobytes).
