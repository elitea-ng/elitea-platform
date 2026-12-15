/**
 * An agent's model chip (issue 1228; in Thread settings › Models since #3145, one per agent): the model the agent's
 * next turn runs on, with its reasoning effort, drawn as a native pop-up button
 * (`ComposerPicker`, "gpt-5 · High ⌄"), and a menu of the project's chat
 * models, first "the agent's own model" when it is known; for a model that `supports_reasoning`, the effort too.
 * `/model` opens the menu of the lead's (else the composer's agent's) chip.
 *
 * The page hides it when the agent pins its model or the workspace turns
 * the choice off. Choosing here only says what the next turn asks for: the
 * host checks it before the turn starts and the gateway governs it.
 */
import type { Ref } from 'react';

import CheckOutlinedIcon from '@mui/icons-material/CheckOutlined';
import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { REASONING_EFFORTS, type ReasoningEffort, type TurnModelChoice } from '@/shared/desktop/turnModel';
import { t } from '@/shared/i18n';
import { ComposerPicker } from '@/shared/ui/native-composer';
import { MenuDivider, MenuHeader, MenuRow, MenuRowIcon, MenuRowText } from '@/shared/ui/native-menu';

/** One chat model of the project, as the menu offers it. */
export interface ModelOption {
  name: string;
  description?: string | undefined;
  supportsReasoning: boolean;
  reasoningControl?: 'effort' | 'budget' | 'toggle' | 'fixed_on' | 'fixed_off' | undefined;
}

export interface ModelChipProps {
  /** The model the next turn runs on; `null` while the agent's is not known yet. */
  current: string | null;
  effort?: ReasoningEffort | undefined;
  models: readonly ModelOption[];
  onChoose: (choice: TurnModelChoice) => void;
  /** The box holding the chip; `/model` clicks its button. */
  chipRef?: Ref<HTMLDivElement> | undefined;
  /** The agent's own model: the menu's first row goes back to it. */
  own?: string | null | undefined;
}

function effortLabel(effort: ReasoningEffort): string {
  switch (effort) {
    case 'auto':
      return t('workspace.model.effort.auto', 'Auto');
    case 'off':
      return t('workspace.model.effort.none', 'No reasoning');
    case 'low':
      return t('workspace.model.effort.low', 'Low');
    case 'medium':
      return t('workspace.model.effort.medium', 'Medium');
    case 'high':
      return t('workspace.model.effort.high', 'High');
    case 'xhigh':
      return t('workspace.model.effort.xhigh', 'Extra high');
    case 'max':
      return t('workspace.model.effort.max', 'Max');
  }
}

/** "gpt-5 · High", or "Agent's model" before the agent's is known. */
export function modelChipLabel(current: string | null, effort: ReasoningEffort | undefined): string {
  const name = current ?? t('workspace.model.agentDefault', 'Agent’s model');
  return effort === undefined ? name : `${name} · ${effortLabel(effort)}`;
}

function effortMenuRows(
  current: string,
  effort: ReasoningEffort | undefined,
  control: ModelOption['reasoningControl'],
  choose: (choice: TurnModelChoice) => void,
): React.JSX.Element[] {
  const header: React.JSX.Element[] = [
    <MenuDivider key="divider" />,
    <MenuHeader key="effort">{t('workspace.model.effort', 'Reasoning effort')}</MenuHeader>,
  ];
  if (control === 'fixed_on') {
    header.push(
      <MenuRow key="fixed_on" disabled data-testid="model-effort-fixed-on">
        <MenuRowIcon><CheckOutlinedIcon /></MenuRowIcon>
        <MenuRowText>{t('workspace.model.effort.alwaysOn', 'Always on')}</MenuRowText>
      </MenuRow>,
    );
    return header;
  }
  if (control === 'toggle') {
    const isExplicitLevel = effort !== undefined && effort !== 'auto' && effort !== 'off';
    const toggleItems: Array<{ value: ReasoningEffort; label: string; selected: boolean }> = [
      { value: 'auto', label: effortLabel('auto'), selected: effort === 'auto' },
      { value: 'off', label: effortLabel('off'), selected: effort === 'off' },
      { value: 'medium', label: t('workspace.model.effort.on', 'On'), selected: isExplicitLevel },
    ];
    for (const item of toggleItems) {
      header.push(
        <MenuRow key={item.value} selected={item.selected} data-testid={`model-effort-${item.value}`} onClick={() => choose({ name: current, reasoning_effort: item.value })}>
          <MenuRowIcon>{item.selected && <CheckOutlinedIcon />}</MenuRowIcon>
          <MenuRowText>{item.label}</MenuRowText>
        </MenuRow>,
      );
    }
    return header;
  }
  for (const level of REASONING_EFFORTS) {
    header.push(
      <MenuRow key={level} selected={level === effort} data-testid={`model-effort-${level}`} onClick={() => choose({ name: current, reasoning_effort: level })}>
        <MenuRowIcon>{level === effort && <CheckOutlinedIcon />}</MenuRowIcon>
        <MenuRowText>{effortLabel(level)}</MenuRowText>
      </MenuRow>,
    );
  }
  return header;
}

/** The model menu's rows: the project's chat models, then, for one that reasons, its effort. */
function modelRows({ current, effort, models, own }: Omit<ModelChipProps, 'onChoose' | 'chipRef'>, choose: (choice: TurnModelChoice) => void): React.JSX.Element[] {
  const activeModel = models.find((model) => model.name === current);
  const reasoning = activeModel?.supportsReasoning === true && activeModel.reasoningControl !== 'fixed_off';
  const rows: React.JSX.Element[] = [<MenuHeader key="header">{t('workspace.model', 'Model')}</MenuHeader>];
  if (own !== undefined && own !== null) {
    rows.push(
      <MenuRow key="own" data-testid="model-own" onClick={() => choose({ name: own })}>
        <MenuRowIcon />
        <MenuRowText>{t('workspace.model.own', 'Agent’s own model ({{model}})', { model: own })}</MenuRowText>
      </MenuRow>,
      <MenuDivider key="own-divider" />,
    );
  }
  if (models.length === 0) {
    rows.push(
      <MenuRow key="none" disabled>
        <MenuRowText>{t('workspace.model.none', 'No other models in this project')}</MenuRowText>
      </MenuRow>,
    );
  }
  for (const model of models) {
    rows.push(
      <MenuRow key={model.name} selected={model.name === current} onClick={() => choose({ name: model.name })}>
        <MenuRowIcon>{model.name === current && <CheckOutlinedIcon />}</MenuRowIcon>
        <Box sx={{ display: 'flex', flexDirection: 'column', flex: 1, minWidth: 0 }}>
          <MenuRowText>{model.name}</MenuRowText>
          {model.description !== undefined && (
            <Typography variant="bodySmall" noWrap sx={(theme: Theme) => ({ color: theme.vars.palette.text.metrics })}>
              {model.description}
            </Typography>
          )}
        </Box>
      </MenuRow>,
    );
  }
  if (!reasoning || current === null) return rows;
  rows.push(...effortMenuRows(current, effort, activeModel?.reasoningControl, choose));
  return rows;
}

export function ModelChip({ current, effort, models, onChoose, chipRef, own }: ModelChipProps): React.JSX.Element {
  return (
    <Box ref={chipRef} sx={{ display: 'inline-flex', minWidth: 0 }}>
      <ComposerPicker label={t('workspace.model', 'Model')} value={modelChipLabel(current, effort)} testId="model-chip" minMenuWidth="14rem">
        {(close) =>
          modelRows({ current, effort, models, own }, (choice) => {
            close();
            onChoose(choice);
          })
        }
      </ComposerPicker>
    </Box>
  );
}
