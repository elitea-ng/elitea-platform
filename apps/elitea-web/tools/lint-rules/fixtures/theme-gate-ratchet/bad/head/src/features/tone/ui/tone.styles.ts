export const toneSx = (theme: { palette: { primary: { main: string } } }) => ({
  color: '#c428dd',
  borderRadius: 8,
  borderColor: theme.palette.primary.main,
  '& .MuiDataGrid-cell': { outline: 'none' },
});
