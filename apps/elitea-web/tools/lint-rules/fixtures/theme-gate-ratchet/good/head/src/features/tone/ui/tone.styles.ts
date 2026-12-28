export const toneSx = (theme: { vars: { palette: { role: { ai: string } } } }) => ({
  backgroundColor: `color-mix(in srgb, ${theme.vars.palette.role.ai} 16%, transparent)`,
  '&::before': { mask: 'linear-gradient(#fff 0 0)', borderRadius: 'inherit' },
});

export const isEditing = (target: Element) => target.closest('.MuiDataGrid-cell--editing') !== null;
