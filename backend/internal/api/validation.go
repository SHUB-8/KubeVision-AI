package api

import (
	"regexp"

	"k8s.io/apimachinery/pkg/util/validation"
)

var (
	windowPattern       = regexp.MustCompile(`^[1-9][0-9]*(ms|s|m|h|d|w|y)$`)
	serviceNamePattern  = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9._-]{0,251}[a-zA-Z0-9])?$`)
	incidentRulePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)
)

func validWindow(window string) bool {
	return len(window) <= 16 && windowPattern.MatchString(window)
}

func validNamespace(namespace string) bool {
	return namespace != "" && len(validation.IsDNS1123Label(namespace)) == 0
}

func validServiceName(name string) bool {
	return name != "" && len(name) <= 253 && serviceNamePattern.MatchString(name)
}

func validPodName(pod string) bool {
	return pod != "" && len(validation.IsDNS1123Subdomain(pod)) == 0
}

func validIncidentRule(rule string) bool {
	return incidentRulePattern.MatchString(rule)
}
