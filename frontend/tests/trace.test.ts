import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import {
  buildSpanTree,
  buildFlameRows,
  computeSpanBaselineOverlay,
  computeTimelineLayout,
  filterVisibleWaterfallRows,
  findSpanBaseline,
  isFailingSpan,
  isMinBucketQuantileFloor,
} from '../src/lib/trace.ts';
import { analyzeCascade } from '../src/lib/cascade.ts';
import { unwrapLogLine, matchesSuspiciousLog, windowDurationMs } from '../src/lib/logs.ts';
import type { Baseline, Span, Trace } from '../src/types/api.ts';

function makeSpan(overrides: Partial<Span> & { spanId: string }): Span {
  return {
    traceId: '0123456789abcdef0123456789abcdef',
    operationName: 'op',
    serviceName: 'frontend',
    startTime: 1_000_000_000,
    duration: 10_000_000,
    statusCode: 'STATUS_CODE_OK',
    ...overrides,
  };
}

describe('trace tree, skew clamping, and flame parity', () => {
  it('clamps child clock skew identically in waterfall tree and flame rows', () => {
    const trace: Trace = {
      traceId: 't1',
      spans: [
        makeSpan({ spanId: 'root', serviceName: 'frontend', startTime: 2_000_000_000, duration: 50_000_000 }),
        makeSpan({
          spanId: 'child-skewed',
          parentSpanId: 'root',
          serviceName: 'cartservice',
          // Starts 5ms BEFORE parent due to clock skew
          startTime: 1_995_000_000,
          duration: 10_000_000,
        }),
      ],
    };

    const tree = buildSpanTree(trace);
    assert.equal(tree.hierarchicalSpans.length, 2);
    const childRow = tree.hierarchicalSpans.find((r) => r.span.spanId === 'child-skewed')!;
    assert.equal(childRow.adjustedStartTime, 2_000_000_000);
    // Recorded raw window retains the actual pre-clamp start time (55ms)
    assert.equal(tree.rawWindowNs, 55_000_000);

    const flame = buildFlameRows(trace, null);
    const rootNode = flame.nodeMap.get('root')!;
    const childNode = flame.nodeMap.get('child-skewed')!;
    assert.equal(childNode.leftPct, rootNode.leftPct);
  });

  it('collapses subtrees safely even when inferred spans form a cycle', () => {
    const trace: Trace = {
      traceId: 't-cycle',
      spans: [
        makeSpan({ spanId: 'a', parentSpanId: 'b', startTime: 100 }),
        makeSpan({ spanId: 'b', parentSpanId: 'a', startTime: 200 }),
        makeSpan({ spanId: 'c', parentSpanId: 'a', startTime: 300 }),
      ],
    };

    const tree = buildSpanTree(trace);
    const visible = filterVisibleWaterfallRows(tree.hierarchicalSpans, tree.childrenMap, new Set(['a']));
    assert.equal(visible.length, 1);
    assert.equal(visible[0].span.spanId, 'a');
  });

  it('compresses >=500ms empty gaps without dropping active spans', () => {
    const layout = computeTimelineLayout(
      [
        { adjustedStartTime: 0, adjustedDuration: 10_000_000 },
        { adjustedStartTime: 2_000_000_000, adjustedDuration: 10_000_000 },
      ],
      0,
      2_010_000_000,
      true
    );
    assert.equal(layout.collapsedGaps.length, 1);
    assert.ok(layout.totalSkippedNs >= 1_900_000_000);
    assert.ok(layout.mapNsToFrac(2_000_000_000) < 0.99);
  });

  it('identifies cascade origin and callee culprit', () => {
    const trace: Trace = {
      traceId: 't-err',
      spans: [
        makeSpan({ spanId: 'root', serviceName: 'frontend', kind: 'server', statusCode: 'STATUS_CODE_ERROR' }),
        makeSpan({
          spanId: 'cli',
          parentSpanId: 'root',
          serviceName: 'frontend',
          kind: 'client',
          statusCode: 'STATUS_CODE_ERROR',
          statusMessage: 'connection refused',
        }),
        makeSpan({
          spanId: 'srv',
          parentSpanId: 'cli',
          serviceName: 'paymentservice',
          kind: 'server',
          statusCode: 'STATUS_CODE_UNSET',
        }),
      ],
    };

    assert.equal(isFailingSpan(trace.spans![2]), false);
    const cascade = analyzeCascade(trace);
    assert.equal(cascade.origin?.spanId, 'cli');
    assert.equal(cascade.culprit?.spanId, 'srv');
    assert.equal(cascade.roles.get('root'), 'propagated');
    assert.equal(cascade.roles.get('cli'), 'origin');
  });
});

describe('shared log and window utilities', () => {
  it('parses Prometheus durations and unwraps Fluent Bit JSON envelopes', () => {
    assert.equal(windowDurationMs('15m'), 900_000);
    assert.equal(windowDurationMs('bad'), 3_600_000);

    const unwrapped = unwrapLogLine('{"log":"  timeout calling redis  \\n","stream":"stderr"}');
    assert.equal(unwrapped.message, 'timeout calling redis');
    assert.equal(unwrapped.isEmpty, false);

    const empty = unwrapLogLine('{"log":"   "}');
    assert.equal(empty.isEmpty, true);
    assert.equal(empty.message, '(empty stdout line)');

    const structuredErr = unwrapLogLine(
      '{"severity":"warning","message":"failed to retrieve ads","error":"rpc error: code = DeadlineExceeded desc = context deadline exceeded","kubernetes":{"labels":{"app":"frontend"}}}',
    );
    assert.equal(structuredErr.message, 'failed to retrieve ads');
    assert.equal(structuredErr.errorDetail, 'rpc error: code = DeadlineExceeded desc = context deadline exceeded');
    assert.equal(structuredErr.level, 'WARN');

    const neutralWithErr = '{"level":"info","message":"request completed","error":"dial tcp: refused","kubernetes":{"pod":"api-1"}}';
    assert.equal(matchesSuspiciousLog(neutralWithErr, /error|fail|refused/i), true);

    const healthyPodNamedError = '{"level":"info","message":"ready on :8080","kubernetes":{"labels":{"app":"error-sink"}}}';
    assert.equal(matchesSuspiciousLog(healthyPodNamedError, /error|fail|refused/i), false);

    const nestedEnvelope = unwrapLogLine('{"log":"{\\"level\\":\\"error\\",\\"msg\\":\\"db write\\",\\"err\\":\\"timeout\\"}\\n"}');
    assert.equal(nestedEnvelope.level, 'ERROR');
    assert.equal(nestedEnvelope.message, 'db write');
    assert.equal(nestedEnvelope.errorDetail, 'timeout');
  });
});

function makeBaseline(endpoint: string, metric: string, value: number, service = 'frontend'): Baseline {
  return {
    namespace: 'boutique',
    service,
    endpoint,
    metric,
    value,
    window: '5m',
    updatedAt: '2026-12-14T15:50:03Z',
  };
}

describe('span baseline matching, 5ms min-bucket detection, and timeline bounds', () => {
  it('matches parameterized HTTP templates and rejects internal/client root fallbacks', () => {
    const frontendBaselines: Baseline[] = [
      makeBaseline('/', 'latency_p50', 0.008),
      makeBaseline('/', 'latency_p95', 0.144),
      makeBaseline('GET /product/{id}', 'latency_p50', 0.0082),
      makeBaseline('GET /product/{id}', 'latency_p95', 0.167),
    ];

    const concreteServer = makeSpan({
      spanId: 'srv-1',
      serviceName: 'frontend',
      kind: 'server',
      operationName: 'GET /product/LS4PSXUNUM',
      duration: 7_300_000,
    });
    const serverMatch = findSpanBaseline(concreteServer, frontendBaselines);
    assert.equal(serverMatch?.endpoint, 'GET /product/{id}');
    assert.ok(serverMatch?.p95Ns && Math.abs(serverMatch.p95Ns - 167_000_000) < 1);

    const internalQueue = makeSpan({
      spanId: 'int-1',
      serviceName: 'frontend',
      kind: 'internal',
      operationName: 'in queue',
      duration: 20_000,
    });
    assert.equal(findSpanBaseline(internalQueue, frontendBaselines), null);

    const outgoingRpc = makeSpan({
      spanId: 'cli-1',
      serviceName: 'frontend',
      kind: 'client',
      operationName: 'hipstershop.ProductCatalogService/GetProduct',
      duration: 620_000,
    });
    assert.equal(findSpanBaseline(outgoingRpc, frontendBaselines), null);
  });

  it('never clamps off-chart P95 ticks to 100%', () => {
    const baselines: Baseline[] = [
      makeBaseline('GET /product/{id}', 'latency_p50', 0.0082),
      makeBaseline('GET /product/{id}', 'latency_p95', 0.167),
    ];
    const span = makeSpan({
      spanId: 'srv-fast',
      kind: 'server',
      operationName: 'GET /product/LS4PSXUNUM',
      startTime: 1_000_000_000,
      duration: 7_300_000,
    });
    const overlay = computeSpanBaselineOverlay(
      span,
      1_000_000_000,
      1_000_000_000,
      7_700_000,
      0,
      1,
      (ns) => Math.min(1, Math.max(0, (ns - 1_000_000_000) / 7_700_000)),
      baselines
    );
    assert.ok(overlay);
    assert.equal(overlay.inTraceWindow, false);
    assert.equal(overlay.markerPercent, null);
  });

  it('identifies [0, 5ms] min-bucket interpolation and hides phantom ticks for sub-5ms spans', () => {
    assert.equal(isMinBucketQuantileFloor(0.0047546, 0.0025024), true);
    // Finer custom buckets (e.g. 0.4ms P50 vs 4.8ms P95) are NOT flagged as 5ms floor.
    assert.equal(isMinBucketQuantileFloor(0.0048, 0.0004), false);

    const catalogBaselines: Baseline[] = [
      makeBaseline('hipstershop.ProductCatalogService/GetProduct', 'latency_p50', 0.0025024, 'productcatalogservice'),
      makeBaseline('hipstershop.ProductCatalogService/GetProduct', 'latency_p95', 0.0047546, 'productcatalogservice'),
    ];
    const fastChild = makeSpan({
      spanId: 'cat-fast',
      serviceName: 'productcatalogservice',
      kind: 'server',
      operationName: 'hipstershop.ProductCatalogService/GetProduct',
      startTime: 1_001_000_000,
      duration: 140_000,
    });
    const fastOverlay = computeSpanBaselineOverlay(
      fastChild,
      1_001_000_000,
      1_000_000_000,
      7_700_000,
      0,
      1,
      (ns) => Math.min(1, Math.max(0, (ns - 1_000_000_000) / 7_700_000)),
      catalogBaselines
    );
    assert.ok(fastOverlay);
    assert.equal(fastOverlay.isMinBucketFloor, true);
    assert.equal(fastOverlay.markerPercent, null);

    // When an anomalous call exceeds 5ms inside a 20ms trace, plot the 5ms ceiling mark honestly.
    const slowChild = { ...fastChild, spanId: 'cat-slow', duration: 18_000_000 };
    const slowOverlay = computeSpanBaselineOverlay(
      slowChild,
      1_001_000_000,
      1_000_000_000,
      20_000_000,
      0,
      1,
      (ns) => Math.min(1, Math.max(0, (ns - 1_000_000_000) / 20_000_000)),
      catalogBaselines
    );
    assert.ok(slowOverlay);
    assert.equal(slowOverlay.isMinBucketFloor, true);
    assert.equal(slowOverlay.markerPercent, 30);
    assert.ok(Math.abs(slowOverlay.ratio - 3.6) < 0.001);
  });
});

describe('isFailingSpan OTLP codes and flame self time interval merging', () => {
  it('treats numeric OTLP OK ("1") as healthy and evaluates RPC status attributes independently', () => {
    assert.equal(isFailingSpan(makeSpan({ spanId: 'ok-num', statusCode: '1' })), false);
    assert.equal(isFailingSpan(makeSpan({ spanId: 'err-num', statusCode: '2' })), true);
    assert.equal(
      isFailingSpan(
        makeSpan({
          spanId: 'rpc-mixed',
          statusCode: 'STATUS_CODE_OK',
          attributes: { 'rpc.grpc.status_code': '0', 'rpc.response.status_code': 'UNAVAILABLE' },
        })
      ),
      true
    );
  });

  it('merges overlapping parallel child spans and sets selfTimeNs=0 for zero-duration spans', () => {
    const trace: Trace = {
      traceId: 't-flame',
      spans: [
        makeSpan({ spanId: 'root', startTime: 1_000_000_000, duration: 100_000_000 }),
        makeSpan({ spanId: 'c1', parentSpanId: 'root', startTime: 1_010_000_000, duration: 50_000_000 }),
        makeSpan({ spanId: 'c2', parentSpanId: 'root', startTime: 1_020_000_000, duration: 70_000_000 }),
        makeSpan({ spanId: 'zero', parentSpanId: 'root', startTime: 1_090_000_000, duration: 0 }),
      ],
    };
    const flame = buildFlameRows(trace, null);
    // Children cover [10ms..90ms] (merged = 80ms) -> root selfTimeNs = 20ms (not 0!).
    assert.equal(flame.nodeMap.get('root')!.selfTimeNs, 20_000_000);
    // Zero-duration span must report selfTimeNs = 0, not the 250_000ns visual bar floor.
    assert.equal(flame.nodeMap.get('zero')!.selfTimeNs, 0);
  });
});
