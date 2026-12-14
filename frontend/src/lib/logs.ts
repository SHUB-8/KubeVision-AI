const WINDOW_UNIT_MS: Record<string, number> = {
  ms: 1,
  s: 1e3,
  m: 6e4,
  h: 36e5,
  d: 864e5,
  w: 6048e5,
};

/** Parses Prometheus-style durations ("5m", "24h") to milliseconds, defaulting to 1h. */
export function windowDurationMs(window: string): number {
  let total = 0;
  for (const [, value, unit] of window.matchAll(/(\d+(?:\.\d+)?)(ms|s|m|h|d|w)/g)) {
    total += Number(value) * WINDOW_UNIT_MS[unit];
  }
  return total > 0 ? total : 3_600_000;
}

/** Converts epoch milliseconds to a Loki unix-nanosecond string using BigInt. */
export function toUnixNanos(ms: number): string {
  return (BigInt(Math.floor(ms)) * 1_000_000n).toString();
}

export interface UnwrappedLogLine {
  message: string;
  isEmpty: boolean;
  parsedJson: Record<string, unknown> | null;
}

/**
 * Unwraps Fluent Bit / structured JSON log envelopes into a display message
 * while preserving the parsed payload for expanded inspection.
 */
export function unwrapLogLine(line: string, rawMode = false): UnwrappedLogLine {
  if (rawMode) {
    return { message: line, isEmpty: false, parsedJson: null };
  }
  const trimmed = line.trim();
  if (!trimmed.startsWith('{')) {
    return { message: line, isEmpty: false, parsedJson: null };
  }
  try {
    const parsed = JSON.parse(trimmed) as Record<string, unknown>;
    if (typeof parsed.log === 'string') {
      const inner = parsed.log.trim();
      return inner === ''
        ? { message: '(empty stdout line)', isEmpty: true, parsedJson: parsed }
        : { message: inner, isEmpty: false, parsedJson: parsed };
    }
    const msgField = parsed.message ?? parsed.msg;
    if (typeof msgField === 'string') {
      const inner = msgField.trim();
      return inner === ''
        ? { message: '(empty log line)', isEmpty: true, parsedJson: parsed }
        : { message: inner, isEmpty: false, parsedJson: parsed };
    }
    return { message: line, isEmpty: false, parsedJson: parsed };
  } catch {
    return { message: line, isEmpty: false, parsedJson: null };
  }
}
