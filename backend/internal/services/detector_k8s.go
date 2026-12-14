package services

import (
	"fmt"
	"time"

	"github.com/kubevision/backend/internal/clients/k8s"
	"github.com/kubevision/backend/internal/storage"
	"github.com/kubevision/backend/models"
)

func (d *Detector) evaluatePodSignatures(pod models.PodInfo, svc string, emit func(models.Incident)) {
	if pod.TerminatedReason == "OOMKilled" {
		emit(models.Incident{
			Service:  svc,
			Rule:     "oom_killed",
			Category: "pod",
			Severity: "critical",
			Title:    fmt.Sprintf("%s OOMKilled", svc),
			Summary:  fmt.Sprintf("Pod %s was terminated due to OOMKilled (%d restarts).", pod.Name, pod.Restart),
			Value:    float64(max(1, int(pod.Restart))),
			Unit:     "count",
			Evidence: models.IncidentEvidence{
				Pod:         pod.Name,
				Source:      "k8s-pod",
				EventReason: "OOMKilled",
				LogKeyword:  "oom|killed|memory",
			},
		})
		return
	}

	switch pod.WaitingReason {
	case "CrashLoopBackOff", "CreateContainerConfigError":
		emit(models.Incident{
			Service:  svc,
			Rule:     "pod_crash",
			Category: "pod",
			Severity: "critical",
			Title:    fmt.Sprintf("%s in %s", svc, pod.WaitingReason),
			Summary:  fmt.Sprintf("Pod %s is failing to start (%s, %d restarts).", pod.Name, pod.WaitingReason, pod.Restart),
			Value:    float64(max(1, int(pod.Restart))),
			Unit:     "count",
			Evidence: models.IncidentEvidence{
				Pod:         pod.Name,
				Source:      "k8s-pod",
				EventReason: pod.WaitingReason,
				LogKeyword:  "error|panic|exception|fatal",
			},
		})
		return
	case "ImagePullBackOff", "ErrImagePull", "InvalidImageName":
		emit(models.Incident{
			Service:  svc,
			Rule:     "pod_crash",
			Category: "pod",
			Severity: "warning",
			Title:    fmt.Sprintf("%s image pull failure (%s)", svc, pod.WaitingReason),
			Summary:  fmt.Sprintf("Pod %s cannot pull its container image (%s).", pod.Name, pod.WaitingReason),
			Value:    1,
			Unit:     "count",
			Evidence: models.IncidentEvidence{
				Pod:         pod.Name,
				Source:      "k8s-pod",
				EventReason: pod.WaitingReason,
			},
		})
		return
	}

	if pod.Status == "Failed" {
		emit(models.Incident{
			Service:  svc,
			Rule:     "pod_crash",
			Category: "pod",
			Severity: "critical",
			Title:    fmt.Sprintf("%s pod failed", svc),
			Summary:  fmt.Sprintf("Pod %s is in Failed phase (reason: %s).", pod.Name, nonEmptyOr(pod.TerminatedReason, "unknown")),
			Value:    1,
			Unit:     "count",
			Evidence: models.IncidentEvidence{
				Pod:        pod.Name,
				Source:     "k8s-pod",
				LogKeyword: "error|fatal|panic",
			},
		})
	} else if pod.Status == "Pending" {
		emit(models.Incident{
			Service:  svc,
			Rule:     "pod_pending",
			Category: "pod",
			Severity: "warning",
			Title:    fmt.Sprintf("%s pod pending", svc),
			Summary:  fmt.Sprintf("Pod %s is stuck in Pending phase.", pod.Name),
			Value:    1,
			Unit:     "count",
			Evidence: models.IncidentEvidence{
				Pod:    pod.Name,
				Source: "k8s-pod",
			},
		})
	}
}

func (d *Detector) evaluatePVCSignature(pvc models.PVCInfo, emit func(models.Incident)) {
	if pvc.Status == "Bound" || pvc.Status == "" {
		return
	}
	severity := "warning"
	if pvc.Status == "Lost" {
		severity = "critical"
	}
	emit(models.Incident{
		Service:  pvc.Name,
		Rule:     "pvc_pending",
		Category: "storage",
		Severity: severity,
		Title:    fmt.Sprintf("PVC %s is %s", pvc.Name, pvc.Status),
		Summary:  fmt.Sprintf("PersistentVolumeClaim %s is in %s state.", pvc.Name, pvc.Status),
		Value:    1,
		Unit:     "count",
		Evidence: models.IncidentEvidence{
			Source:      "k8s-pvc",
			EventReason: pvc.Status,
		},
	})
}

func (d *Detector) evaluateWarningEvents(
	namespace string,
	now time.Time,
	podToWorkload map[string]string,
	podReady map[string]bool,
	alreadyDetected map[string]models.Incident,
	emit func(models.Incident),
) {
	cutoff := now.Add(-eventLookbackWindow)
	probeCutoff := now.Add(-probeLookbackWindow)
	events, err := d.store.ListRecentK8sEvents(namespace, cutoff)
	if err != nil {
		return
	}

	for _, ev := range events {
		observed, err := time.Parse(time.RFC3339Nano, ev.LastObservedAt)
		if err != nil {
			continue
		}
		svc := ev.InvolvedObjectName
		if mapped, ok := podToWorkload[ev.InvolvedObjectName]; ok && mapped != "" {
			svc = mapped
		} else if ev.InvolvedObjectKind == "Pod" && ev.InvolvedObjectName != "" {
			svc = k8s.ExtractServiceName(ev.InvolvedObjectName)
		}
		if svc == "" {
			continue
		}

		var rule, category, severity, title string
		switch ev.Reason {
		case "Unhealthy":
			isReady, knownPod := podReady[ev.InvolvedObjectName]
			if observed.Before(probeCutoff) {
				continue
			}
			if knownPod && isReady && (ev.Count < 2 || now.Sub(observed) > probeRecoveryGrace) {
				continue
			}
			rule = "probe_unhealthy"
			category = "pod"
			severity = "warning"
			if ev.Count >= 3 {
				severity = "critical"
			}
			title = fmt.Sprintf("%s health probe failing", svc)
		case "OOMKilling":
			rule = "oom_killed"
			category = "pod"
			severity = "critical"
			title = fmt.Sprintf("%s OOMKilled", svc)
		case "Evicted":
			rule = "pod_evicted"
			category = "pod"
			severity = "critical"
			title = fmt.Sprintf("%s pod evicted", svc)
		case "FailedScheduling", "FailedMount", "FailedAttachVolume":
			rule = "k8s_warning"
			category = "pod"
			severity = "warning"
			if ev.Count >= 3 {
				severity = "critical"
			}
			title = fmt.Sprintf("%s %s", svc, ev.Reason)
		case "BackOff":
			if _, exists := alreadyDetected[storage.IncidentID(namespace, svc, "pod_crash")]; exists {
				continue
			}
			rule = "pod_crash"
			category = "pod"
			severity = "critical"
			title = fmt.Sprintf("%s container crash loop (%s)", svc, ev.Reason)
		default:
			continue
		}

		emit(models.Incident{
			Service:    svc,
			Rule:       rule,
			Category:   category,
			Severity:   severity,
			Title:      title,
			Summary:    fmt.Sprintf("%s (%dx): %s", ev.Reason, max(1, int(ev.Count)), ev.Message),
			Value:      float64(max(1, int(ev.Count))),
			Unit:       "count",
			LastSeenAt: observed.UTC().Format(time.RFC3339),
			Evidence: models.IncidentEvidence{
				Pod:         ev.InvolvedObjectName,
				Source:      "k8s-event",
				EventReason: ev.Reason,
				LogKeyword:  "error|fail|timeout|refused",
			},
		})
	}
}
