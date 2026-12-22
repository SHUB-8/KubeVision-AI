package api

import (
	"cmp"
	"fmt"
	"github.com/gin-gonic/gin"
	"github.com/kubevision/backend/internal/clients/loki"
	"github.com/kubevision/backend/internal/clients/tempo"
	"github.com/kubevision/backend/models"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var traceIDRegex = regexp.MustCompile(`^[a-fA-F0-9]{32}$`)

func (h *Handlers) GetTraces(c *gin.Context) {
	traceID := c.Param("trace_id")
	if !traceIDRegex.MatchString(traceID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "trace ID must contain 32 hexadecimal characters"})
		return
	}
	if h.tempoClient == nil {
		c.JSON(http.StatusOK, models.Trace{TraceID: traceID, Spans: []models.Span{}})
		return
	}
	spans, err := h.tempoClient.GetTrace(c.Request.Context(), traceID)
	if err != nil {
		respondInternalError(c, "load trace", err)
		return
	}
	h.langCatalog.NoteSpans(spans)
	c.JSON(http.StatusOK, models.Trace{TraceID: traceID, Spans: spans})
}

// parseTraceWindow accepts Go-style durations (5m, 1h, 24h) for the trace
// search window, so the header's time-range control governs traces like it
// governs metrics and logs. Empty lets Tempo apply its own default.
func parseTraceWindow(w string) (time.Duration, error) {
	if w == "" {
		return 0, nil
	}
	// Parse Prometheus durations including day ("1d") and week ("1w") units.
	if dur, ok := parsePromDuration(w); ok {
		if dur < time.Minute || dur > 24*time.Hour {
			return 0, fmt.Errorf("window must be a duration between 1m and 24h (e.g. 5m, 1h)")
		}
		return dur, nil
	}
	return 0, fmt.Errorf("window must be a duration between 1m and 24h (e.g. 5m, 1h)")
}

func parsePromDuration(raw string) (time.Duration, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	if d, err := time.ParseDuration(raw); err == nil {
		return d, true
	}
	if num, ok := strings.CutSuffix(raw, "d"); ok {
		if n, err := strconv.ParseInt(num, 10, 64); err == nil && n > 0 {
			return time.Duration(n) * 24 * time.Hour, true
		}
	}
	if num, ok := strings.CutSuffix(raw, "w"); ok {
		if n, err := strconv.ParseInt(num, 10, 64); err == nil && n > 0 {
			return time.Duration(n) * 7 * 24 * time.Hour, true
		}
	}
	return 0, false
}

func (h *Handlers) SearchTraces(c *gin.Context) {
	namespace := c.Query("namespace")
	if namespace != "" {
		if !validNamespace(namespace) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "namespace must be a valid Kubernetes namespace name"})
			return
		}
		if !h.namespaceAllowed(namespace) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "namespace is not in the configured observed namespace list"})
			return
		}
	}
	serviceName := c.Query("serviceName")
	if serviceName == "" {
		serviceName = c.Query("service")
	}
	if serviceName != "" && !validServiceName(serviceName) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "service name must be a valid Kubernetes name"})
		return
	}
	targetService := strings.TrimSpace(c.Query("targetService"))
	if targetService != "" && !validServiceName(targetService) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "targetService must be a valid Kubernetes name"})
		return
	}
	operation := strings.TrimSpace(c.Query("operation"))
	if len(operation) > 128 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "operation filter must be at most 128 characters"})
		return
	}
	sortMode := strings.TrimSpace(c.Query("sort"))
	switch sortMode {
	case "", "newest", "oldest", "duration_desc", "duration_asc", "spans_desc", "spans_asc", "errors_first":
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "sort must be one of: newest, oldest, duration_desc, duration_asc, spans_desc, spans_asc, errors_first"})
		return
	}
	limit := 20
	if l := c.Query("limit"); l != "" {
		parsed, err := strconv.Atoi(l)
		if err != nil || parsed < 1 || parsed > 100 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "limit must be between 1 and 100"})
			return
		}
		limit = parsed
	}
	// Optional server-side status filter. Errors are frequently a few percent
	// of traffic, so fetching the newest N traces and filtering client-side
	// misses them; Tempo can select them directly.
	status := c.Query("status")
	switch status {
	case "", "error", "ok", "unset":
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "status must be one of: error, ok, unset"})
		return
	}

	var startSec, endSec int64
	rawStart := strings.TrimSpace(c.Query("start"))
	rawEnd := strings.TrimSpace(c.Query("end"))
	if rawStart != "" || rawEnd != "" {
		if rawStart == "" || rawEnd == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "both start and end Unix-second timestamps must be provided together"})
			return
		}
		var err1, err2 error
		startSec, err1 = strconv.ParseInt(rawStart, 10, 64)
		endSec, err2 = strconv.ParseInt(rawEnd, 10, 64)
		if err1 != nil || err2 != nil || startSec <= 0 || endSec <= startSec {
			c.JSON(http.StatusBadRequest, gin.H{"error": "start and end must be valid increasing Unix-second timestamps"})
			return
		}
		if endSec-startSec > maxCustomRangeSeconds {
			c.JSON(http.StatusBadRequest, gin.H{"error": "custom time range must not exceed 30 days"})
			return
		}
	} else {
		window := c.Query("window")
		win, err := parseTraceWindow(window)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if win > 0 {
			endSec = time.Now().Unix()
			startSec = endSec - int64(win.Seconds())
		}
	}

	minDuration := strings.TrimSpace(c.Query("minDuration"))
	if minDuration != "" {
		dur, err := time.ParseDuration(minDuration)
		if err != nil || dur <= 0 || dur > 24*time.Hour {
			c.JSON(http.StatusBadRequest, gin.H{"error": "minDuration must be a positive duration up to 24h"})
			return
		}
		minDuration = dur.String()
	} else if minDurMs := strings.TrimSpace(c.Query("minDurationMs")); minDurMs != "" {
		ms, err := strconv.Atoi(minDurMs)
		if err != nil || ms <= 0 || ms > 86400000 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "minDurationMs must be an integer between 1 and 86400000"})
			return
		}
		minDuration = fmt.Sprintf("%dms", ms)
	}
	traces, err := h.tempoClient.SearchTracesWithOptions(c.Request.Context(), tempo.SearchOptions{
		Namespace:     namespace,
		ServiceName:   serviceName,
		TargetService: targetService,
		Operation:     operation,
		Sort:          sortMode,
		Limit:         limit,
		StartSec:      startSec,
		EndSec:        endSec,
		Status:        status,
		MinDuration:   minDuration,
	})
	if err != nil {
		respondInternalError(c, "search traces", err)
		return
	}
	for _, tr := range traces {
		h.langCatalog.NoteSpans(tr.Spans)
	}
	c.JSON(http.StatusOK, traces)
}

// GetTraceLogs returns the log lines emitted by EVERY service in a trace,
// inside that trace's time window (padded). The reason a request failed is
// often logged by the callee, not by the service whose node the operator
// clicked, so a single-service log query can legitimately come back empty.
func (h *Handlers) GetTraceLogs(c *gin.Context) {
	traceID := c.Param("trace_id")
	if !traceIDRegex.MatchString(traceID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "trace ID must contain 32 hexadecimal characters"})
		return
	}
	namespace, ok := h.requestNamespace(c)
	if !ok {
		return
	}
	if h.tempoClient == nil || h.lokiClient == nil {
		c.JSON(http.StatusOK, models.TraceLogs{TraceID: traceID})
		return
	}

	spans, err := h.tempoClient.GetTrace(c.Request.Context(), traceID)
	if err != nil {
		respondInternalError(c, "load trace logs trace", err)
		return
	}

	const traceLogLimit = 300

	var minStart, maxEnd int64
	serviceSet := make(map[string]struct{})
	podsByNS := make(map[string]map[string]struct{})
	missingServicesByNS := make(map[string]map[string]struct{})
	addPod := func(ns, podName string) {
		if ns == "" || podName == "" {
			return
		}
		if podsByNS[ns] == nil {
			podsByNS[ns] = make(map[string]struct{})
		}
		podsByNS[ns][podName] = struct{}{}
	}
	for _, span := range spans {
		if span.StartTime > 0 && (minStart == 0 || span.StartTime < minStart) {
			minStart = span.StartTime
		}
		if end := span.StartTime + span.Duration; end > maxEnd {
			maxEnd = end
		}
		spanNS := namespace
		if span.Namespace != "" && h.namespaceAllowed(span.Namespace) {
			spanNS = span.Namespace
		}
		if span.ServiceName != "" && span.ServiceName != "unknown" {
			serviceSet[span.ServiceName] = struct{}{}
		}
		if span.PodName != "" {
			addPod(spanNS, span.PodName)
		} else if span.ServiceName != "" && span.ServiceName != "unknown" {
			if missingServicesByNS[spanNS] == nil {
				missingServicesByNS[spanNS] = make(map[string]struct{})
			}
			missingServicesByNS[spanNS][span.ServiceName] = struct{}{}
		}
	}
	if minStart == 0 {
		c.JSON(http.StatusOK, models.TraceLogs{TraceID: traceID})
		return
	}

	services := make([]string, 0, len(serviceSet))
	for service := range serviceSet {
		services = append(services, service)
	}
	slices.Sort(services)

	workloadByPod := make(map[string]string)
	podsByWorkloadByNS := make(map[string]map[string][]string)
	if h.k8sClient != nil {
		nsToFetch := make(map[string]struct{})
		nsToFetch[namespace] = struct{}{}
		for ns := range missingServicesByNS {
			nsToFetch[ns] = struct{}{}
		}
		for ns := range podsByNS {
			nsToFetch[ns] = struct{}{}
		}
		for ns := range nsToFetch {
			if pods, err := h.k8sClient.GetPods(c.Request.Context(), ns); err == nil {
				wlMap := make(map[string][]string)
				for _, pod := range pods {
					workloadByPod[pod.Name] = pod.WorkloadName
					if pod.WorkloadName != "" {
						wlMap[pod.WorkloadName] = append(wlMap[pod.WorkloadName], pod.Name)
					}
				}
				podsByWorkloadByNS[ns] = wlMap
			}
		}
	}

	// Resolve exact pods for spans lacking PodName; retain service names only for fallback.
	fallbackServicesByNS := make(map[string][]string)
	for ns, svcMap := range missingServicesByNS {
		wlMap := podsByWorkloadByNS[ns]
		for svc := range svcMap {
			if matched := wlMap[svc]; len(matched) > 0 {
				for _, p := range matched {
					addPod(ns, p)
				}
			} else {
				fallbackServicesByNS[ns] = append(fallbackServicesByNS[ns], svc)
			}
		}
	}

	// Logs are timestamped by the collector on receipt, so pad the trace window.
	// Query the core [minStart, maxEnd] window forward first so post-trace traffic
	// in the +3s tail cannot displace in-trace logs.
	startNS := minStart - int64(2*time.Second)
	if startNS < 0 {
		startNS = 0
	}
	endNS := maxEnd + int64(3*time.Second)
	if endNS <= minStart {
		endNS = minStart + int64(3*time.Second)
	}

	queryNamespaces := make(map[string]struct{})
	for ns := range podsByNS {
		queryNamespaces[ns] = struct{}{}
	}
	for ns := range fallbackServicesByNS {
		queryNamespaces[ns] = struct{}{}
	}
	if len(queryNamespaces) == 0 {
		queryNamespaces[namespace] = struct{}{}
	}

	parseNano := func(s string) int64 {
		v, _ := strconv.ParseInt(s, 10, 64)
		return v
	}
	queryWindowForward := func(wStart, wEnd int64, budget int) ([]models.LogEntry, bool, error) {
		if wEnd <= wStart || budget <= 0 {
			return nil, false, nil
		}
		var combined []models.LogEntry
		truncated := false
		startStr := strconv.FormatInt(wStart, 10)
		endStr := strconv.FormatInt(wEnd, 10)
		var queries []struct{ ns, logQL string }
		for ns := range queryNamespaces {
			var exactPods []string
			for p := range podsByNS[ns] {
				exactPods = append(exactPods, p)
			}
			if len(exactPods) > 0 {
				queries = append(queries, struct{ ns, logQL string }{ns, loki.BuildLogQLForPods(ns, exactPods, "")})
			}
			if svcs := fallbackServicesByNS[ns]; len(svcs) > 0 {
				queries = append(queries, struct{ ns, logQL string }{ns, loki.BuildLogQLForServices(ns, svcs, "")})
			} else if len(exactPods) == 0 && len(services) > 0 {
				queries = append(queries, struct{ ns, logQL string }{ns, loki.BuildLogQLForServices(ns, services, "")})
			}
		}
		for _, q := range queries {
			batch, err := h.lokiClient.QueryRangeWithDirection(
				c.Request.Context(),
				q.logQL,
				startStr,
				endStr,
				budget+1,
				"forward",
			)
			if err != nil {
				return nil, false, err
			}
			if len(batch) > budget {
				truncated = true
				batch = batch[:budget]
			}
			combined = append(combined, batch...)
		}
		slices.SortStableFunc(combined, func(a, b models.LogEntry) int {
			return cmp.Compare(parseNano(a.Timestamp), parseNano(b.Timestamp))
		})
		if len(combined) > budget {
			truncated = true
			combined = combined[:budget]
		}
		return combined, truncated, nil
	}

	coreEnd := maxEnd
	if coreEnd <= minStart {
		coreEnd = minStart + 1
	}
	entries, truncated, err := queryWindowForward(minStart, coreEnd, traceLogLimit)
	if err != nil {
		respondInternalError(c, "load trace logs", err)
		return
	}
	if len(entries) < traceLogLimit {
		// Prioritize forward post-trace padding so delayed collector-flushed logs are not dropped.
		if endNS > coreEnd {
			rem := traceLogLimit - len(entries)
			post, postTrunc, postErr := queryWindowForward(coreEnd+1, endNS, rem)
			if postErr != nil {
				slog.Warn("trace log post-padding query failed", "traceId", traceID, "error", postErr)
			} else {
				entries = append(entries, post...)
				truncated = truncated || postTrunc
			}
		}
		if len(entries) < traceLogLimit && startNS < minStart {
			rem := traceLogLimit - len(entries)
			pre, preTrunc, preErr := queryWindowForward(startNS, minStart-1, rem)
			if preErr != nil {
				slog.Warn("trace log pre-padding query failed", "traceId", traceID, "error", preErr)
			} else {
				entries = append(entries, pre...)
				truncated = truncated || preTrunc
			}
		}
	}

	out := make([]models.TraceLogEntry, 0, len(entries))
	for _, entry := range entries {
		pod := entry.Labels["kubernetes_pod_name"]
		service := workloadByPod[pod]
		if service == "" {
			service = pod
		}
		out = append(out, models.TraceLogEntry{LogEntry: entry, Service: service})
	}
	// Chronological order: the trace is a timeline, newest-first buries the cause.
	nanos := func(s string) int64 {
		v, _ := strconv.ParseInt(s, 10, 64)
		return v
	}
	slices.SortStableFunc(out, func(a, b models.TraceLogEntry) int {
		return cmp.Compare(nanos(a.Timestamp), nanos(b.Timestamp))
	})
	if len(out) > traceLogLimit {
		out = out[:traceLogLimit]
		truncated = true
	}

	c.JSON(http.StatusOK, models.TraceLogs{
		TraceID:   traceID,
		Services:  services,
		StartNS:   startNS,
		EndNS:     endNS,
		Truncated: truncated,
		Limit:     traceLogLimit,
		Entries:   out,
	})
}

var (
	// Deployment ReplicaSet pod: <name>-<rsHash 6-10>-<podHash 5>
	deployPodSuffixRe = regexp.MustCompile(`^[a-z0-9]{6,10}-[a-z0-9]{5}$`)
	// DaemonSet / Job / ReplicaSet pod: <name>-<hash 5> or StatefulSet <name>-<ordinal>
	shortPodSuffixRe = regexp.MustCompile(`^([0-9]+|[bcdfghjklmnpqrstvwxz2456789]{5})$`)
)

func podBelongsToWorkload(pod, target string) bool {
	if pod == target {
		return true
	}
	suffix, ok := strings.CutPrefix(pod, target+"-")
	if !ok || suffix == "" {
		return false
	}
	return deployPodSuffixRe.MatchString(suffix) || shortPodSuffixRe.MatchString(suffix)
}

func (h *Handlers) resolveWorkloadPods(c *gin.Context, namespace, target string) []string {
	return h.resolveWorkloadPodsWithHistory(c, namespace, target, "", "", nil)
}

func (h *Handlers) resolveWorkloadPodsWithHistory(c *gin.Context, namespace, target, startNS, endNS string, cachedLokiPods []string) []string {
	if target == "" {
		return nil
	}
	seen := make(map[string]struct{})
	var exact []string
	add := func(name string) {
		if name == "" {
			return
		}
		if _, dup := seen[name]; !dup {
			seen[name] = struct{}{}
			exact = append(exact, name)
		}
	}
	if h.k8sClient != nil {
		if pods, err := h.k8sClient.GetPods(c.Request.Context(), namespace); err == nil {
			for _, p := range pods {
				if p.Name == target || p.WorkloadName == target {
					add(p.Name)
				}
			}
		}
	}
	lokiPods := cachedLokiPods
	if lokiPods == nil && h.lokiClient != nil && startNS != "" && endNS != "" {
		if discovered, err := h.lokiClient.GetPodLabelValues(c.Request.Context(), namespace, startNS, endNS); err == nil {
			lokiPods = discovered
		}
	}
	for _, pod := range lokiPods {
		if podBelongsToWorkload(pod, target) {
			add(pod)
		}
	}
	return exact
}

func (h *Handlers) resolveLogTargets(c *gin.Context, namespace string, targets []string, filter, startNS, endNS string) string {
	seen := make(map[string]struct{}, len(targets))
	unique := make([]string, 0, len(targets))
	for _, t := range targets {
		if t == "" {
			continue
		}
		if _, ok := seen[t]; !ok {
			seen[t] = struct{}{}
			unique = append(unique, t)
		}
	}
	if len(unique) == 0 {
		return loki.BuildLogQL(namespace, "", filter)
	}
	var lokiPods []string
	if h.lokiClient != nil && startNS != "" && endNS != "" {
		if discovered, err := h.lokiClient.GetPodLabelValues(c.Request.Context(), namespace, startNS, endNS); err == nil {
			lokiPods = discovered
		}
	}
	if len(unique) == 1 {
		if exactPods := h.resolveWorkloadPodsWithHistory(c, namespace, unique[0], startNS, endNS, lokiPods); len(exactPods) > 0 {
			return loki.BuildLogQLForPods(namespace, exactPods, filter)
		}
		return loki.BuildLogQL(namespace, unique[0], filter)
	}

	var exactPods []string
	allResolved := true
	for _, target := range unique {
		resolved := h.resolveWorkloadPodsWithHistory(c, namespace, target, startNS, endNS, lokiPods)
		if len(resolved) == 0 {
			allResolved = false
			break
		}
		exactPods = append(exactPods, resolved...)
	}
	if allResolved && len(exactPods) > 0 {
		return loki.BuildLogQLForPods(namespace, exactPods, filter)
	}
	return loki.BuildLogQLForServices(namespace, unique, filter)
}

func (h *Handlers) GetLogs(c *gin.Context) {
	pod := c.Query("pod")
	namespace, ok := h.requestNamespace(c)
	if !ok {
		return
	}
	filter := c.Query("filter")
	if len(filter) > 256 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "filter must be at most 256 characters"})
		return
	}
	if filter != "" {
		if _, err := regexp.Compile(filter); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "filter must be a valid regular expression"})
			return
		}
	}
	if pod != "" && !validPodName(pod) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "pod must be a valid Kubernetes name or name prefix"})
		return
	}
	var targets []string
	if pod != "" {
		targets = append(targets, pod)
	}
	if extraRaw := strings.TrimSpace(c.Query("extraPods")); extraRaw != "" {
		parts := strings.Split(extraRaw, ",")
		if len(parts) > 16 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "extraPods must contain at most 16 items"})
			return
		}
		for _, item := range parts {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			if !validPodName(item) {
				c.JSON(http.StatusBadRequest, gin.H{"error": "extraPods entries must be valid Kubernetes names or prefixes"})
				return
			}
			targets = append(targets, item)
		}
	}
	limit := 100
	if l := c.Query("limit"); l != "" {
		parsed, err := strconv.Atoi(l)
		if err != nil || parsed < 1 || parsed > 500 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "limit must be between 1 and 500"})
			return
		}
		limit = parsed
	}

	now := time.Now()
	start := fmt.Sprintf("%d", now.Add(-1*time.Hour).UnixNano())
	end := fmt.Sprintf("%d", now.UnixNano())
	if s := c.Query("start"); s != "" {
		start = s
	}
	if e := c.Query("end"); e != "" {
		end = e
	}
	startValue, startErr := strconv.ParseInt(start, 10, 64)
	endValue, endErr := strconv.ParseInt(end, 10, 64)
	if startErr != nil || endErr != nil || startValue <= 0 || endValue <= startValue {
		c.JSON(http.StatusBadRequest, gin.H{"error": "start and end must be valid increasing Unix nanosecond timestamps"})
		return
	}

	if h.lokiClient == nil {
		c.JSON(http.StatusOK, []models.LogEntry{})
		return
	}

	logQL := h.resolveLogTargets(c, namespace, targets, filter, start, end)

	entries, err := h.lokiClient.QueryRange(c.Request.Context(), logQL, start, end, limit)
	if err != nil {
		respondInternalError(c, "query logs", err)
		return
	}
	c.JSON(http.StatusOK, entries)
}

func (h *Handlers) GetLogVolume(c *gin.Context) {
	if h.lokiClient == nil {
		c.JSON(http.StatusOK, []models.LogVolumeBucket{})
		return
	}
	namespace, ok := h.requestNamespace(c)
	if !ok {
		return
	}
	pod := strings.TrimSpace(c.Query("pod"))
	service := strings.TrimSpace(c.Query("service"))
	if pod != "" && !validPodName(pod) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "pod must be a valid Kubernetes name"})
		return
	}
	if service != "" && !validServiceName(service) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "service must be a valid Kubernetes service name"})
		return
	}
	target := pod
	if target == "" {
		target = service
	}
	step := strings.TrimSpace(c.Query("step"))
	if step != "" {
		dur, ok := parsePromDuration(step)
		if !ok || dur < time.Second || dur > 24*time.Hour {
			c.JSON(http.StatusBadRequest, gin.H{"error": "step must be a duration between 1s and 24h"})
			return
		}
		step = dur.String()
	}

	now := time.Now()
	start := now.Add(-15 * time.Minute)
	end := now

	if s := strings.TrimSpace(c.Query("start")); s != "" {
		sec, err := strconv.ParseInt(s, 10, 64)
		if err != nil || sec <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "start must be a positive Unix timestamp in seconds"})
			return
		}
		start = time.Unix(sec, 0)
	}
	if e := strings.TrimSpace(c.Query("end")); e != "" {
		sec, err := strconv.ParseInt(e, 10, 64)
		if err != nil || sec <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "end must be a positive Unix timestamp in seconds"})
			return
		}
		end = time.Unix(sec, 0)
	}
	if window := strings.TrimSpace(c.Query("window")); window != "" {
		dur, ok := parsePromDuration(window)
		if !ok || dur <= 0 || dur > 7*24*time.Hour {
			c.JSON(http.StatusBadRequest, gin.H{"error": "window must be a positive duration up to 7d"})
			return
		}
		start = end.Add(-dur)
	}
	if !end.After(start) || end.Sub(start) > 7*24*time.Hour {
		c.JSON(http.StatusBadRequest, gin.H{"error": "log volume time range must be positive and at most 7 days"})
		return
	}

	resolvedStep, stepSec, err := loki.ResolveLogVolumeStep(start.Unix(), end.Unix(), step)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	exactPods := h.resolveWorkloadPodsWithHistory(
		c,
		namespace,
		target,
		strconv.FormatInt(start.UnixNano(), 10),
		strconv.FormatInt(end.UnixNano(), 10),
		nil,
	)
	buckets, err := h.lokiClient.GetLogVolumeWithPods(c.Request.Context(), namespace, target, exactPods, start.Unix(), end.Unix(), resolvedStep)
	if err != nil {
		respondInternalError(c, "query log volume", err)
		return
	}
	c.Header("X-Log-Volume-Step-Seconds", strconv.FormatInt(stepSec, 10))
	c.JSON(http.StatusOK, buckets)
}
