/**
 * The administration roles of one person, as a multi-select (ADR-0059 R0.8c,
 * issue 2586).
 *
 * The menu edits a draft; closing it saves when the result differs from what
 * the person holds, so choosing two roles sends ONE `set_admin_role` with both
 * (`role_names`, the whole set). The result is the roles held at close with
 * this menu's ticks and unticks applied, so a change another administrator
 * made meanwhile is not undone. Every role the person holds is shown, also a
 * role the picker would not offer (one that holds nothing), so it can be
 * taken away.
 *
 * The Users page disables nothing for the caller's own permissions: the
 * server refuses a role the caller may not give or take, and the page shows
 * why. The Access page (R3.9b, issue 2615) passes `refusals`, the server's
 * own answer from `GET /console/access/role-definitions`: a refused role is
 * shown disabled with the reason, ticked or not, so it can be neither given
 * nor taken here. Nothing in this component decides a refusal.
 */
import { useState } from 'react';

import Box from '@mui/material/Box';
import ListItemText from '@mui/material/ListItemText';
import MenuItem from '@mui/material/MenuItem';
import Select from '@mui/material/Select';

import { t } from '@/shared/i18n';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';

import { adminRoleDescription, adminRoleLabel } from './adminRoleCopy';
import { isOfferedRole, type AdministrationRole } from './api/adminRoleOptionsApi';

export interface AdminUserRolesSelectProps {
  readonly held: readonly string[];
  readonly roles: readonly AdministrationRole[];
  readonly disabled: boolean;
  readonly onSave: (roleNames: string[]) => void;
  /** Role name → why the caller may not give or take it (the server's answer). */
  readonly refusals?: ReadonlyMap<string, string> | undefined;
  /** Which roles the menu lists besides the held ones; the Users page's rule by default. */
  readonly offered?: ((role: AdministrationRole) => boolean) | undefined;
}

/** The offered roles, then any held role the matrix does not offer. */
function optionsFor(
  held: readonly string[],
  roles: readonly AdministrationRole[],
  offered: (role: AdministrationRole) => boolean = isOfferedRole,
): AdministrationRole[] {
  const options = roles.filter((role) => offered(role) || held.includes(role.name));
  for (const name of held) {
    if (!options.some((role) => role.name === name)) {
      options.push({ name, builtIn: false, marker: null, displayName: undefined, holdsPermissions: false });
    }
  }
  return options;
}

function sameSet(left: readonly string[], right: readonly string[]): boolean {
  return left.length === right.length && left.every((name) => right.includes(name));
}

/**
 * What the person holds after the menu closes: the roles held NOW, with the
 * ticks and unticks made since it opened. A role someone else gave or took
 * while the menu was open is kept as they left it, so a whole-set save does
 * not undo their change.
 */
function mergedSet(held: readonly string[], opened: readonly string[], draft: readonly string[]): string[] {
  const added = draft.filter((name) => !opened.includes(name));
  const removed = new Set(opened.filter((name) => !draft.includes(name)));
  return [...new Set([...held, ...added])].filter((name) => !removed.has(name));
}

interface MenuState {
  /** What the person held when the menu opened. */
  readonly opened: readonly string[];
  readonly draft: string[];
}

export function AdminUserRolesSelect({ held, roles, disabled, onSave, refusals, offered }: AdminUserRolesSelectProps) {
  const [menu, setMenu] = useState<MenuState | null>(null);
  // The set last sent, shown while the save is in flight (`disabled`) so the
  // cell does not snap back to the old roles until the listing refetches.
  const [sent, setSent] = useState<string[] | null>(null);
  const shown = menu?.draft ?? (disabled && sent !== null ? sent : [...held]);
  const options = optionsFor([...new Set([...held, ...shown])], roles, offered);
  const byName = new Map(options.map((role) => [role.name, role]));
  const label = (name: string) => adminRoleLabel(name, byName.get(name));

  const close = () => {
    if (menu !== null) {
      const next = mergedSet(held, menu.opened, menu.draft);
      if (!sameSet(next, held)) {
        // The options' order, so the request does not depend on the click order.
        const ordered = optionsFor(next, roles, offered).map((role) => role.name).filter((name) => next.includes(name));
        setSent(ordered);
        onSave(ordered);
      }
    }
    setMenu(null);
  };

  return (
    <Box onClick={(event) => event.stopPropagation()} sx={{ width: '100%' }}>
      <Select<string[]>
        multiple
        size="small"
        displayEmpty
        open={menu !== null}
        onOpen={() => setMenu({ opened: [...held], draft: [...held] })}
        onClose={close}
        value={shown}
        disabled={disabled}
        inputProps={{ 'aria-label': t('pages.admin.users.column.adminRoles', 'Administration roles') }}
        onChange={(event) => {
          const next = event.target.value;
          const draft = typeof next === 'string' ? next.split(',') : next;
          setMenu((current) => (current === null ? current : { ...current, draft }));
        }}
        renderValue={(selected) =>
          selected.length === 0 ? t('pages.admin.users.role.none', 'None') : selected.map(label).join(', ')
        }
        sx={{ width: '100%' }}
      >
        {options.map((role) => {
          const refusal = refusals?.get(role.name);
          return (
            <MenuItem
              key={role.name}
              value={role.name}
              disabled={refusal !== undefined}
              data-testid={`admin-role-option-${role.name}`}
              sx={{ maxWidth: '28rem', whiteSpace: 'normal' }}
            >
              <BaseCheckbox size="small" checked={shown.includes(role.name)} />
              <ListItemText primary={label(role.name)} secondary={refusal ?? adminRoleDescription(role)} />
            </MenuItem>
          );
        })}
      </Select>
    </Box>
  );
}
