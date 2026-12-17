package tempo

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/kubevision/backend/models"
)

// reparentOrphanSpans repairs the known eBPF-collection limitation on
// long-lived multiplexed HTTP/2/gRPC connections where a CLIENT span loses its
// in-process parent span.
func reparentOrphanSpans(spans []models.Span) {
	ids := make(map[string]struct{}, len(spans))
	for _, s := range spans {
		ids[s.SpanID] = struct{}{}
	}

	type hostSpan struct {
		start, end int64
		idx        int
	}
	hosts := make(map[string][]hostSpan)
	for i, s := range spans {
		if !isClientSpan(s) {
			hosts[s.ServiceName] = append(hosts[s.ServiceName], hostSpan{start: s.StartTime, end: s.StartTime + s.Duration, idx: i})
		}
	}

	for i := range spans {
		s := &spans[i]
		if !isClientSpan(*s) {
			continue
		}
		if s.ParentSpanID != "" {
			if _, ok := ids[s.ParentSpanID]; ok {
				continue
			}
		}

		candidates := hosts[s.ServiceName]
		best := -1
		var bestStart int64
		for _, c := range candidates {
			if s.StartTime >= c.start && s.StartTime <= c.end {
				if best == -1 || c.start > bestStart {
					best = c.idx
					bestStart = c.start
				}
			}
		}
		if best == -1 {
			continue
		}
		s.ParentSpanID = spans[best].SpanID
		s.ParentInferred = true
	}
}

func isClientSpan(s models.Span) bool {
	if s.Kind != "" {
		return s.Kind == "client"
	}
	return strings.Contains(strings.ToLower(s.Attributes["span.kind"]), "client")
}

func normalizeSpanKind(kind string) string {
	kind = strings.TrimSpace(kind)
	kind = strings.TrimPrefix(kind, "SPAN_KIND_")
	return strings.ToLower(kind)
}

func isGenericRPCName(name string) bool {
	return name == "grpc" || name == "*" || name == "_OTHER"
}

// enrichGenericRPCNames recovers the operation name for spans whose RPC method
// degraded to a placeholder by pairing with the opposite-kind span in the trace.
func enrichGenericRPCNames(spans []models.Span) {
	type candidate struct {
		generic int
		source  int
		score   int
	}

	generic := make([]int, 0)
	for i := range spans {
		if spans[i].RPCNameInferred {
			continue
		}
		if isGenericRPCSpan(spans[i]) {
			generic = append(generic, i)
		}
	}
	if len(generic) == 0 {
		return
	}

	candidates := make([]candidate, 0)
	for _, gi := range generic {
		for si := range spans {
			if si == gi || spans[si].RPCNameInferred {
				continue
			}
			score, ok := rpcPairScore(spans[gi], spans[si])
			if !ok {
				continue
			}
			candidates = append(candidates, candidate{generic: gi, source: si, score: score})
		}
	}
	slices.SortStableFunc(candidates, func(a, b candidate) int {
		return cmp.Compare(a.score, b.score)
	})

	usedGeneric := make(map[int]bool, len(generic))
	usedSource := make(map[int]bool, len(candidates))
	for _, cand := range candidates {
		if usedGeneric[cand.generic] || usedSource[cand.source] {
			continue
		}
		method, ok := concreteRPCMethod(spans[cand.source])
		if !ok {
			continue
		}
		target := &spans[cand.generic]
		target.OperationName = method
		if target.Attributes == nil {
			target.Attributes = make(map[string]string)
		}
		target.Attributes["rpc.method"] = method
		target.Attributes["kubevision.rpc_method_inferred"] = "true"
		target.RPCNameInferred = true
		usedGeneric[cand.generic] = true
		usedSource[cand.source] = true
	}
}

func isGenericRPCSpan(s models.Span) bool {
	if isGenericRPCName(s.OperationName) {
		return true
	}
	if strings.HasPrefix(s.OperationName, "grpc ") || strings.HasPrefix(s.OperationName, "rpc ") {
		return true
	}
	return strings.TrimSpace(s.Attributes["rpc.method"]) == "_OTHER"
}

func concreteRPCMethod(s models.Span) (string, bool) {
	method := strings.TrimSpace(s.Attributes["rpc.method"])
	if method == "" || method == "_OTHER" || isGenericRPCName(method) {
		return "", false
	}
	if !strings.Contains(method, "/") {
		return "", false
	}
	return method, true
}

func rpcPairScore(generic, candidate models.Span) (int, bool) {
	gKind, cKind := generic.Kind, candidate.Kind
	if gKind == "" || cKind == "" || gKind == cKind {
		return 0, false
	}
	if (gKind == "server" && cKind != "client") || (gKind == "client" && cKind != "server") {
		return 0, false
	}

	const tolerance = int64(2 * time.Millisecond)
	var client, server models.Span
	if gKind == "client" {
		client, server = generic, candidate
	} else {
		client, server = candidate, generic
	}
	clientStart, clientEnd := client.StartTime, client.StartTime+client.Duration
	if server.StartTime < clientStart-tolerance || server.StartTime > clientEnd+tolerance {
		return 0, false
	}

	targetScore, ok := rpcTargetScore(client, server)
	if !ok {
		return 0, false
	}
	return abs64(server.StartTime-clientStart) + targetScore, true
}

func rpcTargetScore(client, server models.Span) (int, bool) {
	address := strings.TrimSpace(client.Attributes["server.address"])
	if address == "" {
		address = strings.TrimSpace(client.Attributes["peer.service"])
	}
	if address == "" {
		address = strings.TrimSpace(client.Attributes["net.peer.name"])
	}
	if address != "" && address == server.ServiceName {
		return 0, true
	}

	clientPort := strings.TrimSpace(client.Attributes["server.port"])
	serverPort := strings.TrimSpace(server.Attributes["server.port"])
	if clientPort != "" && serverPort != "" && clientPort == serverPort {
		return 50, true
	}
	return 0, false
}

func abs64(v int64) int {
	if v < 0 {
		return int(-v)
	}
	return int(v)
}
