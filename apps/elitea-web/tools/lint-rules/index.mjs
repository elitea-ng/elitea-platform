/**
 * `elitea` — the local oxlint JS plugin hosting the custom fence rules from
 * spec §3.4 as remapped by decision D2 (oxlint 1.75 has no
 * no-restricted-syntax, so every syntax-shaped fence is a real rule here).
 *
 * Written against the standard ESLint rule API; loaded via `jsPlugins` in
 * .oxlintrc.json. Every rule ships a failing and a passing fixture under
 * tools/lint-rules/fixtures/, proven by scripts/check-gates-selftest.mjs —
 * a rule whose failing fixture passes is a defect (D2 acceptance).
 */
import { adHocFontSize } from './rules/ad-hoc-font-size.mjs';
import { adHocRadius } from './rules/ad-hoc-radius.mjs';
import { formPart } from './rules/form-part.mjs';
import { legacyPaletteId } from './rules/legacy-palette-id.mjs';
import { muiIcon } from './rules/mui-icon.mjs';
import { pageH1 } from './rules/page-h1.mjs';
import { statusChip } from './rules/status-chip.mjs';
import { searchInput } from './rules/search-input.mjs';
import { noAdHocEnvelopeUnwrap } from './rules/no-adhoc-envelope-unwrap.mjs';
import { noExportAll } from './rules/no-export-all.mjs';
import { noImportantSx } from './rules/no-important-sx.mjs';
import { noModeBranch } from './rules/no-mode-branch.mjs';
import { noModuleScopeStore } from './rules/no-module-scope-store.mjs';
import { noMuiInternalSelector } from './rules/no-mui-internal-selector.mjs';
import { noRawColor } from './rules/no-raw-color.mjs';
import { noRawWebstorage } from './rules/no-raw-webstorage.mjs';
import { noStockTypographyVariant } from './rules/no-stock-typography-variant.mjs';
import { noThemePalette } from './rules/no-theme-palette.mjs';
import { noViMock } from './rules/no-vi-mock.mjs';
import { rawPxSpacing } from './rules/raw-px-spacing.mjs';
import { rawSize } from './rules/raw-size.mjs';
import { themeValue } from './rules/theme-value.mjs';

export default {
  meta: {
    name: 'elitea',
    version: '1.0.0',
  },
  rules: {
    'no-raw-color': noRawColor, //             R-T1
    'no-mode-branch': noModeBranch, //         R-T2 (theme-gate grep is the backstop)
    'no-important-sx': noImportantSx, //       R-T5
    'no-mui-internal-selector': noMuiInternalSelector, // R-T6
    'no-theme-palette': noThemePalette, //     R-T7
    'raw-px-spacing': rawPxSpacing, //         R-T9
    'ad-hoc-radius': adHocRadius, //           R-T10
    'ad-hoc-font-size': adHocFontSize, //      R-T11
    'no-stock-typography-variant': noStockTypographyVariant, // R-T13
    'no-export-all': noExportAll, //           R-L4
    'no-module-scope-store': noModuleScopeStore, // R-S2
    'no-vi-mock': noViMock, //                 R-M1
    'no-raw-webstorage': noRawWebstorage, //   STOR-1 (member-expression half, issue #22)
    'no-adhoc-envelope-unwrap': noAdHocEnvelopeUnwrap, // R-A6 (issue #132)
    'form-part': formPart, // R-T17, five kinds of form parts, theme-gate check 10 only (ADR-0062)
    'legacy-palette-id': legacyPaletteId, //   R-T15, theme-gate check 10 only (ADR-0062)
    'mui-icon': muiIcon, //   R-I1, icons from shared/ui/icons, theme-gate check 10 only (ADR-0062)
    'page-h1': pageH1, //   page title by PageHeader, theme-gate check 10 only (ADR-0062)
    'raw-size': rawSize, // R-T19, sizes and border widths, theme-gate check 10 only (ADR-0062)
    'search-input': searchInput, // search fields, theme-gate check 10 only (ADR-0062)
    'status-chip': statusChip, // status by StatusChip, theme-gate check 10 only (ADR-0062)
    'theme-value': themeValue, // R-T18, nine kinds of theme values, theme-gate check 10 only (ADR-0062)
  },
};
