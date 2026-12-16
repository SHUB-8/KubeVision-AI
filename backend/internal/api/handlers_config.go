package api

import (
	"fmt"
	"math"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/kubevision/backend/models"
)

func (h *Handlers) GetConfig(c *gin.Context) {
	settings, ok, err := h.store.GetUISettings()
	if err != nil || !ok {
		settings = defaultSettings(h.defaultNamespace)
	}
	if !validNamespace(settings.Namespace) || !h.namespaceAllowed(settings.Namespace) {
		settings.Namespace = h.defaultNamespace
	}
	if !validWindow(settings.TimeWindow) {
		settings.TimeWindow = models.DefaultWindow
	}
	c.JSON(http.StatusOK, settings)
}

func (h *Handlers) UpdateConfig(c *gin.Context) {
	var settings models.UISettings
	if err := c.ShouldBindJSON(&settings); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if !validNamespace(settings.Namespace) || !h.namespaceAllowed(settings.Namespace) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "namespace must be one of the configured observed namespaces"})
		return
	}
	if !validWindow(settings.TimeWindow) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "timeWindow must be a valid Prometheus duration"})
		return
	}
	if settings.Theme == "" {
		settings.Theme = "dark"
	} else if settings.Theme != "dark" && settings.Theme != "light" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "theme must be dark or light"})
		return
	}
	if settings.RefreshInterval < 0 || (settings.RefreshInterval > 0 && settings.RefreshInterval < 5) || settings.RefreshInterval > 3600 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "refreshInterval must be 0 (off) or between 5 and 3600 seconds"})
		return
	}
	if err := validateThresholds(settings.Thresholds); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := h.store.SaveUISettings(settings); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, settings)
}

func validateThresholds(t models.ThresholdSettings) error {
	checkRatio := func(name string, warn, crit float64) error {
		if math.IsNaN(warn) || math.IsInf(warn, 0) || math.IsNaN(crit) || math.IsInf(crit, 0) {
			return fmt.Errorf("%s thresholds must be finite numbers", name)
		}
		if warn <= 0 || warn > 1 || crit <= warn || crit > 1 {
			return fmt.Errorf("%s thresholds must satisfy 0 < warning < critical <= 1", name)
		}
		return nil
	}
	if err := checkRatio("errorRate", t.ErrorRateWarning, t.ErrorRateCritical); err != nil {
		return err
	}
	if math.IsNaN(t.LatencyWarning) || math.IsInf(t.LatencyWarning, 0) || math.IsNaN(t.LatencyCritical) || math.IsInf(t.LatencyCritical, 0) {
		return fmt.Errorf("latency thresholds must be finite numbers")
	}
	if t.LatencyWarning <= 0 || t.LatencyCritical <= t.LatencyWarning || t.LatencyCritical > 300 {
		return fmt.Errorf("latency thresholds must satisfy 0 < warning < critical <= 300 seconds")
	}
	if err := checkRatio("cpu", t.CPUWarning, t.CPUCritical); err != nil {
		return err
	}
	if err := checkRatio("memory", t.MemoryWarning, t.MemoryCritical); err != nil {
		return err
	}
	return nil
}

func defaultSettings(namespace string) models.UISettings {
	return models.UISettings{
		Theme:           "dark",
		RefreshInterval: 15,
		TimeWindow:      models.DefaultWindow,
		Namespace:       namespace,
		Thresholds: models.ThresholdSettings{
			ErrorRateWarning: 0.01, ErrorRateCritical: 0.05,
			LatencyWarning: 0.5, LatencyCritical: 1.0,
			CPUWarning: 0.7, CPUCritical: 0.9,
			MemoryWarning: 0.7, MemoryCritical: 0.9,
		},
		Display: models.DisplaySettings{
			ShowAnnotations: true, ShowProtocolStats: true, ShowK8sMetadata: true,
		},
	}
}
