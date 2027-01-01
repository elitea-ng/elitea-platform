# The switch of the web app has its knob inside the track (#3089)

**What changed.** The track of a switch is higher, and the knob lies on it with no shadow. The box around the switch keeps its
size. No token of the brand pack changes, but a disabled switch reads other tokens:

| Part of a disabled switch | Before | After |
| --- | --- | --- |
| knob, switch off | `background.switch.disabled.off.thumb` | `background.switch.default.off.thumb` |
| knob, switch on | `background.switch.disabled.on.thumb` | `background.switch.default.on.thumb` |
| track | `background.switch.default.off.track` or `background.switch.default.on.track`, at full strength | the same token, at 45 % |

The track has `shape.radiusPill` in place of a fixed 7 px.

**Who is affected.** Each deployment sees the new form. A brand pack that states its own
`background.switch.disabled.off.thumb` or `background.switch.disabled.on.thumb` no longer changes the knob. No other part of
the app reads these two tokens.

**What to do.** Nothing for the default brand. If your brand pack states its own switch colours, look at a switch that is on,
off and disabled, in both themes. The knob of a switch that a person can change needs a contrast of 3:1 to the track: state `background.switch.default.*.thumb` and
`background.switch.default.*.track`.
