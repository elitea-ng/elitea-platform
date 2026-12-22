/** Which proposed changes the reviewer accepts in the Enhance with AI wizard. */
import { useEffect, useState } from 'react';

import type { EvalEnhanceProposal } from '@/shared/api/generated/model';

import type { VersionSave } from '../api/evaluationInsightsApi';

/** Everything is accepted by default: the reviewer unticks what they do not want. */
export function useAcceptance(proposal: EvalEnhanceProposal | undefined) {
  const [instructions, setInstructions] = useState(true);
  const [versionName, setVersionName] = useState('');
  const [inPlace, setInPlace] = useState(false);
  const [dimensionIds, setDimensionIds] = useState<ReadonlySet<string>>(new Set());
  const [caseIds, setCaseIds] = useState<ReadonlySet<string>>(new Set());
  useEffect(() => {
    if (proposal === undefined) return;
    setDimensionIds(new Set(proposal.dimension_changes.map((change) => change.dimension_id)));
    setCaseIds(new Set(proposal.dataset_changes.map((change) => change.case_id)));
  }, [proposal]);
  const toggle = (set: ReadonlySet<string>, id: string, next: boolean): ReadonlySet<string> => {
    const copy = new Set(set);
    if (next) copy.add(id);
    else copy.delete(id);
    return copy;
  };
  const version: VersionSave = inPlace ? { mode: 'in_place' } : { mode: 'new', name: versionName };
  return {
    instructions,
    version,
    versionName,
    inPlace,
    setVersionName,
    setInPlace,
    dimensionIds,
    caseIds,
    setInstructions,
    toggleDimension: (id: string, next: boolean) => setDimensionIds((current) => toggle(current, id, next)),
    toggleCase: (id: string, next: boolean) => setCaseIds((current) => toggle(current, id, next)),
  };
}
