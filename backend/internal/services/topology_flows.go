package services

func (b *edgeBuilder) processFlows(entries []rawMetricEntry) {
	for _, r := range entries {
		srcRaw := r.Metric["k8s_src_owner_name"]
		dstRaw := r.Metric["k8s_dst_owner_name"]
		dir := r.Metric["direction"]

		sourceNS := firstNonEmpty(r.Metric["k8s_src_namespace"], b.namespace)
		targetNS := r.Metric["k8s_dst_namespace"]
		if srcRaw == "" || dstRaw == "" || (srcRaw == dstRaw && (targetNS == "" || sourceNS == targetNS)) {
			continue
		}
		if b.seenFlows != nil {
			flowKey := srcRaw + "|" + dstRaw + "|" + r.Metric["k8s_src_namespace"] + "|" + r.Metric["k8s_dst_namespace"] + "|" + dir
			if _, seen := b.seenFlows[flowKey]; seen {
				continue
			}
			b.seenFlows[flowKey] = struct{}{}
		}

		// Filter out infrastructure agents outside the user's workload scope
		if isSystemWorkload(srcRaw) && r.Metric["k8s_src_namespace"] != b.namespace {
			continue
		}
		if isSystemWorkload(dstRaw) && r.Metric["k8s_dst_namespace"] != b.namespace {
			continue
		}

		source := resolveTarget(srcRaw, b.ipToService)
		target := resolveTarget(dstRaw, b.ipToService)
		if source == "" || target == "" || (source == target && (targetNS == "" || sourceNS == targetNS)) {
			continue
		}

		if isDatabaseOrCache(source) && !isDatabaseOrCache(target) {
			source, target = target, source
			r.Metric["k8s_src_namespace"], r.Metric["k8s_dst_namespace"] = r.Metric["k8s_dst_namespace"], r.Metric["k8s_src_namespace"]
		} else if isTrafficGenerator(target) && !isTrafficGenerator(source) {
			source, target = target, source
			r.Metric["k8s_src_namespace"], r.Metric["k8s_dst_namespace"] = r.Metric["k8s_dst_namespace"], r.Metric["k8s_src_namespace"]
		}

		byteRate := r.FloatValue()
		if dir == "response" {
			// Response packets flow in the return direction; ignore to prevent back-edges
			continue
		}

		if dir == "request" {
			sourceNS := firstNonEmpty(r.Metric["k8s_src_namespace"], b.namespace)
			targetNS := r.Metric["k8s_dst_namespace"]
			e := b.getOrCreate(source, target, sourceNS, targetNS)
			e.bytesRate += byteRate
		} else if dir == "unknown" {
			// For raw socket flows where protocol handshake is opaque (e.g. client -> service):
			_, dstIsSvc := b.svcProtocols[target]
			_, srcIsSvc := b.svcProtocols[source]

			var edgeSrc, edgeDst string
			if dstIsSvc && !srcIsSvc {
				edgeSrc, edgeDst = source, target
			} else if srcIsSvc && !dstIsSvc {
				edgeSrc, edgeDst = target, source
			} else {
				edgeSrc, edgeDst = source, target
			}

			// Do not override an already discovered forward edge with a reverse flow
			edgeSourceNS := firstNonEmpty(r.Metric["k8s_src_namespace"], b.namespace)
			edgeTargetNS := r.Metric["k8s_dst_namespace"]
			if edgeSrc != source {
				edgeSourceNS, edgeTargetNS = edgeTargetNS, edgeSourceNS
			}
			revKey := b.edgeKey(edgeDst, edgeSrc, edgeTargetNS, edgeSourceNS)
			if _, revExists := b.edgeMap[revKey]; revExists {
				continue
			}

			e := b.getOrCreate(edgeSrc, edgeDst, edgeSourceNS, edgeTargetNS)
			e.bytesRate += byteRate
		}
	}
}

func setEdgeNamespaces(edge *edgeAccumulator, sourceNamespace, targetNamespace string) {
	if sourceNamespace != "" {
		edge.sourceNamespace = sourceNamespace
	}
	if targetNamespace != "" {
		edge.targetNamespace = targetNamespace
	}
}
