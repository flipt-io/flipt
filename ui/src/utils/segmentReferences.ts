import { IFlag } from '~/types/Flag';

/**
 * Returns the unique segment keys referenced by a flag's rules and
 * rollouts, in the order they first appear (rules before rollouts).
 */
export function flagReferencedSegmentKeys(flag: IFlag): string[] {
  const keys: string[] = [];
  const seen = new Set<string>();

  const add = (candidate?: string) => {
    if (candidate && !seen.has(candidate)) {
      seen.add(candidate);
      keys.push(candidate);
    }
  };

  flag.rules?.forEach((rule) => rule.segments?.forEach(add));
  flag.rollouts?.forEach((rollout) => rollout.segment?.segments?.forEach(add));

  return keys;
}

export function flagReferencesSegment(
  flag: IFlag,
  segmentKey: string
): boolean {
  return flagReferencedSegmentKeys(flag).includes(segmentKey);
}

export function flagsReferencingSegment(
  flags: IFlag[],
  segmentKey: string
): IFlag[] {
  return flags
    .filter((flag) => flagReferencesSegment(flag, segmentKey))
    .sort((a, b) => a.key.localeCompare(b.key));
}
