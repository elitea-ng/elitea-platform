/** The Settings menu's icons: one per row id. */
import type { ComponentType } from 'react';

import AnchorOutlinedIcon from '@mui/icons-material/AnchorOutlined';
import BackupOutlinedIcon from '@mui/icons-material/BackupOutlined';
import CreateNewFolderOutlinedIcon from '@mui/icons-material/CreateNewFolderOutlined';
import DevicesOutlinedIcon from '@mui/icons-material/DevicesOutlined';
import FolderSpecialOutlinedIcon from '@mui/icons-material/FolderSpecialOutlined';
import GppGoodOutlinedIcon from '@mui/icons-material/GppGoodOutlined';
import GroupsOutlinedIcon from '@mui/icons-material/GroupsOutlined';
import HealthAndSafetyOutlinedIcon from '@mui/icons-material/HealthAndSafetyOutlined';
import HubOutlinedIcon from '@mui/icons-material/HubOutlined';
import MonitorHeartOutlinedIcon from '@mui/icons-material/MonitorHeartOutlined';
import MouseOutlinedIcon from '@mui/icons-material/MouseOutlined';
import PeopleAltOutlinedIcon from '@mui/icons-material/PeopleAltOutlined';
import PrivacyTipOutlinedIcon from '@mui/icons-material/PrivacyTipOutlined';
import RuleOutlinedIcon from '@mui/icons-material/RuleOutlined';
import ShieldOutlinedIcon from '@mui/icons-material/ShieldOutlined';
import WebhookOutlinedIcon from '@mui/icons-material/WebhookOutlined';

import { AnalyticsIcon } from '../icons/analytics-icon';
import { BriefcaseIcon } from '../icons/briefcase-icon';
import { CompassIcon } from '../icons/compass-icon';
import { EnvironmentIcon } from '../icons/environment-icon';
import { KeyIcon } from '../icons/key-icon';
import { LockIcon } from '../icons/lock-icon';
import { MemoryIcon } from '../icons/memory-icon';
import { ModelIcon } from '../icons/model-icon';
import { PersonalizationIcon } from '../icons/personalization-icon';
import { PromptIcon } from '../icons/prompt-icon';
import { ReasonIcon } from '../icons/reason-icon';

/**
 * ONE OWN ICON PER ROW, no shared fallback: `SettingsDrawer.test.tsx` walks the
 * whole menu and fails when two rows draw the same glyph or a row has none. The
 * baseline (`SettingsDrawer.jsx:26-42`) gives each row its own glyph; rows that
 * did not exist there take an outlined MUI icon.
 */
export const ICON_COMPONENTS: Record<string, ComponentType> = {
  // Project
  'project-general': BriefcaseIcon,
  users: PeopleAltOutlinedIcon,
  'model-configuration': ModelIcon,
  // The reference gives the compass to `project-context`; this app's slug is `project-params`.
  'project-params': CompassIcon,
  prompts: PromptIcon,
  environment: EnvironmentIcon,
  // Build and connect
  secrets: LockIcon,
  webhooks: WebhookOutlinedIcon,
  'action-rules': RuleOutlinedIcon,
  // Insight and governance
  analytics: AnalyticsIcon,
  monitoring: MonitorHeartOutlinedIcon,
  'agent-workforce': GroupsOutlinedIcon,
  security: ShieldOutlinedIcon,
  backup: BackupOutlinedIcon,
  // Personal
  preferences: PersonalizationIcon,
  'ai-personality': ReasonIcon,
  memory: MemoryIcon,
  tokens: KeyIcon,
  devices: DevicesOutlinedIcon,
  privacy: PrivacyTipOutlinedIcon,
  // This device (desktop build)
  'approval-rules': GppGoodOutlinedIcon,
  'mcp-servers': HubOutlinedIcon,
  hooks: AnchorOutlinedIcon,
  'computer-use': MouseOutlinedIcon,
  'trusted-folders': FolderSpecialOutlinedIcon,
  'additional-folders': CreateNewFolderOutlinedIcon,
  troubleshoot: HealthAndSafetyOutlinedIcon,
};
