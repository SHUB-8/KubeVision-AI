import type { ComboboxOption } from '../components/common/AccessibleCombobox';

/** Default failure filter seeded when drilling from spans or topology errors into logs. */
export const DEFAULT_FAILURE_KEYWORD = 'error|deadline|timeout|refused';

/** Log lines that plausibly explain a failure: error words, 4xx/5xx statuses, stack traces. */
export const SUSPICIOUS_LOG_PATTERN =
  /(\berror\b|\bfail(ed|ure)?\b|\bexception\b|\bpanic\b|\bdenied\b|\brefused\b|\btimeout\b|code:\s*[45]\d\d|status["']?\s*[:=]\s*["']?[45]\d\d|\bat\s+process\.)/i;

export const ERROR_LOG_PATTERN = /error|fail|fatal|panic|exception/i;
export const WARN_LOG_PATTERN = /\bwarn(ing)?\b/i;
export const DEBUG_LOG_PATTERN = /\bdebug\b/i;

export const LOG_KEYWORD_PRESETS: ComboboxOption[] = [
  { group: 'Presets', value: 'error|fatal|panic|exception', label: 'Errors & panics' },
  { group: 'Presets', value: 'warn|warning', label: 'Warnings' },
  { group: 'Presets', value: 'timeout|deadline', label: 'Timeouts' },
  { group: 'Presets', value: 'refused|unavailable|reset', label: 'Connection failures' },
];
