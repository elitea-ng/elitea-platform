export const badgeSx = {
  color: 'var(--el-palette-primary-main)',
  borderColor: 'var(--el-palette-divider)',
};

// ADR-0062 Amendment 2: a mix of theme colours and the white of a mask are not
// raw colours.
export const badgeTint = (theme: { vars: { palette: { role: { ai: string } } } }) => ({
  backgroundColor: `color-mix(in srgb, ${theme.vars.palette.role.ai} 16%, transparent)`,
  mask: 'linear-gradient(#fff 0 0)',
});

// GREEN half of issue #189: `#130` and `#413` are valid three-digit hex
// strings, but here they are issue references. The rule must not report them.
export const badgeNote = 'Tint moved to a token in (#130). See issue #189.';
export const badgeCase = '#413 — the badge keeps its token after a failed read';
