package services

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"math"
	"net"
	"slices"
	"strings"

	"github.com/kubevision/backend/internal/clients/prometheus"
	"github.com/kubevision/backend/models"
)

func deterministicEdgeID(source, target string) string {
	sum := sha256.Sum256([]byte(source + "->" + target))
	return fmt.Sprintf("e-%x", sum[:6])
}

type edgeAccumulator struct {
	source          string
	target          string
	sourceNamespace string
	targetNamespace string
	protocol        string
	rate            float64
	errorRate       float64
	latencyP95      float64
	bytesRate       float64
	rateSource      string
	latencySource   string
	rpcServices     map[string]struct{}
	serverAddresses map[string]struct{}
}

type rawMetricEntry = prometheus.VectorResult

// sourceRank orders provenance by strength of evidence. A larger rank is weaker.
func sourceRank(s string) int {
	switch s {
	case models.SourceMetrics:
		return 0
	case models.SourceClientObserved:
		return 1
	case models.SourceTraces:
		return 2
	case models.SourceEstimated:
		return 3
	}
	return -1 // unset
}

// weakerSource returns whichever source is less trustworthy, so an aggregate
// never claims better evidence than its weakest input. An unset source means
// "no contribution" and yields to the other.
func weakerSource(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	if sourceRank(b) > sourceRank(a) {
		return b
	}
	return a
}

type edgeBuilder struct {
	namespace       string
	ipToService     map[string]string
	svcProtocols    map[string]string
	nodeMap         map[string]models.Node
	knownServices   map[string]string
	edgeMap         map[string]*edgeAccumulator
	serverLatencies map[string]float64
	httpSeriesRates map[string]float64
	rpcSeriesRates  map[string]float64
	dbSeriesRates   map[string]float64
	edgeErrNum      map[string]float64
	edgeFallbackErr map[string]float64
	seenFlows       map[string]struct{}
}

func newEdgeBuilder(
	namespace string,
	ipToService, svcProtocols map[string]string,
	nodeMap map[string]models.Node,
) *edgeBuilder {
	knownServices := prometheus.BuildServiceLookup()
	for svcName := range svcProtocols {
		prometheus.RegisterServiceLookupNames(knownServices, svcName)
	}
	for id, n := range nodeMap {
		if n.Type == "service" {
			prometheus.RegisterServiceLookupNames(knownServices, id)
		}
	}

	return &edgeBuilder{
		namespace:       namespace,
		ipToService:     ipToService,
		svcProtocols:    svcProtocols,
		nodeMap:         nodeMap,
		knownServices:   knownServices,
		edgeMap:         make(map[string]*edgeAccumulator),
		serverLatencies: make(map[string]float64),
		httpSeriesRates: make(map[string]float64),
		rpcSeriesRates:  make(map[string]float64),
		dbSeriesRates:   make(map[string]float64),
		edgeErrNum:      make(map[string]float64),
		edgeFallbackErr: make(map[string]float64),
		seenFlows:       make(map[string]struct{}),
	}
}

func (b *edgeBuilder) nodeKey(name, endpointNamespace string) string {
	if endpointNamespace != "" && endpointNamespace != b.namespace {
		return endpointNamespace + "/" + name
	}
	return name
}

func (b *edgeBuilder) edgeKey(src, dst, sourceNamespace, targetNamespace string) string {
	return b.nodeKey(src, sourceNamespace) + "->" + b.nodeKey(dst, targetNamespace)
}

func (b *edgeBuilder) lookupEdge(src, dst, sourceNamespace, targetNamespace string) (*edgeAccumulator, bool) {
	e, ok := b.edgeMap[b.edgeKey(src, dst, sourceNamespace, targetNamespace)]
	if ok {
		setEdgeNamespaces(e, sourceNamespace, targetNamespace)
	}
	return e, ok
}

func (b *edgeBuilder) getOrCreate(src, dst, sourceNamespace, targetNamespace string) *edgeAccumulator {
	key := b.edgeKey(src, dst, sourceNamespace, targetNamespace)
	if e, exists := b.edgeMap[key]; exists {
		setEdgeNamespaces(e, sourceNamespace, targetNamespace)
		return e
	}
	e := &edgeAccumulator{
		source:          src,
		target:          dst,
		sourceNamespace: sourceNamespace,
		targetNamespace: targetNamespace,
	}
	b.edgeMap[key] = e
	return e
}

func targetNamespaceFromMetric(metric map[string]string, serverAddr string) string {
	return firstNonEmpty(
		metric["server_service_namespace"],
		metric["server_k8s_namespace_name"],
		namespaceFromAddress(serverAddr),
	)
}

func rpcSeriesKey(src, serverAddr, targetNS, rpcMethod string) string {
	return src + "|" + serverAddr + "|" + targetNS + "|" + rpcMethod
}

func (b *edgeBuilder) resolveClientEdge(r rawMetricEntry, resolveRPC bool) (src, target, targetNS string, ok bool) {
	src = prometheus.MetricServiceName(r.Metric)
	serverAddr := r.Metric["server_address"]
	if src == "" || serverAddr == "" {
		return "", "", "", false
	}
	target = resolveTarget(serverAddr, b.ipToService)
	targetNS = targetNamespaceFromMetric(r.Metric, serverAddr)
	if resolveRPC && (targetNS == "" || targetNS == b.namespace) {
		target = prometheus.ResolveRPCTarget(target, r.Metric["rpc_method"], b.knownServices)
	}
	if target == "" || (src == target && (targetNS == "" || targetNS == b.namespace)) {
		return "", "", "", false
	}
	return src, target, targetNS, true
}

func recordEdgeIdentifiers(e *edgeAccumulator, metric map[string]string) {
	if addr := strings.TrimSpace(metric["server_address"]); addr != "" && net.ParseIP(addr) == nil {
		if e.serverAddresses == nil {
			e.serverAddresses = make(map[string]struct{})
		}
		e.serverAddresses[addr] = struct{}{}
	}
	if method := strings.TrimSpace(strings.TrimPrefix(metric["rpc_method"], "/")); method != "" {
		if slash := strings.IndexByte(method, '/'); slash > 0 {
			svc := strings.TrimSpace(method[:slash])
			if svc != "" {
				if e.rpcServices == nil {
					e.rpcServices = make(map[string]struct{})
				}
				e.rpcServices[svc] = struct{}{}
			}
		}
	}
}

func sortedMapKeys(m map[string]struct{}) []string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func (b *edgeBuilder) addClientRates(entries []rawMetricEntry, protocol string, resolveRPC bool, seriesRates map[string]float64, seriesSubKey func(map[string]string) string) {
	for _, r := range entries {
		src, target, targetNS, ok := b.resolveClientEdge(r, resolveRPC)
		if !ok {
			continue
		}
		rate := r.FloatValue()
		if seriesRates != nil {
			sub := ""
			if seriesSubKey != nil {
				sub = seriesSubKey(r.Metric)
			}
			seriesRates[rpcSeriesKey(src, r.Metric["server_address"], targetNS, sub)] += rate
		}
		e := b.getOrCreate(src, target, b.namespace, targetNS)
		recordEdgeIdentifiers(e, r.Metric)
		e.rate += rate
		e.rateSource = models.SourceMetrics
		if protocol != "" {
			e.protocol = protocol
		}
	}
}

func (b *edgeBuilder) addClientLatencies(entries []rawMetricEntry, source string, resolveRPC bool) {
	for _, r := range entries {
		src, target, targetNS, ok := b.resolveClientEdge(r, resolveRPC)
		if !ok {
			continue
		}
		if e, exists := b.lookupEdge(src, target, b.namespace, targetNS); exists {
			if lat := r.FloatValue(); lat > 0 {
				if e.latencyP95 == 0 ||
					(e.latencyP95 >= histogramPegBoundary && lat < histogramPegBoundary) ||
					((lat < histogramPegBoundary || e.latencyP95 >= histogramPegBoundary) && lat > e.latencyP95) {
					e.latencyP95 = lat
					e.latencySource = source
				}
			}
		}
	}
}

func (b *edgeBuilder) applyClientErrors(entries []rawMetricEntry, defaultProto string, resolveRPC bool, seriesRates map[string]float64, seriesSubKey func(map[string]string) string) {
	for _, r := range entries {
		src, target, targetNS, ok := b.resolveClientEdge(r, resolveRPC)
		if !ok {
			continue
		}
		ratio, valid := r.TryFloatValue()
		if !valid || ratio <= 0 {
			continue
		}
		k := b.edgeKey(src, target, b.namespace, targetNS)
		e := b.getOrCreate(src, target, b.namespace, targetNS)
		if e.protocol == "" && defaultProto != "" {
			e.protocol = defaultProto
		}
		sub := ""
		if seriesSubKey != nil {
			sub = seriesSubKey(r.Metric)
		}
		if sRate := seriesRates[rpcSeriesKey(src, r.Metric["server_address"], targetNS, sub)]; sRate > 0 {
			b.edgeErrNum[k] += ratio * sRate
		} else if ratio > b.edgeFallbackErr[k] {
			b.edgeFallbackErr[k] = ratio
		}
	}
}

func (b *edgeBuilder) applyServerLatencies(entries []rawMetricEntry) {
	for _, r := range entries {
		svc := prometheus.MetricServiceName(r.Metric)
		lat, ok := r.TryFloatValue()
		if svc == "" || !ok || lat <= 0 {
			continue
		}
		existing, exists := b.serverLatencies[svc]
		if exists && existing > 0 {
			// Prefer non-pegged values; among comparable values keep the higher spike.
			if lat >= histogramPegBoundary && existing < histogramPegBoundary {
				continue
			}
			if (lat >= histogramPegBoundary) == (existing >= histogramPegBoundary) && lat <= existing {
				continue
			}
		}
		b.serverLatencies[svc] = lat
		for _, e := range b.edgeMap {
			if e.target == svc && (e.targetNamespace == "" || e.targetNamespace == b.namespace) &&
				(e.latencyP95 == 0 ||
					(e.latencyP95 >= histogramPegBoundary && lat < histogramPegBoundary) ||
					((lat < histogramPegBoundary || e.latencyP95 >= histogramPegBoundary) && lat > e.latencyP95)) {
				e.latencyP95 = lat
				e.latencySource = models.SourceMetrics
			}
		}
	}
}

func (b *edgeBuilder) applyServerLatencyFallback(entries []rawMetricEntry) {
	for _, r := range entries {
		serverAddr := r.Metric["server_address"]
		target := resolveTarget(serverAddr, b.ipToService)
		targetNS := targetNamespaceFromMetric(r.Metric, serverAddr)
		lat := r.FloatValue()
		if target == "" || lat <= 0 {
			continue
		}
		for _, e := range b.edgeMap {
			if e.target == target && (targetNS == "" || e.targetNamespace == targetNS) && e.latencyP95 == 0 {
				e.latencyP95 = lat
				e.latencySource = models.SourceClientObserved
			}
		}
	}
}

func (b *edgeBuilder) buildServerRateMap(entries []rawMetricEntry) map[string]float64 {
	srvRateMap := make(map[string]float64)
	measured := make(map[string]bool)
	for _, r := range entries {
		if svc := prometheus.MetricServiceName(r.Metric); svc != "" {
			key := b.nodeKey(svc, b.namespace)
			if !measured[key] {
				srvRateMap[key] = r.FloatValue()
				measured[key] = true
			}
		}
	}
	// For polyglot services without native Go server metrics, accumulate inbound call rates from callers.
	for _, e := range b.edgeMap {
		if e.rate > 0 {
			key := b.nodeKey(e.target, e.targetNamespace)
			if !measured[key] {
				srvRateMap[key] += e.rate
			}
		}
	}
	return srvRateMap
}

func (b *edgeBuilder) finalizeEdges(srvRateMap map[string]float64) []models.Edge {
	// Precompute measured inbound rates and unmeasured flow weights per target node
	// so unmeasured flow edges share only the residual server rate instead of duplicating it.
	measuredInbound := make(map[string]float64)
	unmeasuredBytes := make(map[string]float64)
	unmeasuredCount := make(map[string]int)
	for _, e := range b.edgeMap {
		tKey := b.nodeKey(e.target, e.targetNamespace)
		if e.rate > 0 {
			measuredInbound[tKey] += e.rate
		} else {
			unmeasuredBytes[tKey] += e.bytesRate
			unmeasuredCount[tKey]++
		}
	}

	edges := make([]models.Edge, 0, len(b.edgeMap))
	for k, e := range b.edgeMap {
		if errNum := b.edgeErrNum[k]; errNum > 0 && e.rate > 0 {
			e.errorRate = math.Min(1.0, errNum/e.rate)
		} else if fb := b.edgeFallbackErr[k]; fb > 0 && e.errorRate == 0 {
			e.errorRate = fb
		}
		// Estimate from a namespace-aware peer before replacing names with topology node IDs.
		if e.rate == 0 {
			tKey := b.nodeKey(e.target, e.targetNamespace)
			if targetRate := srvRateMap[tKey]; targetRate > 0 {
				residual := targetRate - measuredInbound[tKey]
				if residual > 0 {
					if totalBytes := unmeasuredBytes[tKey]; totalBytes > 0 {
						e.rate = residual * (e.bytesRate / totalBytes)
					} else if count := unmeasuredCount[tKey]; count > 0 {
						e.rate = residual / float64(count)
					}
					if e.rate > 0 {
						e.rateSource = models.SourceEstimated
					}
				}
			} else if srcRate := srvRateMap[b.nodeKey(e.source, e.sourceNamespace)]; srcRate > 0 {
				e.rate = srcRate
				e.rateSource = models.SourceEstimated
			}
		}

		if _, exists := b.nodeMap[e.source]; !exists {
			e.source = ensureTopologyNode(b.nodeMap, e.source, e.sourceNamespace, b.namespace, b.svcProtocols)
		}
		if _, exists := b.nodeMap[e.target]; !exists {
			e.target = ensureTopologyNode(b.nodeMap, e.target, e.targetNamespace, b.namespace, b.svcProtocols)
		}

		if e.protocol == "" {
			e.protocol = firstNonEmpty(b.svcProtocols[e.target], b.svcProtocols[e.source], "TCP")
		}

		edges = append(edges, models.Edge{
			Source:          e.source,
			Target:          e.target,
			Protocol:        e.protocol,
			Rate:            e.rate,
			ErrorRate:       e.errorRate,
			LatencyP95:      e.latencyP95,
			BytesRate:       e.bytesRate,
			RateSource:      e.rateSource,
			LatencySource:   e.latencySource,
			RPCServices:     sortedMapKeys(e.rpcServices),
			ServerAddresses: sortedMapKeys(e.serverAddresses),
		})
	}

	slices.SortFunc(edges, func(a, b models.Edge) int {
		return cmp.Or(
			cmp.Compare(a.Source, b.Source),
			cmp.Compare(a.Target, b.Target),
			cmp.Compare(a.Protocol, b.Protocol),
			cmp.Compare(a.Rate, b.Rate),
			cmp.Compare(a.BytesRate, b.BytesRate),
		)
	})

	usedIDs := make(map[string]int, len(edges))
	for i := range edges {
		baseID := deterministicEdgeID(edges[i].Source, edges[i].Target)
		id := baseID
		if count := usedIDs[baseID]; count > 0 {
			id = fmt.Sprintf("%s-%d", baseID, count)
		}
		usedIDs[baseID]++
		edges[i].ID = id
	}

	return edges
}

func (s *TopologyService) buildEdges(
	ctx context.Context,
	namespace, window string,
	ipToService map[string]string,
	svcProtocols map[string]string,
	nodeMap map[string]models.Node,
) ([]models.Edge, map[string]float64, error) {
	if s.promClient == nil {
		return nil, map[string]float64{}, nil
	}
	tel, err := s.promClient.FetchEdgeTelemetry(ctx, namespace, window)
	if err != nil {
		return nil, nil, err
	}

	b := newEdgeBuilder(namespace, ipToService, svcProtocols, nodeMap)
	httpRouteKey := func(m map[string]string) string { return m["http_route"] }
	rpcMethodKey := func(m map[string]string) string { return m["rpc_method"] }

	// Layer 1: L7 Outbound Client Metrics (HTTP, gRPC)
	b.addClientRates(tel.HTTPClientRates, "HTTP/1.1", false, b.httpSeriesRates, httpRouteKey)
	b.addClientRates(tel.RPCClientRates, "gRPC", true, b.rpcSeriesRates, rpcMethodKey)

	// Layer 2: eBPF Network Flow Metrics (TCP, RESP, DBs, uninstrumented clients)
	b.processFlows(tel.InboundFlows)
	b.processFlows(tel.OutboundFlows)

	// Layer 1: DB/cache client metrics (only measured source for datastores;
	// db_server_* histograms mis-pair operations on persistent connections).
	b.addClientRates(tel.DBClientRates, "", false, b.dbSeriesRates, nil)
	b.addClientLatencies(tel.DBClientLatencies, models.SourceClientObserved, false)

	// Client edge latency and error rates across RPC, HTTP, and DB
	b.addClientLatencies(tel.RPCEdgeLatencies, models.SourceMetrics, true)
	b.applyClientErrors(tel.RPCEdgeErrors, "gRPC", true, b.rpcSeriesRates, rpcMethodKey)
	b.applyClientErrors(tel.HTTPEdgeErrors, "HTTP/1.1", false, b.httpSeriesRates, httpRouteKey)
	b.applyClientErrors(tel.DBEdgeErrors, "", false, b.dbSeriesRates, nil)

	// Server latencies (HTTP and gRPC) + server-level client latency fallback
	b.applyServerLatencies(tel.HTTPServerLatencies)
	b.applyServerLatencies(tel.RPCServerLatencies)
	b.applyServerLatencyFallback(tel.ClientLatencyByServer)

	srvRateMap := b.buildServerRateMap(tel.ServerRates)
	return b.finalizeEdges(srvRateMap), b.serverLatencies, nil
}
