package services

import (
	"reflect"

	"github.com/kubevision/backend/internal/clients/prometheus"
	"github.com/kubevision/backend/models"
)

const histogramPegBoundary = 10.0

type LatencyValue struct {
	Value  float64
	Source string
}

// WorkloadRED holds aggregated Rate, ErrorRate, and quantile Latencies for one
// workload with explicit evidence provenance and 10s histogram-peg guarding.
type WorkloadRED struct {
	Rate            float64
	RateSource      string
	ErrorRate       float64
	ErrorRateSource string
	Latencies       map[string]LatencyValue
}

func (w *WorkloadRED) Latency(quantile string) LatencyValue {
	if w == nil || w.Latencies == nil {
		return LatencyValue{}
	}
	return w.Latencies[quantile]
}

func isNilValue(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Ptr, reflect.Interface, reflect.Slice, reflect.Map, reflect.Func:
		return rv.IsNil()
	default:
		return false
	}
}

// AggregateWorkloadRED consolidates multi-protocol Prometheus server and client
// series into per-workload RED summaries using a single peg-guard and provenance policy.
func AggregateWorkloadRED(snap prometheus.WorkloadREDSnapshot) map[string]*WorkloadRED {
	out := make(map[string]*WorkloadRED)
	getOrCreate := func(svc string) *WorkloadRED {
		w, ok := out[svc]
		if !ok {
			w = &WorkloadRED{Latencies: make(map[string]LatencyValue)}
			out[svc] = w
		}
		return w
	}

	for _, r := range snap.ServerRates {
		svc := prometheus.MetricServiceName(r.Metric)
		if svc == "" {
			continue
		}
		if v := r.FloatValue(); v > 0 {
			w := getOrCreate(svc)
			w.Rate += v
			w.RateSource = models.SourceMetrics
		} else {
			getOrCreate(svc)
		}
	}

	for _, r := range snap.HTTPServerErrors {
		svc := prometheus.MetricServiceName(r.Metric)
		if svc == "" {
			continue
		}
		v := r.FloatValue()
		w := getOrCreate(svc)
		w.ErrorRate = v
		w.ErrorRateSource = models.SourceMetrics
	}
	for _, r := range snap.RPCServerErrors {
		svc := prometheus.MetricServiceName(r.Metric)
		if svc == "" {
			continue
		}
		v := r.FloatValue()
		w := getOrCreate(svc)
		w.ErrorRate += v
		w.ErrorRateSource = models.SourceMetrics
	}
	for _, r := range snap.ClientServerErrors {
		svc := r.Metric["server_address"]
		if svc == "" {
			continue
		}
		w := getOrCreate(svc)
		if w.ErrorRate == 0 {
			if v := r.FloatValue(); v > 0 {
				w.ErrorRate = v
				w.ErrorRateSource = models.SourceClientObserved
			}
		}
	}

	for q, series := range snap.Latencies {
		clientLat := make(map[string]float64)
		for _, r := range series.Client {
			if svc := r.Metric["server_address"]; svc != "" {
				if v := r.FloatValue(); v > 0 {
					clientLat[svc] = v
				}
			}
		}

		applyServer := func(entries []prometheus.VectorResult) {
			for _, r := range entries {
				svc := prometheus.MetricServiceName(r.Metric)
				if svc == "" {
					continue
				}
				v := r.FloatValue()
				if v <= 0 {
					continue
				}
				if v >= histogramPegBoundary && clientLat[svc] > 0 && clientLat[svc] < 5.0 {
					continue
				}
				w := getOrCreate(svc)
				cur := w.Latencies[q]
				if cur.Value > 0 && v >= histogramPegBoundary && cur.Value < histogramPegBoundary {
					continue
				}
				if cur.Value == 0 || (cur.Value >= histogramPegBoundary && v < histogramPegBoundary) {
					w.Latencies[q] = LatencyValue{Value: v, Source: models.SourceMetrics}
				}
			}
		}
		applyServer(series.HTTPServer)
		applyServer(series.RPCServer)

		for svc, v := range clientLat {
			w := getOrCreate(svc)
			cur := w.Latencies[q]
			if cur.Value == 0 || (cur.Value >= histogramPegBoundary && v < 5.0) {
				w.Latencies[q] = LatencyValue{Value: v, Source: models.SourceClientObserved}
			}
		}
	}

	return out
}

// AggregateNodeFromEdges computes inbound Rate, ErrorRate, BytesRate, and
// peg-guarded P95 latency for a topology node from its incoming edges and
// server-side latency map.
func AggregateNodeFromEdges(node models.Node, edges []models.Edge, serverLatencies map[string]float64) models.Node {
	var totalInboundRate float64
	var totalInboundBytes float64
	var weightedLatencySum float64
	var totalLatencyRate float64
	var totalErrors float64
	rateSource := ""
	latencySource := ""

	for _, e := range edges {
		if e.Target != node.ID {
			continue
		}
		totalInboundRate += e.Rate
		totalInboundBytes += e.BytesRate
		if e.Rate > 0 {
			rateSource = weakerSource(rateSource, e.RateSource)
		}
		if e.LatencyP95 > 0 && e.Rate > 0 {
			weightedLatencySum += e.LatencyP95 * e.Rate
			totalLatencyRate += e.Rate
			latencySource = weakerSource(latencySource, e.LatencySource)
		}
		totalErrors += e.ErrorRate * e.Rate
	}

	// Leaving Rate/LatencyP95 at zero with an empty source signals "not measured"
	// rather than "measured as 0".
	if totalInboundRate > 0 {
		node.Rate = totalInboundRate
		node.BytesRate = totalInboundBytes
		node.RateSource = rateSource
		node.ErrorRate = totalErrors / totalInboundRate

		sLat, hasServer := serverLatencies[node.ID]
		weightedCallerLat := 0.0
		if totalLatencyRate > 0 {
			weightedCallerLat = weightedLatencySum / totalLatencyRate
		}

		if hasServer && sLat > 0 && !(sLat >= histogramPegBoundary && weightedCallerLat > 0 && weightedCallerLat < 5.0) {
			node.LatencyP95 = sLat
			node.LatencySource = models.SourceMetrics
		} else if weightedCallerLat > 0 {
			node.LatencyP95 = weightedCallerLat
			node.LatencySource = latencySource
		} else if hasServer && sLat > 0 {
			node.LatencyP95 = sLat
			node.LatencySource = models.SourceMetrics
		}
	} else if totalInboundBytes > 0 {
		node.BytesRate = totalInboundBytes
	}
	return node
}
