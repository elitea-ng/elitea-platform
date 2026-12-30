# Elitea AI design system v2

Status: v2 repaints v1 (the mobile redesign, Expo SDK 58 / RN 0.88) in the **Elitea AI brand
guide v3** (LE-03 mark). The colours now come from `BRAND_TOKENS` of `@elitea/client-core/brand`
(`libs/ts/client-core/src/brand/tokens.json`), the one source the web and desktop apps read too;
the structure, type, spacing, motion and branding rules of v1 stand. Where a v1 passage below
still names the pastel palette, the gradient ground or the glossy orb, §1.1–§2 win: brand v3
has no gradients.
Companions: `design-tokens.json` (values; the source for code), `screens.md` (screen layouts).
Inputs: `reference-ui.jpg` (pastel glass assistant UI), the app (then a separate repository) `origin/main` @ 654061a (`src/theme/*`,
`src/constants/theme.ts`, `src/constants/use-palette.ts`, `app.config.ts`,
`docs/design.md`), elitea-platform `origin/main` brand pack
(`apps/elitea-web/src/shared/brand/schema.ts`, `tokens/default.pack.json`,
`services/elitea-main/internal/api/v2/branding/`).

---

## 0. What is wrong today (the starting point)

Read from `origin/main`. These are the issues the redesign has to fix.

| Area | Current state | Guideline problem |
|---|---|---|
| Navigation | One `Stack`. The Conversations header holds a ProjectChip, the bell and the text links "New" and "Settings" (`src/app/(app)/_layout.tsx`). | HIG and M3 both expect top-level destinations in a tab bar or navigation bar. Text links in a nav bar are inconsistent with platform chrome, and there are four header items on a phone. |
| Palette | 8 tokens. Fallback accent `#208AEF` and splash `#208AEF` are the Expo template blue. Pure `#000`/`#fff` grounds. | No product identity. Pure black and white with blue reads as a template. Dark mode has no elevation steps. |
| Icons | `icon.png`, `assets/expo.icon` and the Android adaptive icon (`#E6F4FE`) are template placeholders (TODOs in `app.config.ts`). | Store review: the icon must be final. The iOS 26 layered icon and the Android 13 themed icon are not designed. |
| Type | Ad-hoc `fontSize: 16` and weights in the components. | No Dynamic Type or font-scale ramp, and no text-style mapping. |
| Branding | `usePalette` spreads the pack's `background/text/backgroundElement/border/accent/danger` over the fallback. When the server serves Elitea's product default (`productDefault: true`), Elitea's web colours (`#C428DD` light, `#6AE8FA` dark) still override the app's palette. Tokens that fail contrast are dropped, not corrected. | Web-tuned neutrals replace the app's structure. The app looks like a different product on every server, and the proofs below cannot hold for arbitrary neutrals. |
| Avatars | A letter on `palette.border` (28 px) for everyone. | Agents have no identity. Nothing tells an agent apart from a person. |

---

## 1. Visual language

**Personality:** calm, precise and competent. The reference supplies the *structure*: a big
greeting, glass cards, circular arrow buttons, a chip row and a floating composer. The
*palette* is brand guide v3: neutrals (Ink `#0B0B18` and its surface steps on dark, Paper
`#FFFFFF` and cool greys on light) carry the UI, and four brand colours each have one job.
There are no gradients.

### 1.1 Palette (brand guide v3)

| Colour | Value | Job in the app |
|---|---|---|
| Base Indigo | `#4A4DE8` | The one primary: filled buttons, the send button, the user's bubble (`primary`, `bubbleUser`), both schemes. On light it is also the signal colour (`accent`, `focus`). |
| Signal Cyan | `#00BFE6` | Dark-scheme signal only: links, focus, active controls, spinners (`accent`, `focus`) with Ink labels. Never text on light (2.19:1). |
| Layer Violet | `#7A5CFF` | AI presence only: agent monograms and AI markers (`ai`; text uses `aiText`, `#9A8CFF` dark / `#6447F0` light). |
| Dot Orange | `#FF6B1A` | The dot only: one unread or live marker per view (`dot`). Never a button, a warning or a text background. |
| Ink | `#0B0B18` | Dark canvas and light-scheme text. |
| Paper | `#FFFFFF` | Light canvas and the label on indigo. |

Status colours (`success`, `warning`, `danger`) are the guide's per-scheme values; the
destructive badge is `dangerFill` `#DC2626` with a white numeral. The retired v1 primitives
(marshmallow, cream, coat, mint, belt, plum night) and the gradient orb mark are gone.

### 1.2 Ground

- One flat full-screen `background` per root screen (Paper light, Ink dark). The
  `backgroundGradient` token survives only for its shape: its three stops are all the
  `background`, so `<GradientBackground>` draws a plain colour.
- A workspace brand no longer tints the ground (v1 tinted stop 0 with the brand hue).
- When `Reduce Transparency` (iOS) is on, or high-contrast text (Android) is on, the flat
  `background` is drawn directly.

### 1.3 Glass and surfaces

| Token | Light | Dark | Use |
|---|---|---|---|
| `surface` | `#F4F6FB` | `#12172B` | list rows, agent bubbles, settings groups |
| `elevated` | `#FFFFFF` + e2 | `#1A2036` | sheets, menus, cards over cards |
| `surfaceGlass` | white α .72, blur 24, 1 px border Ink α .08 | `#1A2036` α .72, blur 24, border `#F2F4FA` α .08 | composer, action cards, chips, header buttons |
| `surfaceSunken` | `#EEF1F7` | `#07070F` (`codeBg`) | text field interiors, code blocks |

Platform rendering of glass:

- **iOS 26+:** use the system Liquid Glass material (`expo-glass-effect` `GlassView`) for
  the composer, floating header buttons and the tab bar (the native tabs provide this
  themselves).
- **iOS < 26:** use `expo-blur` `BlurView` (`systemUltraThinMaterial`) under a tint layer
  of the `surfaceGlass` colour.
- **Android:** no real-time blur, because it is expensive and inconsistent. Use the
  `surfaceGlass.opaqueFallback` colour at α .92 with an e1 shadow. This is M3's tonal
  surface.
- **Reduce Transparency, or a low-power device:** use `opaqueFallback` at α 1.
- **Contrast proofs** for glass are computed composited over every gradient stop and the
  flat background, so the proofs also hold for the opaque fallback.

### 1.4 Spacing (4/8 grid)

Steps are 0, 2, 4, 8, 12, 16, 20, 24, 32, 40, 48, 64, with these aliases:

- screen gutter 20 (16 when the width is under 360 pt or the content size is an
  accessibility size)
- card padding 16 and card gap 12
- section gap 28
- list row vertical padding 12
- composer inset 12 from the safe area

Layouts follow the safe areas (`react-native-safe-area-context`). Content max width is
640, centred on iPad and tablets.

### 1.5 Radii

- chip and button: pill
- card 22, and action card 28 (the reference uses large soft corners)
- bubble 22, with a 6 corner on the speaker side
- composer 28, list row 16, sheet top 32

On iOS, set `borderCurve: 'continuous'` on every rounded view (squircle, which matches
HIG). Android uses plain radii, which are within one step of the M3 shape scale.

### 1.6 Elevation

There are three levels (`e1` cards, `e2` floating composer/FAB, `e3`
sheets/menus).

- **Light:** shadows are tinted plum (`#6E1A3B`) at very low opacity. This keeps them
  "soft" like the reference. Grey shadows look dirty on pink.
- **Dark:** elevation shows as lighter surfaces (`surface` → `elevated` →
  `surfaceGlass`) plus a 1 px top highlight `rgba(255,255,255,.06)`. This follows M3
  tonal elevation and HIG dark-mode guidance.
- **Android:** set `elevation` as listed in `design-tokens.json`. On a translucent view, set it
  only on an opaque wrapper. Otherwise Android draws the shadow through the glass.

### 1.7 Typography

Use the platform system fonts: SF Pro on iOS and Roboto on Android. The display role on
iOS uses **SF Pro Rounded** (`fontFamily: 'ui-rounded'`, available on iOS), which matches
the pastel softness. Android keeps Roboto at weight 500 for display, as in M3.

| Role | iOS (text style, pt) | Android (M3, sp) | Used for |
|---|---|---|---|
| display | largeTitle 34/41 bold, rounded | displaySmall 36/44 | Home greeting |
| title1 | 28/34 bold | headlineMedium 28/36 | Voice screen title, connect hero |
| title2 | 22/28 bold | titleLarge 22/28 | screen titles (when not large-title nav) |
| title3 | 20/25 semibold | 18/24 medium | sheet titles |
| headline | 17/22 semibold | titleMedium 16/24 | card titles, row titles, agent names |
| body | 17/22 | bodyLarge 16/24 | message text, inputs |
| callout | 16/21 | bodyMedium 14/20 | card descriptions, tool-step text |
| subheadline | 15/20 | labelLarge 14/20 medium | chip labels, buttons |
| footnote | 13/18 | bodySmall 12/16 | row previews, timestamps |
| caption | 12/16 | labelMedium 12/16 | metadata, section "See all" |
| label | 11/13 semibold | labelSmall 11/16 | tab labels, badges |
| code | Menlo 15/20 | monospace 14/20 | code blocks, tool arguments |

**Scaling rules (Dynamic Type and Android font scale):**

- RN scales `fontSize` with the OS setting by default. Never pass
  `allowFontScaling={false}` to content.
- Cap only chrome with `maxFontSizeMultiplier`. The per-role values are in `design-tokens.json`;
  for example, tab labels are capped at 1.5 and badges at 1.5.
- Store font sizes in tokens. Compute line heights as `size × ratio`, so they scale with
  the size.
- **Accessibility layout switch** at `PixelRatio.getFontScale() ≥ 1.35`. When it applies:
  - the action-card grid becomes a single-column list
  - the chip row wraps instead of scrolling
  - the bubble action row moves into a "…" menu
  - the greeting drops to title1
  - the tab bar hides labels on Android only, because iOS native tabs handle this
    themselves.
- Never truncate message text. Titles truncate to 1 line at standard sizes and 2 lines
  at accessibility sizes.
- **Workspace font:** a brand pack `.ttf` or `.otf` face (already vetted by `mapFonts`)
  may apply to **display, title1–3 and headline only**. Body, metadata and code always
  use the system font, which keeps Dynamic Type metrics and legibility.
  - **Change from today:** `fontFamily` is currently applied wherever the alias is used.
    Restrict it to these roles.
  - The workspace host and URL are always set in the system font (existing rule).

### 1.8 Iconography

- **iOS:** use SF Symbols through `expo-symbols` `SymbolView`. Weight matches the
  adjacent text (regular next to body, semibold next to headline). Scale is `medium`.
  Filled variants mark selected states only.
- **Android:** use Material Symbols *Rounded* (rounded matches the brand), weight 400,
  fill 0. Fill 1 marks the selected tab.
  - Render them through expo-symbols' Android Material support where the installed
    version provides it. Otherwise use a bundled Material Symbols Rounded font subset.
  - Check this against the installed `expo-symbols` version before building.
- The **icon map** (`design-tokens.json → icons.map`) pairs every app icon as
  `[sfSymbol, materialSymbol]`. Components take the semantic name only.
- **Sizes:** 20 inline, 22 in icon buttons, 24 in the tab bar. Icon-only controls always
  have an `accessibilityLabel`.
- **No custom icon set.** The Elitea mark is an illustration, not
  icons.

### 1.9 Motion

- **Durations:** instant 100, fast 180, base 260, slow 400.
- **Curves:**
  - M3 "standard" `(0.2,0,0,1)` for state changes
  - "emphasized decelerate" for things entering, "emphasized accelerate" for exits
  - springs (Reanimated 4, already a dependency) for user-driven motion: default
    d20/s220, bouncy for the orb, snappy for swipe snap-back.
- **Signature moments:**
  - the greeting fades up (8 px) on Home load
  - the action cards stagger in at 40 ms each
  - the composer grows with spring height
  - the send button morphs mic ↔ send ↔ stop
  - the orb breathes (2.4 s loop) and scales by mic level
  - the words of an answer fade in one after another, and a new line slides the text up
  - the Elitea mark does not animate.
- **Reduced motion** (`useReducedMotion()` from Reanimated, and
  `AccessibilityInfo.isReduceMotionEnabled`):
  - springs, translations and scales become 150 ms opacity cross-fades
  - the orb shows a static ring whose thickness steps with the audio level (no
    breathing)
  - the text of an answer shows as it arrives, without a fade, and the stagger is off.
- **Platform transitions:** do not override them. Use the iOS push and Android predictive
  back (see the note in `screens.md`). Sheets use native presentation
  (`presentation: 'formSheet'` with detents on iOS, M3 bottom sheet on Android).

### 1.10 Haptics (`expo-haptics`, new dependency)

| Event | Haptic |
|---|---|
| send message | impact light |
| voice start / stop | impact medium / light |
| copy | notification success |
| like / dislike, chip and tab change | selection |
| swipe action passes its threshold | impact rigid (Android: `performAndroidHapticsAsync` Confirm when available) |
| approve / reject a tool | success / warning |
| error | notification error |

Haptics fire only for user-initiated actions, never for streaming tokens or incoming
notifications. The OS setting mutes them, so no in-app toggle is needed.

---

## 2. Colour tokens (light and dark) with WCAG proofs

The values are in `design-tokens.json → color.light / color.dark`. The semantic set:

`background`, `backgroundGradient`, `surface`, `surfaceSunken`, `surfaceGlass`,
`elevated`, `textPrimary`, `textSecondary`, `textTertiary`, `separator` (decorative
hairline), `separatorStrong` (input borders, 3:1), `accent`, `accentPressed`, `accentOn`,
`accentSoft`, `accentSoftOn`, `secondary`, `secondarySoft`, `secondarySoftOn`,
`success`, `successSoft`, `warning`, `warningSoft`, `danger`, `dangerOn`, `dangerSoft`,
`bubbleUser`, `bubbleUserText`, `bubbleAgent`, `bubbleAgentText`, `bubbleAgentBorder`,
`chip`, `chipText`, `chipSelected`, `chipSelectedText`, `badge`, `badgeText`, `focus`,
`scrim`, `orb` (decorative), `skeleton`, and since v2 `primary`, `primaryPressed`,
`primaryOn` (the one filled action colour), `primaryText` (the brand colour as text, an icon or a thin
edge: indigo on light, `#7E91FF` on dark, the brand's own corrected accent for a workspace brand; ADR-0062
Amendment 3), `ai`, `aiText` (AI presence) and `dot`.

`accent` is the **signal** colour (tint of links, focus, active controls and spinners: cyan on
dark, indigo on light); `primary` is the **fill** of filled buttons and the send button (indigo
in both schemes). v1 used `accent` for both; on dark no single colour can be both a 4.5:1 text
colour on Ink and the indigo primary.

### 2.1 Proofs

The ratios below were computed with the WCAG 2.x formula in `src/theme/color.ts`, using a
script over `design-tokens.json`. The pass bars are:

- AA normal text 4.5
- AA large text and non-text UI 3.0

**Every text pair clears 4.5, including tertiary.** Metadata is small, so there is no
"large text" exemption. Glass is proven against its **worst** composite over every
gradient stop and the flat background. Gradient rows use the worst stop.

| Foreground on background | Light | Dark | Bar |
|---|---|---|---|
| textPrimary / background | 19.53 | 17.76 | 4.5 |
| textPrimary / gradient (flat) | 19.53 | 17.76 | 4.5 |
| textPrimary / surface | 18.06 | 16.14 | 4.5 |
| textPrimary / surfaceGlass (worst) | 19.53 | 15.64 | 4.5 |
| textPrimary / elevated | 19.53 | 14.65 | 4.5 |
| textPrimary / surfaceSunken | 17.26 | 18.25 | 4.5 |
| textSecondary / background | 5.95 | 7.72 | 4.5 |
| textSecondary / gradient (flat) | 5.95 | 7.72 | 4.5 |
| textSecondary / surface | 5.50 | 7.02 | 4.5 |
| textSecondary / surfaceGlass (worst) | 5.95 | 6.80 | 4.5 |
| textSecondary / elevated | 5.95 | 6.37 | 4.5 |
| textTertiary / background | 5.95 | 7.72 | 4.5 |
| textTertiary / gradient (flat) | 5.95 | 7.72 | 4.5 |
| textTertiary / surface | 5.50 | 7.02 | 4.5 |
| textTertiary / surfaceGlass (worst) | 5.95 | 6.80 | 4.5 |
| textTertiary / elevated | 5.95 | 6.37 | 4.5 |
| accent / background | 5.97 | 8.92 | 4.5 |
| accent / gradient (flat) | 5.97 | 8.92 | 4.5 |
| accent / surface | 5.52 | 8.11 | 4.5 |
| accent / surfaceGlass (worst) | 5.97 | 7.86 | 4.5 |
| accent / elevated | 5.97 | 7.36 | 4.5 |
| accentOn / accent | 5.97 | 8.92 | 4.5 |
| accentSoftOn / accentSoft | 6.25 | 7.51 | 4.5 |
| secondary / surface | 5.50 | 7.02 | 4.5 |
| secondary / gradient (flat) | 5.95 | 7.72 | 4.5 |
| secondarySoftOn / secondarySoft | 16.38 | 12.83 | 4.5 |
| success / surface | 4.64 | 7.79 | 4.5 |
| warning / surface | 4.64 | 8.26 | 4.5 |
| danger / surface | 5.98 | 6.42 | 4.5 |
| danger / gradient (flat) | 6.47 | 7.06 | 4.5 |
| dangerOn / danger | 6.47 | 7.06 | 4.5 |
| bubbleUserText / bubbleUser | 5.97 | 5.97 | 4.5 |
| bubbleAgentText / bubbleAgent | 18.06 | 16.14 | 4.5 |
| chipText / chip | 19.53 | 14.65 | 4.5 |
| chipText / surfaceGlass (worst) | 19.53 | 15.64 | 4.5 |
| chipSelectedText / chipSelected | 6.25 | 7.51 | 4.5 |
| badgeText / badge | 4.83 | 4.83 | 4.5 |
| separatorStrong / surface | 3.36 | 3.86 | 3.0 |
| separatorStrong / background | 3.64 | 4.25 | 3.0 |
| separatorStrong / surfaceSunken | 3.21 | 4.37 | 3.0 |
| focus / background | 5.97 | 8.92 | 3.0 |
| focus / gradient (flat) | 5.97 | 8.92 | 3.0 |
| focus / surface | 5.52 | 8.11 | 3.0 |
| textSecondary / surfaceSunken | 5.26 | 7.94 | 4.5 |
| textTertiary / surfaceSunken | 5.26 | 7.94 | 4.5 |
| danger / dangerSoft | 5.45 | 5.96 | 4.5 |
| warning / warningSoft | 4.68 | 7.38 | 4.5 |
| accent / surfaceSunken | 5.28 | 9.17 | 4.5 |
| bubbleUserText / bubbleUserChip | 7.18 | 7.18 | 4.5 |
| primaryOn / primary | 5.97 | 5.97 | 4.5 |
| aiText / background | 5.67 | 7.04 | 4.5 |
| aiText / surface | 5.25 | 6.40 | 4.5 |
| aiText / elevated | 5.67 | 5.81 | 4.5 |
| aiText / secondarySoft | 4.76 | 5.08 | 4.5 |
| ai / background | 4.37 | 4.47 | 3.0 |
| primaryText / background | 5.97 | 6.86 | 4.5 |
| primaryText / surface | 5.52 | 6.24 | 4.5 |
| primaryText / elevated | 5.97 | 5.66 | 4.5 |

**Not proven, by design:**

- `separator` (`#E2E6F0`, `#232A45`) is a decorative hairline. Grouping is always also
  shown by spacing or a surface change (WCAG 1.4.11 does not apply).
- The `orb` is decorative.
- `dot` (orange) is a marker beside text that already says "unread"; it never carries text.

**Re-proving:** `src/design/tokens.test.ts` iterates `PROOFS` over both schemes and fails
when `tokens.ts` and `design-tokens.json` drift.

### 2.2 State colours

- **Pressed:** `primaryPressed` for filled controls. Elsewhere, an overlay of
  `textPrimary` at α .08 (light) or white at α .10 (dark). On Android this is
  additionally the ripple (`android_ripple`), with the colour set to the same overlay.
- **Disabled:** content at α .38 and container at α .12 (M3). Disabled controls are
  exempt from contrast, but they must also be marked
  `accessibilityState={{disabled:true}}`.
- **Focus** (keyboard, switch control, Android D-pad): a 2 pt `focus` ring offset by 2 pt.

---

## 3. Workspace branding rules

The app is always **Elitea AI**. A workspace *accents* it. It never re-skins it.

### 3.1 What a brand pack overrides

| Overridden from the pack | Pack source (per scheme) | Notes |
|---|---|---|
| `accent` (+ `accentPressed`) | `schemes.<s>["primary.main"]`, else `brand.hue` | contrast-corrected (3.3) |
| `primary` / `primaryPressed` / `primaryOn` | = the corrected accent, its pressed step and label | one action colour per workspace |
| `accentOn` | `schemes.<s>["text.button.primary"]`, else `brand.onBrand`, else auto black/white | must reach 4.5 on the corrected accent |
| `accentSoft` / `accentSoftOn` | derived from the corrected accent hue (OKLCH) | soft L .94/.27, C ≤ .045 |
| `bubbleUser` / `bubbleUserText` | light: the corrected accent; dark: OKLCH(L .33, C ≤ .10, brand hue) | text auto-picked, ≥ 4.5 |
| `chipSelected` / `chipSelectedText` | = accentSoft / accentSoftOn | |
| logo | `assets.logoMark`, `assets.logoFull` (existing vetting in `acceptImage`/`BrandLogo`) | |
| workspace name | `product.name` (≤ 80 chars, existing) | shown as the workspace name, never as the app name |
| display font | `typography.fontFaces` same-origin `.ttf/.otf` (existing `mapFonts`) | display/title/headline roles only |

### 3.2 What always stays Elitea AI

These never come from the pack:

- every neutral: `background`, `surface*`, `elevated`, `text*`, `separator*`, `scrim`,
  `skeleton`, `bubbleAgent*`, `chip`, `chipText`
- `focus`: it stays the product signal colour, so a focus ring never disappears against an
  accent-filled control
- `ai`, `aiText`, `dot`: AI presence and the dot keep their meaning on every server
- the status colours: `success`, `warning`, `danger`, `badge`, `secondary`
- spacing, radii, elevation, type scale, motion, haptics, icons, the Elitea mark, the app
  icon set and the app name.

**Reason:** the pack's neutrals are tuned for the web app. For example, the default dark
background `#0E131D` is close to, but not, the Ink ground. All AA proofs
in §2 depend on fixed neutrals. Fixed neutrals also keep security-relevant UI (the connect
confirmation, approvals, lock) recognisable on every server.

**Change from today** (`src/theme/brandPack.ts` `TOKEN_MAP`, `use-palette.ts`):

- Stop mapping `background.default`, `background.secondary`, `text.secondary`,
  `text.primary`, `border.lines` and `error.main` into the palette.
- Keep their parsing out of the persisted theme, so `restoreBrandTheme` re-validates
  less.
- Update `brandPack.test.ts` and `brandStore.test.ts` accordingly.

### 3.3 Automatic contrast correction (replaces "drop if weak")

Today a failing token is dropped and the app falls back. The new behaviour corrects the
brand colour instead, so a brand still shows:

```
correctAccent(brand, scheme):
  S = worst-case set for scheme = backgroundGradient stops (flat) ∪ background
      ∪ surface ∪ elevated ∪ (surfaceGlass composited over each of those)
  (L, C, H) = OKLCH(brand)
  step = scheme == light ? -0.004 : +0.004                // darken on light, lighten on dark
  while min(contrast(rgb(L,C,H), s) for s in S) < 4.5:  L += step   // gamut-map by reducing C
  on = text.button.primary if contrast(on, accent) ≥ 4.5
       else whichever of #FFFFFF / #000000 is higher
  while contrast(on, accent) < 4.5: push L further in the same direction  // mid-tone guard
  return accent, on
```

- The target is 4.5, not 3.0, because `accent` is also link text and the tinted label of
  plain buttons (iOS tint).
- Keep `parseColor`'s strictness: an `rgba()` with α < 1 is refused as an accent (no
  change from today).
- Implement OKLCH next to `src/theme/color.ts`. It is about 60 lines, and the proof script
  already contains a reference implementation.
- Correction runs at map time. The persisted theme stores the **corrected** values, and
  restore re-runs the correction (it is idempotent).

The correction was demonstrated on real inputs (from the script):

| Brand input | Light result / on | Dark result / on |
|---|---|---|
| magenta `#C428DD` (the former Elitea light accent) | `#BD1CD6` / white | `#D741F0` / black |
| pale cyan `#6AE8FA` (the former Elitea dark accent) | `#147C89` / white | unchanged / black |
| lemon `#FFD400` | `#866F0F` / white | unchanged / black |
| navy `#0B1F44` | unchanged / white | `#6F89B6` / black |
| teal `#14B8A6` | `#027F72` / white | unchanged / black |
| orange `#F97316` | `#B95204` / white | unchanged / black |
| rose `#B4306A` | unchanged / white | `#DE588D` / black |

The table is the correction against the brand v3 grounds (flat Paper / Ink and their surface
steps), what `src/design/brand.test.ts` pins; every result is ≥ 4.5:1 on every ground and its
label ≥ 4.5:1 on it. Brand v3 has no gradient tint, so there is no second, tinted correction.
The derived soft and bubble values pass too.

### 3.4 Scheme mapping

- **The OS setting rules.** Settings → Appearance offers "System / Light / Dark", stored
  per device (a convenience, so `localStorage`-equivalent secure prefs are fine). The pack
  never forces a scheme.
- Each scheme reads its own `schemes.light` or `schemes.dark` record.
  - If only one scheme yields an accent, derive the other from its hue with the
    correction above, starting from the same colour.
  - If neither does, use `brand.hue`.
  - If there is still nothing, keep the product default (indigo / cyan).
- **`productDefault: true`** (the `X-Elitea-Brand-Layers: default` header, i.e. the server
  has no brand of its own) means **no colour override at all**.
  - The app keeps the product default.
  - The workspace name and logo still show, because they identify the server.
  - **Change from today:** `usePalette` currently applies Elitea's default web colours.
- High contrast: the pack's optional `schemes.hc` is ignored. On iOS "Increase Contrast"
  (`AccessibilityInfo.isHighTextContrastEnabled` on Android), use the product tokens with
  `textSecondary` → `textPrimary`, `separator` → `separatorStrong`, and glass → opaque.

### 3.5 Workspace identity is always visible

- The **workspace host** (e.g. `acme.example.com`) and the logo mark (or a monogram tile
  when there is no logo) are visible on:
  - the connect confirmation (existing rule, system font)
  - sign-in
  - the Home header's workspace pill
  - the Settings → Workspace row
  - the lock screen
  - every approval card ("Running on acme.example.com")
  - with two or more workspaces on the device: every signed-in header, as text under the title,
    and a pill at the top of the Chats and Marketplace lists. With one workspace these are
    left out; the switcher is on Home and in Settings only.
- The logo is never placed over or behind the Elitea mark, and the Elitea mark is never placed over
  the logo (§5).
- The workspace name is never shown as the app name. The app name stays "Elitea AI" on
  the Settings → About screen, in system prompts, and in the iOS sign-in sheet
  (`CFBundleName`).

### 3.6 App icon

There is exactly one bundled icon, the Elitea logo mark; icons are never downloaded and no
customer logo can be in an icon (one store build, no per-customer builds). The earlier
alternate "workspace" icon belonged to the app's former mascot branding and was removed when
the app moved into the Elitea platform repository. The files and how they are made are in
`docs/assets.md`.

- **iOS:** an Icon Composer `.icon` (`ios.icon: './assets/elitea.icon'`): the LE-03 mark layer
  (the LE-03 pack's iOS proportion) on a solid Ink fill; the system derives the Dark, Tinted and
  Clear appearances.
- **Android:** an adaptive icon (108 dp canvas, the mark inside the 66 dp safe circle: reach 0.29
  of the canvas) on a solid Ink background, and a **monochrome** layer (the mark in white, the
  same size) for themed icons on Android 13+.
- `icon.png` (1024, opaque) is the Expo fallback and the store listing source.

### 4.1 Greeting header (Home)

- **Top row:** a user avatar (36) on the left. It is the user's photo if the server has
  one, else initials on `accentSoft`. On the right is a glass circular bell button (40)
  with a badge.
- **Workspace pill:** in the middle of the top row; above the greeting at accessibility text sizes. It shows the logo
  mark (20) + workspace name, plus a chevron that opens Workspaces & projects.
- **Greeting:** display role, two lines. The first line is "Hello, {firstName}", where
  the name is set in `accent`. This matches the reference's coloured "Ask Me". The second
  line is "What can I help with?" in `textPrimary`.
  - Only the coloured span uses the accent, and the colour is not the only signal (the
    text is identical).
  - Both lines go in one accessible text node.
- **Badge:** the `badge` colour with a `badgeText` numeral. It shows a count up to 99 and
  "99+" above that. The label is "Notifications, 3 unread".
  - `badgeText` is white in both schemes. The iOS 26 native tab bar and bar-button badges
    draw a white numeral whatever text colour is requested, so `badge` must pass 4.5:1 with
    white (dark `#D2333A`, 4.91:1), not only with the requested `badgeText`.
- **iOS:** use a large-title-style custom header that collapses into an inline nav title
  ("Home") on scroll, with the same metrics as a UINavigationBar large title.
- **Android:** use a M3 top app bar (medium) with the greeting in the collapsing area,
  and the bell as an action icon button (48 dp).

### 4.2 Action card grid

- Use a 2-column grid of glass cards (radius 28, padding 16, min height 132, gap 12).
- **Card layout:**
  - top-left: a 40 pt icon tile (`accentSoft` circle, icon in `accentSoftOn`)
  - top-right: a 40 pt **circular arrow button** (glass, `arrowGo` icon, 1 px `separator`
    border)
  - bottom: the title (headline, 2 lines max).
- The **whole card is one button**. The arrow is visual only (`accessible={false}` on the
  arrow). The label is the card title plus a hint ("Starts a new chat").
- **v1 cards:**
  1. "New chat" (agent picker sheet)
  2. "Talk" (voice dictation)
  3. "Ask about a photo" (camera or library attach, then new chat)
  4. "Continue: {last conversation title}" (shown only when one exists).
- The reference's horizontal overflow scroll is **not** used, because it hides cards. At
  accessibility type sizes the grid becomes a 1-column list.
- **Pressed state:** scale .98 (spring) plus the pressed overlay. With reduced motion,
  only the overlay.
- **Android:** the cards are M3 "filled tonal" cards with a ripple. The arrow becomes a
  tonal icon button visual.

### 4.3 Chip row

- Horizontally scrolling pills, height 40 (hit 44/48), radius pill.
- **Chips:**
  - an **agent target** chip showing the current agent name (replaces the reference's
    "Smart Chat" and opens the agent picker; it is the existing `TargetChip`)
  - icon-only chips for mic, image and attach.
  - Icon-only chips are 40×40 circles with labels.
- **Selected chip:** `chipSelected` / `chipSelectedText`. Otherwise `chip` / `chipText`
  on glass.
- **iOS:** these are plain buttons. **Android:** M3 assist/filter chips (a filter chip
  with a check when selected).
- At accessibility sizes the row wraps.

### 4.4 History rows ("Recent chats")

- **Section header:** "Recent chats" (title3) with a trailing "See all" text button
  (accent, subheadline), 44 pt tall.
- **Row:** glass or surface container, radius 16, padding 12/16, min height 64.
  - leading: a 36 pt icon tile — the agent avatar or Elitea mark (§5)
  - middle: the title (headline, 1 line) and below it the preview or agent name plus the
    relative time (footnote, `textSecondary`)
  - trailing: a 36 pt circular arrow button (visual only).
- **States:**
  - unread: a dot (8 pt, accent) plus a bold title, and "unread" in the label
  - pinned: a pin glyph
  - offline-cached: no extra glyph (the screen-level offline banner covers it).
- In the full Chats list, use plain grouped rows (iOS inset-grouped list style; Android
  M3 list items with 1 px `separator` dividers) rather than separate floating cards, for
  density.

### 4.5 Floating glass composer

- Sits above the keyboard (`KeyboardAvoidingView` / `react-native-keyboard-controller`),
  inset 12 from the screen edges and the safe-area bottom.
- Glass container, radius 28, min height 52, elevation e2.
- **Layout:** `[attach (+)] [multiline TextInput, body role, grows to 6 lines then
  scrolls] [mic | send | stop]`.
- **Trailing button morphs:**
  - empty input: **mic** (opens Voice)
  - with text or an attachment: **send** (a 36 pt `accent` circle with `accentOn` arrow)
  - while streaming: **stop** (a `textPrimary` circle with a square).
  - The morph is a cross-fade plus scale, with haptic light on send.
- **Attach** opens a menu:
  - iOS: a `UIMenu`-style context menu with Photo Library, Camera and File
  - Android: an M3 bottom sheet with the same items.
- The attachment strip shows above the input inside the composer (existing
  `AttachmentStrip`), as 56 pt thumbnails, each with a remove button (labelled).
- The mention and slash picker pops up above the composer as an `elevated` sheet card
  (existing `SuggestionStrip`).
- **Offline:** the placeholder becomes "Saved to send when online". The send button stays
  enabled (outbox), with a clock glyph.
- **Placeholder:** "Message {agent}…" in `textTertiary` (it passes 4.5 on glass).
- **iOS 26:** the composer is a Liquid Glass capsule. **Android:** a tonal surface. The
  keyboard's "send" return key is not used, so return inserts a newline. On Android with
  a hardware keyboard, Ctrl+Enter sends.

### 4.6 Message bubbles

- **User:**
  - right-aligned, max width 80%
  - `bubbleUser` / `bubbleUserText`, radius 22 with a 6 bottom-right corner
  - no avatar for me in 1:1. In a multi-person conversation, show other people's initials
    avatar (28) on the left of their bubbles, and use the existing self-identity to tell
    me apart.
- **Agent:**
  - left-aligned, full width minus the 28 avatar column
  - `bubbleAgent` with a 1 px `bubbleAgentBorder` (light). In dark mode it is a surface
    step with no border.
  - Markdown via the existing `SafeRenderer`. Code blocks use `surfaceSunken` with the
    code role, scroll horizontally, and have a copy button.
- **Agent avatar (28):**
  - the agent's own icon (from `icon_meta` when the client maps it; today `fetchAgents`
    does not read it)
  - **else the Elitea mark**.
  - When several icon-less agents share a conversation, only the conversation's primary
    agent gets the Elitea mark. The others get a monogram on `secondarySoft`, so speakers stay
    distinguishable.
  - The accessibility label is always the agent's name, never "Elitea".
  - Pinned to the top of the message, level with the name line, in every state: it does
    not move when the answer finishes and its action row appears.
- The name line above the first bubble of a run shows the agent name (footnote,
  `textSecondary`) and the time.
- **Streaming:**
  - whole words flow in and fade in (420 ms); a new line slides the text above it up; no caret
  - the "Thinking…" state shows the Elitea mark with a 3-dot typing indicator (bouncy
    spring; static dots under reduced motion)
  - the screen-reader announcement is "{Agent} is responding". The text is announced on
    completion, not token by token.
- **Action row** (below the bubble of the latest completed agent message, one compact
  left-aligned row: 32 pt plain buttons with 16 pt outlined glyphs in `textTertiary`, 44/48
  hit areas that touch):
  - copy, like, dislike, read aloud, regenerate, then "…" (copy code, share, fork).
  - Older answers show it while a screen reader runs; otherwise their actions are the
    long press.
  - **Like and dislike** are toggles (`accessibilityState.selected`). The selected one is
    filled in `accent`. Dislike opens an optional reason sheet.
  - **Read aloud** uses `expo-speech` (on-device TTS, a new dependency). While speaking,
    the button becomes stop.
  - **Regenerate** only shows on the last agent message, and is hidden offline.
  - **Copy** gives a "Copied" toast plus a haptic.
  - **Long-press** on any bubble opens the same actions as a context menu (iOS
    `ContextMenu`, Android a bottom sheet), plus Select text and Share. This is the
    accessible path, and the action row is the visible shortcut.
  - At accessibility sizes the row collapses to "…" (more).
- **Contract dependency:** like, dislike and regenerate need server endpoints in the
  client contract. Until those are present, hide the controls. Do not show dead buttons.

### 4.7 Tool-step and approval cards

- **Tool steps** (existing `ToolCalls` / `toolActivity`):
  - a compact row inside the agent message: a 20 pt `tool` icon, then
    "{tool name}" (callout), then a status (spinner, ✓ in `success`, ! in `danger`).
  - Several steps group into a disclosure "Used 3 tools" that is collapsed by default.
  - Tapping opens `ToolDetailSheet` (args and result in code style).
  - Status is never colour-only: an icon and text accompany it.
- **Approval card** (`PauseCard`, HITL):
  - a `surface` card with a 2 pt `warning` leading edge and the title "Approval needed"
    (headline)
  - "{Agent} wants to run {tool}" and "on {workspace host}" (always shown, §3.5)
  - an argument summary
  - buttons: **Approve** (filled `accent`), **Reject** (tonal `dangerSoft`/`danger`),
    **Details**.
  - On iOS, destructive or sensitive tools use a confirmation alert. On Android, a M3
    dialog.
  - **Never uses the Elitea mark** (it would trivialise a security decision).
  - The approval card stays fixed-colour even when branded: accent buttons use the
    corrected brand accent, while the card chrome stays the product's.
- **Ask-user / authorization / output-limit pauses** use the same card frame with their
  own forms.

### 4.8 Voice orb (dictation)

- **Presentation:** full-screen (iOS `fullScreenModal`; Android a full-screen dialog
  route).
- **Top bar:**
  - close (glass circle, 44)
  - a centre pill: "Listening" or "Paused", with a red dot when recording (both colour
    and text)
  - a trailing "…" menu: language, and "send automatically when I stop".
- **Title:** "Listening…" (title1) and below it the live transcript (body,
  `textSecondary`, up to 4 lines, scrolling).
- **Orb:** a 220 pt circle (160 on compact heights).
  - fill: flat `orb.stops[0]` (the scheme's signal colour; the corrected workspace accent
    when branded). No gradient, no highlight (brand v3).
  - It scales between 1.0 and 1.12 with mic level, and breathes at idle.
  - It is decorative (`accessible={false}`). Status is conveyed by text.
  - **Reduced motion:** a static orb plus a ring whose width steps with level.
- **Bottom controls** (the reference's three): **keyboard** (back to typing), a large
  central **mic** (72 pt, filled `accent` while recording, tap to pause or resume), and
  **close**. The labels are "Switch to keyboard", "Pause listening" and "Cancel".
- **Cards** (from the reference's two glass cards): optional suggestions such as "Read
  last answer aloud". These are only shown when there is no transcript yet.
- **Haptics:** medium on start, light on stop.
- On stop, the transcript goes into the composer (or is sent automatically if that is
  enabled).
- **Dependencies:**
  - microphone permission (`app.config.ts` sets `microphonePermission: false` today and
    blocks `RECORD_AUDIO`)
  - speech recognition, either on-device (iOS `SFSpeechRecognizer`, Android
    `SpeechRecognizer`) or the server voice route.
  - This needs a privacy decision and a permission-copy update before the screen ships.

### 4.9 Empty states

- **Layout:** centred column on the gradient: the Elitea mark (96 pt, or 64
  96 pt in short containers), then the title (title2), a body line (callout,
  `textSecondary`), and one primary action (a filled pill button).
- **Copy:**
  - **no chats:** "Ask me anything" / "Start a chat or try your voice." / [New chat]
   . On Home the action is left out: the New chat
    card is already on screen (screens.md §2).
  - **no results:** "Nothing found for '{q}'"
  - **no notifications:** "You're all caught up"
  - **offline with no cache:** "You're offline" (no mark)
  - **error:** "Something went wrong" + [Try again] (no mark; never
    cartoonish copy for errors with data loss).
- The Elitea mark is decorative here (`accessible={false}`), because the title carries the
  meaning.

### 4.10 Sheets

- **iOS:** native sheets (`presentation: 'formSheet'`, with detents `[0.5, 1]` and a
  grabber). Radius 32 is the system's. Use a nav bar with Cancel and Done text buttons
  when editing.
- **Android:** an M3 modal bottom sheet with a drag handle (32×4), a `scrim`, and a
  surface `elevated`. Full-screen dialogs are for longer forms.
- Used for the agent picker, participants, tool details, dislike reason, the attach menu
  (Android), and workspace & project switching.

### 4.11 Swipe actions (chat list)

- **iOS:** the leading swipe toggles Pin (`secondary`). The trailing swipe offers Archive
  (`textSecondary` fill) and Delete (`danger`). A full swipe performs Archive, not Delete.
- **Android:** M3 has no standard swipe actions. Offer a single trailing swipe to Archive
  with an undo snackbar, and long-press for the full menu.
- On both platforms, every swipe action is also in the long-press menu and in the
  accessibility actions (`accessibilityActions` with `onAccessibilityAction`), because
  swipes are invisible to VoiceOver/TalkBack.
- Delete always asks for confirmation (iOS action sheet, Android dialog). The threshold
  haptic is in §1.10.

### 4.12 Tab bar

- **Four destinations:** **Home**, **Chats**, **Marketplace** and **Search**. Settings is
  not a tab: it opens from the avatar at the top left of every tab, as a pushed screen with a
  Back button. Notifications are reached from the bell. New chat is the Message bar (below).
- **Search** is the fourth tab, with `role="search"`: on iOS 26 the system draws it as its own
  round button at the right of the bar and opens its field at the bottom, above the keyboard.
  Before iOS 26 and on Android it is a normal tab, with the system search field in the
  navigation bar. It is ONE search over chats and Marketplace agents (screens.md §3a); the
  search fields of Chats and Marketplace are gone.
- **The Message bar** ("+", "Message…", dictate) stands just above the tab bar on Home, Chats
  and Marketplace and opens New chat on its text field with the keyboard up. On iOS 26 it is the
  tab bar's **bottom accessory** (`NativeTabs.BottomAccessory`), a glass capsule drawn by the
  system. The system renders it twice (regular above the bar, inline beside the minimised bar,
  `usePlacement()`), so its state (the Attach sheet) lives in `MessageBarProvider` above the
  navigator, never in the accessory. It is hidden while Search is the selected tab
  (`bottomAccessoryHidden`). Before iOS 26 and on Android it is a fixed bar of ours at the
  bottom of each tab's content (`WithMessageBar`, a glass surface at the composer radius), so
  the content ends above it. At accessibility text sizes and in the inline placement only the
  "Message…" field is shown. Every control has an accessibility label ("Add a photo or file",
  "Message", "Dictate a message").
- **iOS:** use native tabs (expo-router native tabs). On iOS 26 these give the Liquid
  Glass tab bar. While a list scrolls down the bar minimises to one small button and the Message
  bar joins it (`minimizeBehavior: 'onScrollDown'`). It was off once because the small button
  covered the last rows, so it sits behind ONE constant, `TAB_BAR_MINIMIZES` in `src/ui/tabs.ts`
  (set it to `false` to keep the bar whole), and every tab list ends with
  `BOTTOM_BARS_CLEARANCE` (72 pt on iOS 26) so the last row can always scroll clear of the bars.
  Use SF Symbols with filled variants when selected, and keep the tint as `accent`.
- **Android:** an M3 navigation bar, 80 dp, with an active indicator pill in `accentSoft`
  and the icon in `accentSoftOn`. Labels are always shown. Edge-to-edge (system nav bar
  transparent).
- **Badge:** the Chats tab shows the count of unread conversations (the bold rows of the pages the
  list has loaded; nothing at zero, "99+" past 99).
- The tab bar is hidden on the chat thread, the voice screen and the connect/sign-in flow.
- **iPad and tablets:** a sidebar-adaptable tab view on iOS, and a navigation rail on
  Android at ≥ 600 dp.

### 4.13 Buttons, fields, banners (the base set)

- **Buttons:**
  - filled pill (`accent`/`accentOn`, height 50 iOS / 48 Android)
  - tonal (`accentSoft`/`accentSoftOn`)
  - plain text (`accent`)
  - destructive (`danger`)
  - icon circle (glass, 40).
  - The label is subheadline semibold, and is never all-caps on iOS. Android M3 uses
    sentence case too.
- **Text field:** `surfaceSunken` fill, a 1 px `separatorStrong` border (3:1), and a 2 pt
  `focus` border when focused. Errors use `danger` text plus an icon.
- **Banners:**
  - offline (existing `OfflineNotice`): a `warningSoft` strip with the `offline` icon and
    text
  - upgrade required (existing `UpgradeRequired`): a full screen.
- **Toasts:** iOS shows a small glass capsule above the composer. Android shows an M3
  snackbar.

---

## 5. Elitea mark usage rules

The product's own identity is the Elitea logo mark (`src/components/BrandMark.tsx`, the same
SVG as `libs/ts/client-core/src/brand/logo-mark.svg`, the LE-03 mark: four flat rounded
layers in cyan, violet + an orange dot, and indigo, 1:1). It is vector art, so one source serves
every size.

| Where | Variant | Size (pt) | Accessibility |
|---|---|---|---|
| App icon, splash | raster (`docs/assets.md`) | system / 200 dp image | n/a |
| Connect / welcome hero | mark | 160 (96 compact) | decorative; the heading carries the meaning |
| Sign-in | mark | 64, next to the workspace logo **in a separate tile** | decorative |
| Agent avatar fallback | avatar | 28 (bubbles), 36 (rows), 48 (agent detail) | the label is the **agent's name** |
| Empty states | mark | 96 (`large`) / 64 (`small`) | decorative |
| Settings → About | mark | 112 | decorative; the title "Elitea AI" is next to it |
| Lock screen / privacy cover | mark | 96 | decorative. The privacy cover must not show any content |

**Never:**

- Overlap, frame or replace the **workspace logo** (the runtime brand pack). They sit in
  separate containers with at least 16 pt between them, and the workspace logo always wins
  prominence on workspace-identity surfaces (connect confirm, Settings → Workspace).
- Replace an agent's own icon. The mark is a *fallback* only.
- Appear on approval cards, destructive confirmations, security or permission prompts,
  or error states that involve data loss.
- Be recoloured, tinted with the workspace brand, inverted for dark mode, cropped or stretched.
- Appear in more than one place on a screen (for example, an empty state *and* an avatar
  at the same time). In that case, the avatar falls back to a monogram.

**Minimum size** is 24 pt.

---

## 6. Implementation notes (for the build plan)

These describe what the redesign touches. No code is changed by this document.

1. **Tokens:**
   - `src/constants/theme.ts` becomes a typed import of `design-tokens.json` (or a generated TS
     file), with semantic keys.
   - `Palette` widens from 8 keys to the semantic set.
   - `usePalette` becomes `useTheme`, which composes:
     - the scheme (System/Light/Dark preference)
     - the product tokens
     - the corrected brand overrides (§3.1)
     - accessibility modifiers (reduce transparency, increase contrast, font scale).
2. **Brand mapping:**
   - In `src/theme/brandPack.ts`: shrink `TOKEN_MAP` to the accent family, replace
     drop-on-fail with `correctAccent` (OKLCH in `color.ts`), and honour
     `productDefault`.
   - `brandStore.ts` persists the corrected accent set (smaller, still under the 2 KB
     SecureStore budget).
   - Tests: there are existing suites for both files. Add a proofs test over
     `design-tokens.json`.
3. **New dependencies** (all Expo SDK 58 modules):
   - `expo-linear-gradient`, `expo-blur`, `expo-glass-effect`, `expo-symbols`,
     `expo-haptics`, `expo-image`, `expo-speech`
   - (no alternate icon: one bundled icon, §3.6).
   - Optionally `react-native-keyboard-controller` for the composer.
   - Microphone permission and speech recognition need a separate privacy decision.
4. **Navigation:** move to `(tabs)` with native tabs. Chat and voice are stack screens
   above the tabs (§4.12, screens.md).
5. **Contract gaps** that block parts of the reference UI:
   - feedback (like/dislike) and regenerate endpoints
   - the agent `icon_meta` mapping in `fetchAgents`
   - a user avatar URL in who-am-I
   - an optional pack hint for the icon variant.
   - Hide each affected control until its contract exists.

---

## 7. Foundation status and follow-ups

The foundation landed on `feat/design-foundation` (additive only; no screen was restyled):

- `src/design/tokens.ts`: the typed copy of `design-tokens.json`. `tokens.test.ts` fails on
  drift and re-proves every §2.1 pair in both schemes.
- `src/design/brand.ts` + `oklch.ts` + `contrast.ts`: the §3.3 correction and §3.4 scheme
  mapping (`resolveBrand`), with the §3.3 table as tests.
- `src/design/typography.ts`: the §1.7 ramp per platform, brand font on display/title roles.
- `src/design/resolve.ts` + `DesignProvider.tsx`: `useDesign()` composes scheme, product
  tokens, the corrected brand accent and accessibility modifiers (Reduce Transparency,
  Increase Contrast, Reduce Motion, font scale). `<DesignProvider scheme>` is optional and
  only needed to force a scheme.
- `src/components/BrandMark.tsx`: `<BrandMark variant="mark|avatar" size label decorative />`.
- `app.config.ts`: Elitea icon (`assets/elitea.icon`), adaptive icon, splash light/dark.

Follow-ups (not in the foundation):

- **F1 Alternate app icon.** Shipped for the former mascot branding, then removed with it (one icon, §3.6).
- **F2 Brand mapping in `src/theme/brandPack.ts`.** The pack mapper still applies the web
  neutrals to the old `Palette` and drops weak accents for the legacy theme. `useDesign()`
  ignores the neutrals and reads `BrandTheme.accentSource` (the pack's unfiltered accents,
  label colours and `brand.hue`, persisted and re-validated with the theme), so a weak accent
  is corrected and a missing scheme is derived per §3.4. Shrinking `TOKEN_MAP` to the accent
  family (§3.1) remains, with the screen adoption (F3).
- **F3 Screen adoption.** Screens move from `usePalette()` to `useDesign()` and the kit one by
  one. Done in the app shell (§8): the root mounts `<DesignProvider>`, and `usePalette()` is now
  a view of the design tokens, so no screen renders the pack's web neutrals any more.
- **F4 New dependencies** (§6.3): `expo-linear-gradient`, `expo-glass-effect`, `expo-symbols`
  (+ `@expo-google-fonts/material-symbols-rounded` for Android), `expo-haptics` and
  `react-native-keyboard-controller` landed with the shell; `expo-blur` and `expo-image` come
  with the screens that need them.

## 8. App shell and component kit (as built)

Landed on `feat/redesign-shell`:

- **One design app-wide.** `src/app/_layout.tsx` mounts `<DesignProvider>` (scheme, product
  tokens, the corrected workspace accent, accessibility modifiers) above the navigation theme,
  so headers, the tab bar tint and the status bar follow the same tokens as the screens.
  `usePalette()` (`src/constants/use-palette.ts`) maps the eight legacy names onto the
  semantic tokens (plus `inputBorder` = `separatorStrong` and `field` = `surfaceSunken`).
- **Settings → Appearance** (System / Light / Dark, `src/state/appearance.ts`): a device item
  (`az.appearance`) applied with `Appearance.setColorScheme`, so the native chrome follows it.
- **Navigation.** Native tabs (Liquid Glass on iOS 26, minimising on scroll behind `TAB_BAR_MINIMIZES`,
  sidebar on iPad; M3 navigation bar with the `accentSoft` indicator on Android): Home, Chats,
  Marketplace, Search (§4.12). Chats and Marketplace have no title (`untitledTabOptions`: the tab
  bar names them), Search has a large one (`largeTitleOptions`); each has the avatar
  (`HeaderAvatar`, opens Settings) in the leading slot; the Search tab has the native header search
  (`searchBarOptions`). Header
  actions are `headerActionOptions`: native SF Symbol bar buttons with system badges on iOS 26,
  48 dp icon buttons with in-frame badges on Android and older iOS. The project switcher
  (`ProjectChip`, same chip on every platform: the project name and a chevron) is in the middle
  of the Chats bar (`projectSwitcherOptions`); at accessibility text sizes it is the first line of
  the list. The workspace host stays
  visible: the inline title (`WorkspaceTitle`) or, on a tab, `WorkspacePill`
  (Settings is a pushed screen with the inline title, and its Workspace row). One title and one address per screen.
- **Keyboard and insets.** The chat uses `react-native-keyboard-controller`'s
  `KeyboardAvoidingView` with `automaticOffset` (no hard-coded header offset); the composer
  pads by the bottom safe area when the keyboard is down. Android: `predictiveBackGestureEnabled`
  is on, `softwareKeyboardLayoutMode: 'resize'`, edge-to-edge.
- **Type ramp everywhere.** No `fontSize`/`lineHeight` outside `src/design` and `src/ui`
  (`src/ui/noHardcodedFontSize.test.ts`); styles spread `ramp.<role>` or use `<Text variant>`.
  A spread role carries size, line height and face but no weight (a style sets its own), so
  Android's medium label roles never turn paragraph copy medium; `<Text variant>` keeps the
  role's weight.
- **Kit (`src/ui/`).** `Text`, `Icon` (SF Symbols / Material Symbols Rounded, one semantic map
  in `src/ui/icons.ts`), `haptic()`, `Button`, `IconButton`, `Badge`, `Chip`/`ChipRow`,
  `SegmentedControl`, `ListSection`/`ListRow`, `Card`, `ActionCard`, `ArrowButton`, `IconTile`,
  `GlassSurface`, `GradientBackground`, `EmptyState` (Elitea mark), `Avatar` (initials tones proven
  4.5:1, agent Elitea-mark fallback), `sheetOptions` (native form sheet / M3 bottom sheet). Touch
  targets are tested (`src/ui/kit.test.tsx`).
- **Design gallery** (`/design-gallery`, `__DEV__` only, Settings → About → Design gallery):
  every component, with a preview scheme and sample brands (magenta, green, lemon) run through
  the real correction. `elitea://design-gallery?scheme=dark&brand=green` opens it directly.
  More `__DEV__` fixture routes: `/design-tabs/chats` (the native tab shell with sample
  chats: avatar, bar button with a badge, project switcher, workspace pill, the
  Message bar; the rows are the real `ConversationRow`), `/design-tabs/search` (the Search tab:
  the real `SearchView`, `?q=` runs the real on-device search), `/design-settings` (the real
  `SettingsList` with sample values, pushed from the sample avatar, so its screenshots show the
  shipped screen) and
  `/design-composer` (the real `Composer` on the keyboard, same keyboard handling as
  `/c/[id]`); both take `?brand=default|magenta|green|lemon`. `/design-sheet` shows `sheetOptions`.

## 9. Entry and Home (as built)

Landed on `feat/redesign-entry-home`:

- **Signed-out screens** share `EntryScreen` (`src/features/entry/`): the gradient ground, every
  safe area, keyboard-controller insets, one centred column.
  - Connect (`ConnectWelcome`): the Elitea mark hero (smaller at accessibility sizes and while typing),
    "Meet Elitea AI", ONE primary action. The address field opens in place, already open when
    the address is known. The QR button is gone until a scanner exists (App Review 2.1).
  - Confirm (`ConnectConfirm`): no Elitea mark; the workspace logo (or a monogram tile), its name, the
    host as the largest text, an inset list (connection, workspace, operated as, version). The
    pack's accent is not applied yet.
  - Sign-in (`SignInView`): the Elitea mark and the workspace logo in SEPARATE tiles, "Sign in to
    {name}", the host in a chip, one filled button in the workspace accent. Developer sign-in sits
    behind "Other sign-in options".
  - Lock (`LockView`): the Elitea mark, "Elitea AI is locked", the workspace host and mark, "Unlock with
    Face ID / Touch ID / fingerprint" (`deviceAuth.biometry`), the wipe as a small plain button
    that confirms first. Update (`UpgradeView`) and the privacy cover use the same ground.
- **Home** is the first tab (`(app)/(tabs)/(home)`, the `/` route; Chats moved to `/chats`):
  `HomeView` + `homeHeaderOptions`. A transparent bar with the user's initials avatar (opens
  Settings: the same `HeaderAvatar` every tab has) and the bell with its badge; the inline "Home" appears once the greeting scrolls
  away. The workspace pill reads "Name · Project" over the host (unbranded: "host · Project" on one
  line, so the first segment is always the workspace) and opens the project sheet. The
  greeting names the user ("who am I" `name`, kept in memory only). Starting a chat is the Message
  bar above the tabs (§4.12), not a box on Home: Dictate and Attach hand the new conversation a
  one-time action in memory (`IntentHandoff.then`, `src/features/messageBar/newChat.ts`), so a URL
  can never start the microphone or a picker. Up to five recent chats; the Elitea mark empty state
  when there are none.
- **Chats** (`ConversationList`): inset-grouped sections, Pinned first (client contract 1.4), then
  by local day (Today, Yesterday, Previous 7 days, Earlier). Row actions are in §13.
- **Switchers** are native sheets with detents (`sheetOptions`, Done for VoiceOver): projects by
  NAME under the active workspace (never "Project #id"), workspaces each with its mark in its
  OWN corrected accent (`WorkspaceSummary.brand`, `markTint`).
- **Hue-only brands.** A pack whose `brand.hue` left the product default's while its scheme
  records still state the default's `primary.main` is read the way the web brand editor writes
  it: the leftover primary is dropped and the hue drives the accent (`packAccentSource`); a pack
  that says `default` but carries another hue is that workspace's brand (`isProductDefault`).
  This was the "second workspace hue not applied".
- **Previews** (`__DEV__`): `/design-tabs/home` (also `?empty=1`, `?offline=1`),
  `/design-entry?screen=connect|address|add|confirm|sign-in|lock|lock-failed|upgrade`,
  `/design-workspaces`, `/design-projects`; all take `&brand=magenta|green|lemon` and render
  the real views (D2).


## 10. Chat (as built)

Landed on `feat/redesign-chat`:

- **Frame** (`ThreadLayout`): the transcript on the flat `background`, the floating glass composer
  over its bottom edge (the transcript scrolls under the glass; its newest row is padded by the
  composer's measured height), toasts / the reading-aloud pill / notes and the "jump to latest"
  glass button floating above the composer. Keyboard-controller `KeyboardAvoidingView` with
  `automaticOffset`; the composer pads by the bottom safe area when the keyboard is down and rides
  the IME insets on Android (edge-to-edge). Transient confirmations are toasts (`Toast`), not
  alerts: attach success is silent, refusals are a dismissible note above the composer.
- **Bubbles** (`MessageBubble`, rows in `ThreadRows.tsx`): mine right, `bubbleUser`, 84 % wide at
  most, radius 22 with the 6 corner on my side; answers full width with the avatar column (28),
  the "Agent · 9:41" line above and the 6 corner on the agent's side. A plain-text message is one
  VoiceOver element with a "Message actions" accessibility action; an answer keeps its markdown
  links reachable and carries the action row.
- **Assistant avatar** (`AssistantAvatar`, `useAgentIconUri`): the addressed agent's own icon
  (`version_details.meta.icon_meta.url`, downloaded like Discover's: redirects refused, raster bytes
  only), else the Elitea mark for the primary agent or a model chat, else a monogram. Labelled
  by the agent; decorative next to the name line.
- **Action row** (`AnswerActions`): copy, like, dislike, read aloud | regenerate, "…". Copy needs
  `allow_share_out`; like/dislike client contract 1.3 and a persisted answer (toggles, filled
  glyph in the accent; dislike opens the menu on the optional comment); regenerate only on the
  newest answer when the screen can. At accessibility sizes only "…" remains. Long press (or "…")
  opens the full menu (`MessageActionsSheet` on `ActionMenu`: symbol rows, rating, comment). The
  message text is not selectable in place, because the system's Copy menu would open on top
  (`OwnLongPressMenu`); "Select text" in the menu shows it with the selection handles.
- **Markdown**: the type ramp and tokens (body 17 pt on iOS, headings on title roles, links in the
  accent); fenced code is `CodeBlock`: sunken card, language, sideways scroll, copy button only
  with share-out.
- **Tool steps** (`ToolActivity`): a sunken disclosure card, 44 pt summary row, one 44 pt row per
  call with a symbol and a word for its status. **Approval** (`PauseCard`): inline at the end of
  the transcript, `surface` card with a 3 pt `warning` leading edge, a symbol tile, "On {host}",
  Approve filled / Reject `destructiveTonal` / others tonal, approve/reject haptics; no Elitea mark.
- **Composer** (`Composer`): paperclip (iOS action sheet anchored to the button, Android
  `ActionMenu`), the input ("Message {agent}…"), mic, send (accent circle, sunken when disabled)
  or stop (`textPrimary` circle). The target chip and the attachment tray (56 pt thumbnails,
  `xmark.circle.fill` remove, which cancels a file still uploading, tap a failed file to retry) sit inside the glass above the input.
- **Dictation** (`DictationPanel`, `VoiceOrb`): the listening state is a glass card above the
  composer with a red-dot "Listening" pill, the orb (a flat SVG disc in the signal colour; breathes
  and scales with the microphone level from `volumechange`; a static ring that steps with the
  level under Reduce Motion), the words heard, and keyboard / stop / cancel (cancel restores the
  text typed before dictation). Recognition stays on the device.
- **Thinking / streaming**: three bobbing dots in the answer bubble with "Thinking…" (static under
  Reduce Motion), then the words flow in: each fades in over 420 ms, the speed follows the
  stream, and the height grows smoothly (`useSmoothText`, `fadeIn`, `SmoothHeight`). Half-written
  marks (`**bol`) never show. Under Reduce Motion the text shows as it arrives.
- **Empty conversation** (`ChatEmptyState`): on the gradient, the agent's icon or the Elitea mark,
  "Ask {agent} anything", its welcome message, and its conversation starters (model chats: four
  generic ones) as glass suggestion cards that put the text in the composer (never sent alone).
- **#56**: a pending iOS autocorrection committed after Send (`keyboardCommit.ts`) is the keyboard
  finishing the sent message, so the input is still cleared.
- **Preview** (`__DEV__`): `/design-chat?state=conversation|empty|thinking|streaming|approval|dictation|compose&brand=magenta|green|lemon`
  renders the real components (D2, `fixtureParity.test.tsx`).

## 11. Secondary screens (as built)

Landed on `feat/redesign-secondary`:

- **Discover** (`DiscoverView`): the public agents as cards (agent icon or monogram tile 44, the
  circular arrow as a visual, name as headline, two lines of description, category and tags) in a
  grid of 2 columns on a phone and up to 4 on an iPad, one column at accessibility sizes, or as an
  inset-grouped list (the bar's grid/list button; a list row keeps the category and up to three tags,
  and its label reads the tags). Category filter chips appear when the catalogue
  has more than one category. Searching the agents is the Search tab's job (the field that stood
  here is gone; the category chips and the grid/list button stay). Each card is ONE button labelled "name, category, description". The Elitea mark only on the
  empty states; an icon-less catalogue gets monograms (§5, never a wall of Elitea marks).
- **Agent sheet** (`PublicAgentView`, `/discover/[id]`): a sheet with detents and Done that opens at
  full height (`sheetOptions(design, 'detail')`: half and full detents, initial full, so Start chat is
  in view; the list switchers still open at half); icon 72,
  name (title2), "Agent · version v1", tags, the description (selectable), the welcome message on a
  sunken card, ONE filled "Start chat" with the project it lands in, starters as list rows. No Elitea mark.
- **Notifications** (`NotificationsView`): sections by local day, a type symbol in a tinted circle
  (`notificationIcon`), the server's one-line detail, an accent dot AND "unread" in the label, link
  role plus chevron only on rows that open a conversation, swipe left to dismiss (also the row's
  accessibility action), kit filter chips, "Mark all as read" and "Clear all" above the list, equal security signals on one row with their number, while anything is
  unread. At accessibility sizes a row stacks (symbol, age and chevron on top, then the full-width
  title and detail). Ages older than a week are the local calendar date in the user's locale
  ("Sep 25"), never a UTC ISO date. Empty: the mark and "You're all caught up". Error: no Elitea mark, Try again.
- **Settings** (`SettingsList`): an account row (initials avatar, name), the
  workspace row with its name over the host (never the name alone), Appearance, Security (device
  lock, screenshots, **Signed-in devices**), Usage, Memory, one About row ("About Elitea AI" with the
  version; the privacy policy, Support and IT support are on that screen only), and Log out as its own destructive row (its question says that this device's data is deleted).
- **Signed-in devices** (`DevicesView`, `/devices`; `listNativeDevices` / `revokeNativeDevice`): this
  device apart with no sign-out of its own, the other devices with platform, app version and last
  activity; each has a visible **Sign out** button (its own accessibility element), with the swipe
  as the shortcut and the row's accessibility action; either way a destructive confirmation names
  the host first. Online only, in memory only. No Elitea mark (security surface).
- **Memory** (`MemoryView`): one inset-grouped section, a visible **Delete** button on each memory
  with swipe as the shortcut (a swipe is never the only way, HIG), an "Off" badge with a
  symbol, "Clear all memories" as a destructive row (confirms first); the Elitea mark on the empty state.
- **Usage** (`UsageView`): a section with a meter per scope (accessibility value 0–100), a warning row
  with a symbol and words, the period as the footer.
- **About** (`AboutView`, `/about`): the Elitea mark at 112, decorative.
- **New chat**: the thread frame (empty state, composer, target chip); the chip opens the list:
  Cancel beside a sunken search field, agents and models as inset-grouped sections (agent
  monograms, a cpu tile for models), "Create an agent" below them.
- **Sheets inside the chat**: participants and tool details use the kit (header buttons, avatars,
  segmented control, code role, banners with symbols). The ask-user chips use the chip tokens.
- **Widgets and Live Activity**: the flat ground and the signal colour per scheme in full colour (pinned
  to the token values by a test), the system ground and tint on accented / clear home screens, text
  styles only (Dynamic Type, capped at xLarge on the home screen so a 158 pt widget never clips its
  counts; the small widget puts unread and running on one line), the waiting count as a rounded hero
  number; the Live Activity takes the
  dark accent and night surface in dark mode.
- **States**: Chats with no connection and nothing saved shows "You're offline" with the Elitea mark (§4.9);
  failures never show the Elitea mark. A status screen centres its buttons (`ButtonAlignmentContext`).
- **Rows with a control at their end** (`ListRow` with `trailing` and no `onPress`): the control is its
  own accessibility element, outside the row's label group, so VoiceOver can focus it (participants'
  Remove). Rows that add in place (Add people / Add agent) pass `chevron={false}`; a row that is
  already there is disabled, not "selected". A row that is starting work stays at full opacity.
- **Previews** (`__DEV__`): `/design-secondary?screen=discover|discover-list|discover-empty|discover-error|
  discover-unavailable|notifications|notifications-empty|memory|memory-empty|devices|about|offline|error`
  and `/design-secondary/agent` (the sheet), all with `&brand=magenta|green|lemon`; `/design-tabs/discover`
  and `/design-settings` render the real views (D2, `fixtureParity.test.tsx`).

## 12. Audit inventory: closed and open (phase-B checklist)

Status of every item of the phase-A audit (`scratchpad/design/audit.md`) after the five redesign
packages (shell #57, entry/home #58–#59, chat #60, secondary screens). **Closed** means the fix is in
the code and covered by a test or a preview; **open** items say why.

### Cross-cutting (X1–X18)

| # | Item | Status |
|---|---|---|
| X1 | Semantic tokens per scheme, brand overrides only the accent family | Closed (§7, `tokens.test.ts`) |
| X2 | Type ramp, no hard-coded `fontSize` | Closed (`noHardcodedFontSize.test.ts`; widgets use SwiftUI text styles) |
| X3 | Fixed heights next to scalable text | Closed (minHeight everywhere in the kit; AX layout switch at 1.35) |
| X4 | Emoji / Unicode icons | Closed (`Icon`, one semantic map in `src/ui/icons.ts`) |
| X5 | Text header actions | Closed (native bar items, `headerActionOptions`; text only for Done / Cancel) |
| X6 | Bordered chip inside the glass capsule | Closed (§8) |
| X7 | Haptics | Closed (`haptic()` for send, copy, approve/reject, chips, swipe threshold) |
| X8 | Alerts for non-critical information | Mostly closed: attach success is silent, toasts replace info alerts. **Open:** the "Couldn't delete the chat" alert after a failed delete, and the attach-button disabled reason (`AttachmentTrayView`), are still alerts. Destructive confirmations stay alerts by design (HIG). |
| X9 | Custom bottom sheets | Closed (native sheets with detents via `sheetOptions`; `ActionMenu` for symbol menus) |
| X10 | Page sheets with hand-made headers | Partly closed: the switchers and the agent sheet are routes with native headers. **Open:** participants, tool details and the approval editor are still RN `pageSheet` modals (kit-styled headers, Back/Done buttons, 44 pt targets); making them sheet routes is a navigation change, not a restyle. |
| X11 | Hand-drawn segmented control | Closed (`SegmentedControl`, also in tool details) |
| X12 | Text links, tappable vs not | Closed (no `Text onPress`; rows that do nothing have no press state or chevron) |
| X13 | No pressed / ripple states | Closed (kit rows, cards, chips, buttons) |
| X14 | `Linking.openURL` for links | Closed for privacy and support (`WebBrowser`). **Open by decision:** "Open in web" for a toolkit sign-in still opens the system browser, where the user's web session lives. |
| X15 | Pure-black dark | Closed (plum night tokens) |
| X16 | Black on magenta | Closed (`correctAccent`, §3.3) |
| X17 | Android dynamic colour | Decided: the workspace brand wins, else the product default (§3.4); no "Match system colours" option in v1. |
| X18 | iPad locked to portrait | Mostly closed (#15): iPad turns every way and is resizable (`ios.requireFullScreen: false`: all four `~ipad` orientations, Split View, Stage Manager; phones stay portrait, pinned by `scripts/ipad-orientation.test.mjs`). Chats is two panes at ≥ 700 pt (`src/features/chats/twoPane.ts`), the phone stack below. **Open:** hardware-keyboard shortcuts and the ⌘-hold overlay need native `UIKeyCommand`s (#66); on-device check of rotation and the Split View sizes. |

### Per screen

| Screen / surface | Status |
|---|---|
| 2.1 Root, splash, status | Closed (Elitea splash light/dark, branded `StatusScreen`) |
| 2.2 Connect | Closed (§9; QR hidden until a scanner exists) |
| 2.3 Connect confirmation | Closed (§9) |
| 2.4 Sign in | Closed (§9; developer sign-in behind "Other sign-in options", `__DEV__` only) |
| 2.5 Lock | Closed (§9) |
| 2.6 Update required | Closed (§9) |
| 2.7 Privacy cover | Closed (splash-matching ground, Elitea mark) |
| 2.8 Home / Chats | Closed (§9). **Open:** pinned chats and a context menu need contract support (no pin/rename yet). |
| 2.9 Project switcher | Closed (sheet with detents, Done, checkmark rows) |
| 2.10 New conversation | Closed (this package: Cancel, search field, sections, avatars). The search is an in-content field, not `headerSearchBarOptions`, because a modal's search bar hides under the iOS 26 sheet chrome. |
| 2.11 Conversation | Closed (§10). **Open:** the full-screen `/voice` route and the nav-title menu (listed in #60). |
| 2.12 Notifications | Closed (this package) |
| 2.13 Settings | Closed (this package; app-icon switch since #58) |
| 2.14 Participants sheet | Closed visually (avatars, kit). Open: native sheet route (X10). |
| 2.15 Suggestion strip | Closed (rows grow with text, 52 pt minimum) |
| Discover (new) | Closed (this package) |
| Signed-in devices (new) | Closed (this package) |
| Widgets / Live Activity | Closed for colour and type (this package). Their layouts are checked from the serialised widget source; a simulator home screen cannot be captured headlessly. |

### Review findings on the secondary package (S1–S9, F1–F6)

| # | Finding | Status |
|---|---|---|
| S1 | Status-screen buttons sat at the left gutter | Closed (`ButtonAlignmentContext`; `kit.test.tsx`) |
| S2 | Notification rows kept a horizontal layout at AX sizes | Closed (stacked row; `notificationsScreen.test.tsx`, `notificationRowLayout.test.tsx`) |
| S3 | Device rows reflowed by string length at AX sizes | Closed (AX layout switch, no flexWrap; `devicesView.test.tsx`) |
| S4 | Older ages as an unlocalised UTC ISO date | Closed (`formatAge` → local date via `Intl`; `time.test.ts`) |
| S5 | Agent sheet opened at half with Start chat below the fold | Closed (`'detail'` sheet size, initial full) |
| S6 | Tag capsules invisible on the dark agent sheet | Closed (`TagList on="elevated"`; `tagList.test.tsx`) |
| S9 | Device sign-out and memory delete only by swipe | Closed (visible Sign out / Delete, swipe as shortcut) |
| F1 | VoiceOver could not reach a participant's Remove | Closed (`ListRow` splits an interactive trailing out of the group) |
| F3 | Add rows showed a navigation chevron; present rows read "selected" | Closed (`chevron={false}`, no `selected`) |
| F4 | The busy row was dimmed with its spinner | Closed (busy, not disabled; `publicAgentView.test.tsx`) |
| F5 | Discover list dropped the category and tags | Closed (`ListRow footer`, tags in the label) |
| F6 | Small widget could clip its counts at large text | Closed in layout (cap at xLarge, one counts line; `CountsWidget.test.ts`). Not captured on a home screen. |

### Platform configuration (§3 of the audit)

| Item | Status |
|---|---|
| App icon (Icon Composer) and Android adaptive + monochrome | Closed (foundation, `docs/assets.md`) |
| Predictive back | Closed (`predictiveBackGestureEnabled: true`) |
| Edge-to-edge insets | Closed in code (safe-area insets on every screen, IME insets on Android). **Open:** not verified on an Android 16 device or emulator; Android is not built on this machine. |
| Splash | Closed |
| Alternate icons | Removed (one Elitea icon, §3.6) |
| Microphone | Closed (on-device dictation, #60) |

### Phase-B verification checklist (audit §6)

| Check | Status |
|---|---|
| iOS Light, Dark, a branded workspace on every screen | Done (simulator screenshots per package; this package: `scratchpad/redesign/secondary-*.png`) |
| Dynamic Type at the largest accessibility size | Done for the key screens of each package (AX5) |
| Bold Text, Reduce Transparency, Increase Contrast | Covered by `resolve.test.ts` (opaque glass, strong separators); not screenshot |
| VoiceOver labels and rotor headings | Covered by screen tests (labels, roles, actions); not run with VoiceOver on a device |
| Keyboard up/down on notched and home-button devices | Notched simulator only |
| Android 16: insets, predictive back, 200 % font, themed icon | **Open:** no Android build on this machine; code paths typed and unit-tested |
| Brands: default, magenta, green, lemon (low contrast, corrected) | Done (`brand.test.ts`, previews) |
| Touch targets asserted by a test | Done (`kit.test.tsx`) |

## 13. Chats list actions and offline search (as built, issue #6)

Landed on `feat/conversation-list`:

- **Sections.** Pinned on top (pinned rows from the loaded pages plus the saved copy's pinned rows,
  so a chat pinned long ago is not stuck on a later page), then by local day. A pinned row has
  the pin glyph in `secondary` as its leading element and "pinned" in its spoken label, never the
  glyph alone (§4.4).
- **Swipe actions (§4.11).** iOS: the leading swipe toggles Pin/Unpin (`secondarySoft` fill,
  `secondarySoftOn` icon and label, a proven pair), the trailing swipe opens Archive
  (`secondarySoft`) and Delete (`danger`) as buttons, and a full swipe archives. Delete always
  asks first (the system alert); both offer an Undo. Without the archive permission (or before
  client contract 1.10) the trailing swipe is Delete alone. Android: one trailing swipe, Archive
  where it is possible, else Delete; the rest is in the long-press menu. Home's recent chats have
  the same trailing swipe and long press; Pin has no swipe there (Home does not show pins). The
  threshold haptic plays once when a swipe crosses it (§1.10). `SwipeActions` is the two-sided
  sibling of `SwipeToDelete`.
- **Long press** opens `ActionMenu` with Pin/Unpin, Rename and Delete; the same three are the
  row's accessibility actions (`pin`, `rename`, `delete`).
- **Delete** asks, then the row leaves with a floating "Chat deleted · Undo" (`UndoToast`, glass,
  announced, Undo is a real button) for 6 s (12 s with a screen reader) before it is sent. Leaving
  the screen or deleting another chat sends the waiting one (it was confirmed).
- **Rename** is a native sheet (`/rename`, `sheetOptions(design, 'half')`) with Cancel and Save in
  its bar and one field (Return saves; Save is off for a blank or unchanged name). Preview:
  `/design-rename?name=…`.
- **Queued, offline too.** Rename, pin and delete are queued in the encrypted store
  (`conversation_ops`) and the list shows them at once; they are sent when the workspace can take
  them (reconnect, foreground, unlock) with backoff, and a refused one is dropped with an alert
  while the list returns to what the server says. Without an offline store they are sent at once.
- **Search** is the Search tab's field now (screens.md §3a), over titles AND message text through the
  FTS5 index inside the SQLCipher store (`src/db/search.ts`), the same online and offline (the
  workspace offers no conversation search, so the tab says the chats are searched on this device
  only). Results are the Chats group above the Marketplace group; a message hit shows the matched passage
  under the title (footnote, matched words emphasized: weight, not colour alone). Without a store
  it falls back to the title filter over the loaded rows.
- **Gating.** Pin and Rename appear only when discovery says `client_contract` >= 1.4; Delete
  and search do not depend on it.
- **Previews:** `/design-tabs/chats` (sample pins; `?undo=1` shows the toast) and
  `/design-tabs/search` (`?q=lisbon` types a query and runs the real FTS5 search over a throwaway
  SQLCipher database on the device),
  `/design-rename`; both take `?brand=`.

