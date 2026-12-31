import type { ReactNode } from 'react';
import { useMemo, useState } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { useQuery } from '@tanstack/react-query';

import {
  getMarketplaceListing,
  getMarketplaceOrigin,
  getMarketplaceUpstreamReview,
} from '@/shared/api/generated/marketplace/marketplace';
import type {
  MarketplaceListingDetail,
  MarketplaceOrigin,
  MarketplaceUpstreamReview,
} from '@/shared/api/generated/model';
import { unwrapBody } from '@/shared/api/unwrap';
import { sizeRem } from '@/shared/brand/sizes';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';

import { useVersionDetail } from '../../api/versionComparison';
import { extractAgentCompareData, sortVersionsNewestFirst } from '../../lib/compareVersions';
import { forkSideForPublicCompare, offeredPublicVersions, publicSideData } from '../../lib/comparePublic';
import type { AgentPipelineVersionOption } from '../../lib/types';
import { ComparisonWizard, LoadingPane } from './CompareVersionsModal';
import type { AgentId, VersionId } from '@elitea/client-core/ids';

/**
 * "Compare to public version" (#4974): a read-only look at one version of a
 * fork next to one public version of the listing it came from. It reuses the
 * compare-versions panes and, for the public side, the upstream review route,
 * which answers only for versions the project can use. The editable
 * "Review update" stays where it is.
 */
export interface ComparePublicVersionModalProps {
  readonly open: boolean;
  readonly onClose: () => void;
  readonly projectId: string | undefined;
  readonly applicationId: AgentId;
  readonly versions: readonly AgentPipelineVersionOption[];
  readonly activeVersionId: VersionId | undefined;
}

interface PickerOption {
  readonly id: string;
  readonly name: string;
}

function Picker(props: {
  readonly label: string;
  readonly testId: string;
  readonly value: string;
  readonly options: readonly PickerOption[];
  readonly onChange: (id: string) => void;
}): ReactNode {
  const { label, testId, value, options, onChange } = props;
  return (
    <TextField
      select
      fullWidth
      label={label}
      value={options.some((option) => option.id === value) ? value : ''}
      onChange={(event) => onChange(event.target.value)}
      slotProps={{ htmlInput: { 'data-testid': testId } }}
    >
      {options.map((option) => (
        <MenuItem key={option.id} value={option.id}>
          {option.name}
        </MenuItem>
      ))}
    </TextField>
  );
}

/** The origin of the fork, then the listing it came from. Both are reads the editor already makes. */
function usePublicSource(projectId: string | undefined, applicationId: AgentId, open: boolean) {
  const enabled = open && projectId !== undefined && projectId !== '';
  const origin = useQuery({
    queryKey: ['marketplace', 'origin', projectId, applicationId],
    enabled,
    retry: false,
    queryFn: async ({ signal }) =>
      (await getMarketplaceOrigin(projectId ?? '', applicationId, { signal })).data as MarketplaceOrigin,
  });
  const listingId = origin.data?.listing_id;
  const listing = useQuery({
    queryKey: ['marketplace', 'upgrade-listing', projectId, listingId],
    enabled: enabled && listingId !== undefined,
    retry: false,
    queryFn: async () => unwrapBody(await getMarketplaceListing(projectId ?? '', listingId ?? '')) as MarketplaceListingDetail,
  });
  const offered = useMemo(
    () => offeredPublicVersions(listing.data?.versions ?? [], origin.data?.version_id),
    [listing.data, origin.data],
  );
  return { origin, listing, offered };
}

function usePublicReview(projectId: string | undefined, applicationId: AgentId, versionId: string | undefined, open: boolean) {
  return useQuery({
    queryKey: ['marketplace', 'upstream-review-compare', projectId, applicationId, versionId],
    enabled: open && projectId !== undefined && projectId !== '' && versionId !== undefined,
    retry: false,
    queryFn: async ({ signal }) =>
      unwrapBody(
        await getMarketplaceUpstreamReview(projectId ?? '', applicationId, { version_id: versionId ?? '' }, { signal }),
      ) as MarketplaceUpstreamReview,
  });
}

type CompareState = 'failed' | 'empty' | 'waiting' | 'ready';

/** What the body shows, from the state of the four reads. */
function compareStateOf(flags: { failed: boolean; empty: boolean; waiting: boolean }): CompareState {
  if (flags.failed) return 'failed';
  if (flags.empty) return 'empty';
  return flags.waiting ? 'waiting' : 'ready';
}

/** A picker's value: the person's choice, else the fallback. */
function useChoice(fallback: string | undefined) {
  const [chosen, setChosen] = useState<string | undefined>(undefined);
  return [chosen ?? fallback, setChosen] as const;
}

/** Both pickers, the versions they offer, and the data of the two sides. */
function useComparePublic(props: ComparePublicVersionModalProps) {
  const { open, projectId, applicationId, versions, activeVersionId } = props;
  const source = usePublicSource(projectId, applicationId, open);
  const ours = useMemo(() => sortVersionsNewestFirst(versions), [versions]);
  const [leftId, setLeft] = useChoice(activeVersionId ?? ours[0]?.id);
  const [rightId, setRight] = useChoice(source.offered[0]?.id);
  const rightVersion = source.offered.find((version) => version.id === rightId);
  const leftQuery = useVersionDetail({ projectId, applicationId, versionId: leftId, enabled: open });
  const review = usePublicReview(projectId, applicationId, rightId, open);
  const left = useMemo(() => forkSideForPublicCompare(extractAgentCompareData(leftQuery.data)), [leftQuery.data]);
  const right = useMemo(() => publicSideData(review.data, rightVersion), [review.data, rightVersion]);
  const reads = [source.origin, source.listing, review, leftQuery];
  return {
    ours,
    offered: source.offered,
    leftId: leftId ?? '',
    rightId: rightId ?? '',
    setLeft,
    setRight,
    state: compareStateOf({
      failed: reads.some((read) => read.isError),
      empty: source.listing.isSuccess && source.offered.length === 0,
      waiting: [source.listing, review, leftQuery].some((read) => read.isPending),
    }),
    left,
    right,
    leftName: ours.find((version) => version.id === leftId)?.name ?? '',
    rightName: rightVersion?.name ?? '',
  };
}

/** What sits under the pickers: the reason there is nothing to compare, or the comparison. */
function ComparePublicBody(props: {
  readonly compare: ReturnType<typeof useComparePublic>;
}): ReactNode {
  const { compare } = props;
  const [activeStep, setActiveStep] = useState(0);
  switch (compare.state) {
    case 'failed':
      return (
        <Alert severity="error">
          {t('features.agents.compareVersions.publicLoadFailed', 'Failed to load the versions to compare. Please try again.')}
        </Alert>
      );
    case 'empty':
      return (
        <Alert severity="info">
          {t('features.agents.compareVersions.publicNone', 'No public version that the project can use is listed.')}
        </Alert>
      );
    case 'waiting':
      return <LoadingPane />;
    case 'ready':
      return (
        <ComparisonWizard
          activeStep={activeStep}
          onStepChange={setActiveStep}
          leftVersionName={compare.leftName}
          rightVersionName={compare.rightName}
          left={compare.left}
          right={compare.right}
        />
      );
  }
}

export function ComparePublicVersionModal(props: ComparePublicVersionModalProps): ReactNode {
  const { open, onClose } = props;
  const compare = useComparePublic(props);
  const content = (
    <Box sx={contentSx}>
      <Box sx={pickersSx}>
        <Picker
          label={t('features.agents.compareVersions.yourVersion', 'Your version')}
          testId="compare-public-your-version"
          value={compare.leftId}
          options={compare.ours}
          onChange={compare.setLeft}
        />
        <Picker
          label={t('features.agents.compareVersions.publicVersion', 'Public version')}
          testId="compare-public-public-version"
          value={compare.rightId}
          options={compare.offered}
          onChange={compare.setRight}
        />
      </Box>
      <Typography variant="bodySmall">
        {t('features.agents.compareVersions.publicHint', 'Like the upstream review, this shows only versions the project can use.')}
      </Typography>
      <ComparePublicBody compare={compare} />
    </Box>
  );

  return (
    <BaseModal
      open={open}
      variant="complex"
      fullscreen="wide"
      title={t('features.agents.compareVersions.publicTitle', 'Compare to public version')}
      onClose={onClose}
      content={content}
      actions={{
        node: (
          <BaseBtn variant="elitea" size="small" onClick={onClose}>
            {t('agents.compareVersions.close', 'Close')}
          </BaseBtn>
        ),
      }}
      data-testid="compare-public-modal"
    />
  );
}

const contentSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 2, minWidth: sizeRem(500) };
const pickersSx: SxProps<Theme> = { display: 'flex', gap: 2 };
