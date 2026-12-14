package services

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/kubevision/backend/internal/clients/prometheus"
	"github.com/kubevision/backend/internal/clients/tempo"
	"github.com/kubevision/backend/models"
)

const languageWarmInterval = 2 * time.Minute

// LanguageCatalog owns runtime language voting from traced spans, throttled
// trace warm-up, and target_info > Tempo merging behind one seam.
type LanguageCatalog struct {
	promClient  prometheus.MetricsReader
	tempoClient tempo.TraceReader

	mu        sync.Mutex
	langs     map[string]string
	langVotes map[string]map[string]int
	warmAt    time.Time
	warming   bool
}

func NewLanguageCatalog(prom prometheus.MetricsReader, traces tempo.TraceReader) *LanguageCatalog {
	if isNilValue(prom) {
		prom = nil
	}
	if isNilValue(traces) {
		traces = nil
	}
	return &LanguageCatalog{
		promClient:  prom,
		tempoClient: traces,
		langs:       make(map[string]string),
		langVotes:   make(map[string]map[string]int),
	}
}

// NoteLanguage records a runtime language observation; an alternative language
// only replaces the incumbent once it strictly outnumbers it.
func (c *LanguageCatalog) NoteLanguage(service, lang string) {
	service = strings.TrimSpace(service)
	lang = normalizeLanguage(lang)
	if service == "" || lang == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.langs == nil {
		c.langs = make(map[string]string)
	}
	if c.langVotes == nil {
		c.langVotes = make(map[string]map[string]int)
	}
	votes := c.langVotes[service]
	if votes == nil {
		votes = make(map[string]int)
		c.langVotes[service] = votes
	}
	votes[lang]++
	if votes[lang] > votes[c.langs[service]] {
		c.langs[service] = lang
	}
}

// NoteSpans extracts telemetry.sdk.language observations from fetched spans.
func (c *LanguageCatalog) NoteSpans(spans []models.Span) {
	for _, s := range spans {
		if lang := s.Attributes["telemetry.sdk.language"]; lang != "" && s.ServiceName != "" {
			c.NoteLanguage(s.ServiceName, lang)
		}
	}
}

// TraceLanguages returns a snapshot copy of trace-observed workload languages.
func (c *LanguageCatalog) TraceLanguages() map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]string, len(c.langs))
	for k, v := range c.langs {
		out[k] = v
	}
	return out
}

// WarmAsync triggers a throttled background sample of diverse root traces.
func (c *LanguageCatalog) WarmAsync() {
	if c == nil || c.tempoClient == nil {
		return
	}
	c.mu.Lock()
	if c.warming || time.Since(c.warmAt) < languageWarmInterval {
		c.mu.Unlock()
		return
	}
	c.warming = true
	c.mu.Unlock()

	go func() {
		defer func() {
			c.mu.Lock()
			c.warming = false
			c.warmAt = time.Now()
			c.mu.Unlock()
		}()
		warmCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		batches, err := c.tempoClient.SampleRootTraces(warmCtx, 8)
		if err != nil {
			slog.Warn("language warm-up search failed", "error", err)
			return
		}
		for _, spans := range batches {
			c.NoteSpans(spans)
		}
	}()
}

// ForNamespace resolves workload runtime languages (target_info > Tempo vote).
func (c *LanguageCatalog) ForNamespace(ctx context.Context, namespace string) map[string]string {
	var fromMetrics map[string]string
	if c.promClient != nil {
		languages, err := c.promClient.GetServiceLanguages(ctx, namespace)
		if err != nil {
			slog.Warn("target_info language query failed", "namespace", namespace, "error", err)
		} else {
			fromMetrics = languages
		}
	}
	return MergeServiceLanguages(fromMetrics, c.TraceLanguages())
}

// MergeServiceLanguages joins metric-derived and trace-derived language maps,
// giving target_info priority over sampled trace attributes.
func MergeServiceLanguages(primary, fallback map[string]string) map[string]string {
	if len(primary) == 0 && len(fallback) == 0 {
		return nil
	}
	merged := make(map[string]string, len(primary)+len(fallback))
	for service, language := range fallback {
		if language = normalizeLanguage(language); language != "" {
			merged[service] = language
		}
	}
	for service, language := range primary {
		if language = normalizeLanguage(language); language != "" {
			merged[service] = language
		}
	}
	return merged
}

func normalizeLanguage(language string) string {
	return strings.ToLower(strings.TrimSpace(language))
}

func AttachNodeLanguages(topology *models.Topology, languages map[string]string) {
	if topology == nil || len(languages) == 0 {
		return
	}
	for i := range topology.Nodes {
		if topology.Nodes[i].Type != "service" {
			continue
		}
		if language := languages[topology.Nodes[i].ID]; language != "" {
			topology.Nodes[i].Language = language
		}
	}
}

func AttachServiceLanguages(svcs []models.Service, languages map[string]string) []models.Service {
	for i := range svcs {
		if lang := strings.TrimSpace(languages[svcs[i].Name]); lang != "" {
			svcs[i].Language = lang
		}
	}
	return svcs
}
