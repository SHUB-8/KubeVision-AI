package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/kubevision/backend/internal/storage"
	"github.com/kubevision/backend/models"
)

func (h *Handlers) currentThresholds() models.ThresholdSettings {
	if h.store != nil {
		if settings, ok, err := h.store.GetUISettings(); err == nil && ok {
			return settings.Thresholds
		}
	}
	return defaultSettings(h.defaultNamespace).Thresholds
}

func (h *Handlers) GetIncidents(c *gin.Context) {
	namespace := ""
	if rawNS := c.Query("namespace"); rawNS != "all" {
		ns, ok := h.requestNamespace(c)
		if !ok {
			return
		}
		namespace = ns
	}

	status := c.Query("status")
	switch status {
	case "", "active", "acknowledged", "resolved":
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "status must be one of: active, acknowledged, resolved"})
		return
	}

	severity := c.Query("severity")
	switch severity {
	case "", "warning", "critical":
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "severity must be one of: warning, critical"})
		return
	}

	limit := 100
	if raw := c.Query("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 500 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "limit must be between 1 and 500"})
			return
		}
		limit = parsed
	}

	incidents, err := h.detector.ListIncidents(namespace, status, severity, limit)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if namespace == "" && !h.dynamicNamespaces && len(h.observedNamespaces) > 0 {
		filtered := make([]models.Incident, 0, len(incidents))
		for _, inc := range incidents {
			if h.namespaceAllowed(inc.Namespace) {
				filtered = append(filtered, inc)
			}
		}
		incidents = filtered
	}
	c.JSON(http.StatusOK, incidents)
}

func (h *Handlers) ScanIncidents(c *gin.Context) {
	namespace, ok := h.requestNamespace(c)
	if !ok {
		return
	}
	window, ok := h.requestWindow(c)
	if !ok {
		return
	}
	incidents, err := h.detector.ScanNamespace(c.Request.Context(), namespace, window, h.currentThresholds())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"status":    "ok",
		"incidents": incidents,
	})
}

func (h *Handlers) AcknowledgeIncident(c *gin.Context) {
	h.transitionIncident(c, "acknowledged")
}

func (h *Handlers) ResolveIncident(c *gin.Context) {
	h.transitionIncident(c, "resolved")
}

func (h *Handlers) transitionIncident(c *gin.Context, targetStatus string) {
	id := c.Param("id")
	ns, svc, rule, ok := storage.ParseIncidentID(id)
	if !ok || !validNamespace(ns) || !validServiceName(svc) || !validIncidentRule(rule) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid incident id"})
		return
	}
	if !h.namespaceAllowed(ns) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "incident namespace is not in the configured observed namespace list"})
		return
	}
	updated, err := h.detector.UpdateIncidentStatus(id, targetStatus)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "incident not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, updated)
}
