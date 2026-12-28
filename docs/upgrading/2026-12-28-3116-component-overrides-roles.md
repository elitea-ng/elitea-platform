# The component styles of the web theme read colour roles (#3116, ADR-0062)

**What changed.** The styles that the web theme gives to its components (buttons, chips, fields, menus, tables, dialogs)
read the colour roles in place of the previous ids. The default pack colours stay the same in both schemes. The change
applies to each page of the app, the console, the desktop app and the brand preview.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.text` | `text.secondary` | labels of the secondary buttons and icon buttons, labels of the tertiary buttons on hover, text in fields and selects, dialog titles, badges, outlined chips |
| `role.textMuted` | `text.primary` | table heads, field labels, the top bar, labels of the round icon button and of pressed buttons |
| `role.border` | `border.lines` | the frame of menus, lists, dialogs, table heads and the button with an icon and a label, the edge of side panels, the edge of pressed buttons, the line below a disabled select |
| `role.primary` | `primary.main` | the fill of a primary chip, the progress ring in a button |
| `role.success`, `role.warning` | `success.main`, `warning.main` | the fill of filled alerts and chips |
| `role.dangerFill`, `role.onDangerFill` | `error.main`, `error.contrastText` | the fill of filled error alerts and chips, and the label on it |

The previous ids still paint the screens that read them, and the three heading text styles keep `text.secondary`.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the
components above now follow the role. A deployment that tunes only the previous id keeps that colour: when the role is not
stated, it takes the tuned id through `legacy-roles.json`.

One label can change when no role is stated. If the deployment states `brand.onBrand` and its error fill has the same
colour as its `primary.main`, the label on a filled error alert or chip now takes `brand.onBrand`. Before, it kept
`error.contrastText`.

This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the roles.

- If you state `role.success` or `role.warning`, examine the label on a filled chip or alert of that colour. It reads
  `success.contrastText` or `warning.contrastText`, which have no role on the map. If it is not readable, state that id too.
- If you state `role.primary`, examine the label on a primary chip. It reads `primary.contrastText`. If it is not
  readable, state `brand.onBrand`, or `primary.contrastText` when you do not state `brand.onBrand`.
- To keep a white label on an error fill that has the brand colour, state `role.onDangerFill` with `#FEFEFE`. The
  default `#FFFFFF` does not count as tuned.
- To keep the old colour of a component, state the role with the colour of the previous id. This also changes every other
  screen that reads the role.
