// ADR-0062 Amendment 2: a DOM query is not a style selector.
export const isEditing = (target: Element) => target.closest('.MuiDataGrid-cell--editing') !== null;
