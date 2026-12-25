/**
 * Who a notification route reaches (E5.6d, issue 2673): the holders of a
 * permission (the default route), administration roles, or named people.
 * Named people are stored as user ids; the picker shows their names through
 * the Users lookup (`GET /admin/auth_users/administration`) and never sends
 * or keeps a name. A stored id the lookup does not return is shown by id.
 *
 * Every recipient is told only about the signals they may see (the
 * dispatcher's check, not this form's): the line under the field says so.
 */
import { useState, type ReactNode } from 'react';

import Autocomplete from '@mui/material/Autocomplete';
import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';
import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { shortId } from '@/shared/ui/IdText';

import { useAdministrationRoles } from './api/adminRoleOptionsApi';
import { useAdminUsers } from './api/adminUsersApi';
import { recipientVisibilityText } from './securitySignalRoutesCopy';
import type { RecipientKind, RouteForm } from './securitySignalRoutesModel';

const USER_PAGE = 20;

interface Person {
  readonly id: string;
  readonly name: string;
}

interface PartProps {
  readonly form: RouteForm;
  readonly disabled: boolean;
  readonly onChange: (form: RouteForm) => void;
}

function RolesPicker({ form, disabled, onChange }: PartProps): ReactNode {
  // The role names come from the permission matrix when the caller may read
  // it; otherwise the field still takes a typed name.
  const roles = useAdministrationRoles();
  const options = (roles.data ?? []).map((role) => role.name);
  return (
    <Autocomplete multiple freeSolo disabled={disabled} options={options} value={[...form.roles]}
      onChange={(_event, next) => onChange({ ...form, roles: next.map((entry) => entry.trim()).filter((entry) => entry !== '') })}
      renderInput={(params) => (
        <TextField {...params} size="small" label={t('pages.admin.securityRoutes.field.roles', 'Roles')}
          slotProps={{ ...params.slotProps, htmlInput: { ...params.slotProps.htmlInput, 'data-testid': 'security-route-roles' } }} />
      )}
    />
  );
}

function PeoplePicker({ form, disabled, onChange }: PartProps): ReactNode {
  const [search, setSearch] = useState('');
  const [known, setKnown] = useState<ReadonlyMap<string, string>>(new Map());
  const users = useAdminUsers({ limit: USER_PAGE, offset: 0, search: search === '' ? undefined : search });
  const found: Person[] = (users.data?.rows ?? []).map((row) => ({ id: row.id, name: row.name === '' ? row.email : row.name }));
  const nameOf = (id: string): string =>
    known.get(id) ?? found.find((person) => person.id === id)?.name ?? t('pages.admin.securityRoutes.userById', 'User {{id}}', { id: shortId(id) });
  const selected: Person[] = form.userIds.map((id) => ({ id, name: nameOf(id) }));
  return (
    <Autocomplete multiple disableCloseOnSelect disabled={disabled} options={found} value={selected}
      getOptionLabel={(person: Person) => person.name}
      isOptionEqualToValue={(option, value) => option.id === value.id}
      loading={users.isFetching}
      onInputChange={(_event, next) => setSearch(next)}
      onChange={(_event, next) => {
        setKnown(new Map([...known, ...next.map((person) => [person.id, person.name] as const)]));
        onChange({ ...form, userIds: next.map((person) => person.id) });
      }}
      renderValue={(values, getItemProps) =>
        values.map((person, index) => <Chip {...getItemProps({ index })} key={person.id} size="small" label={person.name} />)
      }
      renderInput={(params) => (
        <TextField {...params} size="small" label={t('pages.admin.securityRoutes.field.users', 'People')}
          placeholder={t('pages.admin.securityRoutes.field.usersSearch', 'Search by name or e-mail')}
          slotProps={{ ...params.slotProps, htmlInput: { ...params.slotProps.htmlInput, 'data-testid': 'security-route-users' } }} />
      )}
    />
  );
}

export function SecuritySignalRouteRecipients({ form, disabled, onChange }: PartProps): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1 }} data-testid="security-route-recipients">
      <TextField select size="small" disabled={disabled} value={form.recipientKind}
        label={t('pages.admin.securityRoutes.field.recipientKind', 'Recipients')}
        onChange={(event) => onChange({ ...form, recipientKind: event.target.value as RecipientKind })}
        slotProps={{ htmlInput: { 'data-testid': 'security-route-recipient-kind' } }}
      >
        <MenuItem value="permission">{t('pages.admin.securityRoutes.kind.permission', 'Holders of a permission')}</MenuItem>
        <MenuItem value="roles">{t('pages.admin.securityRoutes.kind.roles', 'Roles')}</MenuItem>
        <MenuItem value="users">{t('pages.admin.securityRoutes.kind.users', 'Named people')}</MenuItem>
      </TextField>
      {form.recipientKind === 'permission' ? (
        <TextField size="small" disabled={disabled} value={form.permission}
          label={t('pages.admin.securityRoutes.field.permission', 'Permission')}
          onChange={(event) => onChange({ ...form, permission: event.target.value.trim() })}
          slotProps={{ htmlInput: { 'data-testid': 'security-route-permission' } }} />
      ) : null}
      {form.recipientKind === 'roles' ? <RolesPicker form={form} disabled={disabled} onChange={onChange} /> : null}
      {form.recipientKind === 'users' ? <PeoplePicker form={form} disabled={disabled} onChange={onChange} /> : null}
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="security-route-visibility">
        {recipientVisibilityText()}
      </Typography>
    </Box>
  );
}
