import type { ThresholdSettings } from '../types/api';

export type ThresholdSeverity = 'normal' | 'warn' | 'crit';

export const DEFAULT_THRESHOLDS: ThresholdSettings = {
  errorRateWarning: 0.01,
  errorRateCritical: 0.05,
  latencyWarning: 0.5,
  latencyCritical: 1.0,
  cpuWarning: 0.7,
  cpuCritical: 0.9,
  memoryWarning: 0.7,
  memoryCritical: 0.9,
};

/** Fills any omitted threshold fields with centralized defaults. */
export function resolveThresholds(
  thresholds?: Partial<ThresholdSettings> | null,
): ThresholdSettings {
  return {
    errorRateWarning: thresholds?.errorRateWarning ?? DEFAULT_THRESHOLDS.errorRateWarning,
    errorRateCritical: thresholds?.errorRateCritical ?? DEFAULT_THRESHOLDS.errorRateCritical,
    latencyWarning: thresholds?.latencyWarning ?? DEFAULT_THRESHOLDS.latencyWarning,
    latencyCritical: thresholds?.latencyCritical ?? DEFAULT_THRESHOLDS.latencyCritical,
    cpuWarning: thresholds?.cpuWarning ?? DEFAULT_THRESHOLDS.cpuWarning,
    cpuCritical: thresholds?.cpuCritical ?? DEFAULT_THRESHOLDS.cpuCritical,
    memoryWarning: thresholds?.memoryWarning ?? DEFAULT_THRESHOLDS.memoryWarning,
    memoryCritical: thresholds?.memoryCritical ?? DEFAULT_THRESHOLDS.memoryCritical,
  };
}

/** Classifies a measured value strictly against warning and critical thresholds. */
export function classifyThreshold(
  value: number | null | undefined,
  warning: number,
  critical: number,
): ThresholdSeverity {
  if (value === null || value === undefined || !Number.isFinite(value)) {
    return 'normal';
  }
  if (value > critical) return 'crit';
  if (value > warning) return 'warn';
  return 'normal';
}

/** Classifies a used/limit ratio against warning and critical thresholds. */
export function classifyRatio(
  used: number | null | undefined,
  limit: number | null | undefined,
  warning: number,
  critical: number,
): ThresholdSeverity {
  if (
    used === null ||
    used === undefined ||
    limit === null ||
    limit === undefined ||
    !Number.isFinite(used) ||
    !Number.isFinite(limit) ||
    limit <= 0
  ) {
    return 'normal';
  }
  return classifyThreshold(used / limit, warning, critical);
}

export function severityTextClass(
  severity: ThresholdSeverity,
  normalClass = 'text-slate-200',
): string {
  switch (severity) {
    case 'crit':
      return 'text-rose-400';
    case 'warn':
      return 'text-amber-400';
    default:
      return normalClass;
  }
}

export function severityBarClass(
  severity: ThresholdSeverity,
  normalClass = 'bg-cyan-400',
): string {
  switch (severity) {
    case 'crit':
      return 'bg-rose-500 kv-striped-error';
    case 'warn':
      return 'bg-amber-400';
    default:
      return normalClass;
  }
}
