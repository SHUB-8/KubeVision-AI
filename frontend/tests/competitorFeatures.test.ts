import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import {
  buildHashLocation,
  isValidNamespaceParam,
  isValidWindowParam,
  parseCustomRangeParams,
  parseHashLocation,
  shiftTimeRange,
  toEpochSecondsRange,
} from '../src/lib/urlState.ts';
import {
  buildStrictIdentifierRegex,
  classifyLogLevel,
  escapeCsvCell,
  formatLogsAsCsv,
  formatLogsAsJson,
  formatLogsAsText,
  groupLogEntriesByPattern,
  normalizeLogPattern,
} from '../src/lib/logs.ts';
import { groupIncidentsByRootCause } from '../src/lib/incidentGrouping.ts';
import type { Incident, LogEntry, Topology } from '../src/types/api.ts';

describe('urlState hash location and custom time range helpers', () => {
  it('parses and builds hash routes with query parameters sorted cleanly', () => {
    const parsed = parseHashLocation('#/logs?pod=redis-cart&ns=boutique&win=15m&q=timeout');
    assert.equal(parsed.tab, 'logs');
    assert.equal(parsed.traceId, null);
    assert.equal(parsed.params.get('ns'), 'boutique');
    assert.equal(parsed.params.get('pod'), 'redis-cart');

    const rebuilt = buildHashLocation({
      tab: parsed.tab,
      params: parsed.params,
    });
    assert.equal(rebuilt, '#/logs?ns=boutique&pod=redis-cart&q=timeout&win=15m');
  });

  it('parses deep trace links with query params and handles malformed percent encoding', () => {
    const valid = parseHashLocation('#/trace/abc123def456?ns=boutique');
    assert.equal(valid.tab, 'traces');
    assert.equal(valid.traceId, 'abc123def456');
    assert.equal(valid.params.get('ns'), 'boutique');

    const malformed = parseHashLocation('#/trace/%E0%A4%A');
    assert.equal(malformed.tab, 'traces');
    assert.equal(malformed.traceId, null);
  });

  it('validates namespace, preset window, and custom ranges', () => {
    assert.equal(isValidNamespaceParam('boutique'), true);
    assert.equal(isValidNamespaceParam('all'), true);
    assert.equal(isValidNamespaceParam('../bad'), false);
    assert.equal(isValidWindowParam('15m'), true);
    assert.equal(isValidWindowParam('99d'), false);

    const range = parseCustomRangeParams(new URLSearchParams('from=1700000000&to=1700003600'));
    assert.deepEqual(range, { startMs: 1_700_000_000_000, endMs: 1_700_003_600_000 });
    assert.deepEqual(toEpochSecondsRange(range), { start: 1700000000, end: 1700003600 });

    const tooWide = parseCustomRangeParams(new URLSearchParams('from=1700000000&to=1704000000'));
    assert.equal(tooWide, null);

    const shifted = shiftTimeRange(1_700_000_000_000, 1_700_000_900_000, 1_800_000, 1_700_001_500_000);
    assert.deepEqual(shifted, { startMs: 1_700_000_600_000, endMs: 1_700_001_500_000 });
  });
});

describe('log classification and export serialization', () => {
  it('classifies severity levels consistently from JSON envelopes and text lines', () => {
    assert.equal(classifyLogLevel('{"level":"error","msg":"dial tcp refused"}'), 'ERROR');
    assert.equal(classifyLogLevel('{"severity":"warning","msg":"retrying"}'), 'WARN');
    assert.equal(classifyLogLevel('{"level":"debug","msg":"cache hit"}'), 'DEBUG');
    assert.equal(classifyLogLevel('GET /health 200 ok'), 'INFO');
  });

  it('builds strict verbatim identifier regexes without stem guessing', () => {
    const strict = buildStrictIdentifierRegex([
      'adservice',
      'hipstershop.AdService',
      'adservice.boutique.svc.cluster.local',
      'adservice',
    ]);
    const re = new RegExp(strict, 'i');
    assert.equal(re.test('calling hipstershop.AdService'), true);
    assert.equal(re.test('dial adservice:9555'), true);
    assert.equal(re.test('failed to get ads'), false);
  });

  it('normalizes volatile IDs, IPs, and numbers to deduplicate repeated error patterns', () => {
    const line1 = JSON.stringify({
      severity: 'error',
      message: 'request error',
      error:
        'RedisTimeoutException at 10.42.0.17:6379 id=7221720f-68e4-4ab7-8fa6-b24448eb806b qu: 4 async-ops: 11222',
    });
    const line2 = JSON.stringify({
      severity: 'error',
      message: 'request error',
      error:
        'RedisTimeoutException at 10.42.0.19:6379 id=e989930c-b1be-4973-a93e-c6e9231f8ed3 qu: 9 async-ops: 99812',
    });
    const adLine = JSON.stringify({
      severity: 'warning',
      message: 'failed to retrieve ads',
      error: 'failed to get ads: rpc error: code = DeadlineExceeded',
    });

    assert.equal(normalizeLogPattern(line1).patternKey, normalizeLogPattern(line2).patternKey);
    const groups = groupLogEntriesByPattern([
      { timestamp: '1700000003000000000', stream: 'frontend', line: line1, labels: { kubernetes_pod_name: 'frontend-a' } },
      { timestamp: '1700000002000000000', stream: 'frontend', line: adLine, labels: { kubernetes_pod_name: 'frontend-a' } },
      { timestamp: '1700000001000000000', stream: 'frontend', line: line2, labels: { kubernetes_pod_name: 'frontend-a' } },
    ]);
    assert.equal(groups.length, 2);
    assert.equal(groups[0].count, 2);
    assert.ok(groups[0].patternText.includes('<ip>'));
    assert.ok(groups[0].patternText.includes('<uuid>'));
    assert.equal(groups[1].count, 1);
    assert.equal(groups[1].level, 'ERROR');
  });

  it('escapes CSV formulas and quotes safely across export formats', () => {
    assert.equal(escapeCsvCell('=cmd|calc'), "'=cmd|calc");
    assert.equal(escapeCsvCell('hello, "world"'), '"hello, ""world"""');

    const entries: LogEntry[] = [
      {
        timestamp: '1700000000000000000',
        stream: 'checkoutservice',
        line: '{"level":"error","message":"=SUM(A1)"}',
        labels: { kubernetes_pod_name: 'checkoutservice-0' },
      },
    ];
    const csv = formatLogsAsCsv(entries);
    assert.ok(csv.includes('timestamp,level,pod,message,raw'));
    assert.ok(csv.includes("'=SUM(A1)"));
    assert.ok(formatLogsAsText(entries).includes('[ERROR] checkoutservice-0: =SUM(A1)'));
    const jsonRows = JSON.parse(formatLogsAsJson(entries));
    assert.equal(jsonRows[0].level, 'ERROR');
    assert.equal(jsonRows[0].pod, 'checkoutservice-0');
  });
});

describe('incidentGrouping root-cause clustering', () => {
  const makeIncident = (overrides: Partial<Incident>): Incident => ({
    id: 'boutique:svc:rule',
    namespace: 'boutique',
    service: 'svc',
    rule: 'error_rate',
    category: 'red',
    detector: 'metrics',
    severity: 'warning',
    status: 'active',
    title: 'Alert',
    summary: 'Summary',
    occurrences: 1,
    firstSeenAt: '2026-12-16T10:00:00Z',
    lastSeenAt: '2026-12-16T10:01:00Z',
    ...overrides,
  });

  it('groups upstream cascade symptoms under the downstream root-cause service', () => {
    const topo: Topology = {
      nodes: [
        { id: 'frontend', label: 'frontend', type: 'service', namespace: 'boutique', errorRate: 0.25 },
        { id: 'checkoutservice', label: 'checkoutservice', type: 'service', namespace: 'boutique', errorRate: 0.4 },
        { id: 'paymentservice', label: 'paymentservice', type: 'service', namespace: 'boutique', errorRate: 0.9 },
      ],
      edges: [
        { id: 'e1', source: 'frontend', target: 'checkoutservice', errorRate: 0.25 },
        { id: 'e2', source: 'checkoutservice', target: 'paymentservice', errorRate: 0.8 },
      ],
    };

    const incidents: Incident[] = [
      makeIncident({ id: '1', service: 'frontend', severity: 'warning' }),
      makeIncident({ id: '2', service: 'checkoutservice', severity: 'warning' }),
      makeIncident({ id: '3', service: 'paymentservice', rule: 'oom_killed', severity: 'critical' }),
      makeIncident({ id: '4', service: 'paymentservice', rule: 'error_rate', severity: 'critical' }),
    ];

    const clusters = groupIncidentsByRootCause(incidents, topo);
    assert.equal(clusters.length, 1);
    assert.equal(clusters[0].originService, 'paymentservice');
    assert.deepEqual(clusters[0].path, ['frontend', 'checkoutservice', 'paymentservice']);
    assert.equal(clusters[0].blastRadius, 3);
    assert.equal(clusters[0].rootIncidents.length, 2);
    assert.equal(clusters[0].symptomIncidents.length, 2);
  });

  it('falls back to per-service consolidation when topology is null or disconnected', () => {
    const incidents: Incident[] = [
      makeIncident({ id: 'a1', service: 'cartservice', rule: 'error_rate', status: 'resolved' }),
      makeIncident({ id: 'a2', service: 'redis-cart', rule: 'pod_crash', severity: 'critical' }),
      makeIncident({ id: 'a3', service: 'redis-cart', rule: 'oom_killed', severity: 'critical' }),
    ];

    const clusters = groupIncidentsByRootCause(incidents, null);
    assert.equal(clusters.length, 2);
    assert.equal(clusters[0].originService, 'redis-cart');
    assert.equal(clusters[0].rootIncidents.length, 2);
    assert.equal(clusters[1].originService, 'cartservice');
    assert.equal(clusters[1].unresolvedCount, 0);
  });
});
