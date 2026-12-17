import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import {
  DEFAULT_FAILURE_KEYWORD,
  ERROR_LOG_PATTERN,
  LOG_KEYWORD_PRESETS,
  SUSPICIOUS_LOG_PATTERN,
} from '../src/lib/logPatterns.ts';
import {
  classifyRatio,
  classifyThreshold,
  DEFAULT_THRESHOLDS,
  resolveThresholds,
  severityBarClass,
  severityTextClass,
} from '../src/lib/thresholds.ts';

describe('thresholds helpers', () => {
  it('fills partial thresholds with centralized defaults', () => {
    const resolved = resolveThresholds({ latencyWarning: 0.25 });
    assert.equal(resolved.latencyWarning, 0.25);
    assert.equal(resolved.latencyCritical, DEFAULT_THRESHOLDS.latencyCritical);
    assert.equal(resolved.errorRateWarning, DEFAULT_THRESHOLDS.errorRateWarning);
    assert.equal(resolved.cpuWarning, DEFAULT_THRESHOLDS.cpuWarning);
  });

  it('classifies values strictly against warning and critical bounds', () => {
    assert.equal(classifyThreshold(null, 0.01, 0.05), 'normal');
    assert.equal(classifyThreshold(0.01, 0.01, 0.05), 'normal');
    assert.equal(classifyThreshold(0.02, 0.01, 0.05), 'warn');
    assert.equal(classifyThreshold(0.05, 0.01, 0.05), 'warn');
    assert.equal(classifyThreshold(0.06, 0.01, 0.05), 'crit');
  });

  it('classifies resource ratios safely when limits are missing or zero', () => {
    assert.equal(classifyRatio(1.5, 0, 0.7, 0.9), 'normal');
    assert.equal(classifyRatio(1.5, undefined, 0.7, 0.9), 'normal');
    assert.equal(classifyRatio(0.8, 1.0, 0.7, 0.9), 'warn');
    assert.equal(classifyRatio(0.95, 1.0, 0.7, 0.9), 'crit');
    assert.equal(severityTextClass('crit'), 'text-rose-400');
    assert.equal(severityBarClass('warn'), 'bg-amber-400');
  });
});

describe('logPatterns shared constants', () => {
  it('provides presets and matches failure/suspicious lines', () => {
    assert.ok(LOG_KEYWORD_PRESETS.length >= 4);
    assert.ok(DEFAULT_FAILURE_KEYWORD.includes('error'));
    assert.equal(ERROR_LOG_PATTERN.test('panic in worker'), true);
    assert.equal(SUSPICIOUS_LOG_PATTERN.test('rpc status=503 unavailable'), true);
    assert.equal(SUSPICIOUS_LOG_PATTERN.test('request completed in 4ms'), false);
  });
});
