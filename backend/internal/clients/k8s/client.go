package k8s

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kubevision/backend/internal/cache"
	"github.com/kubevision/backend/models"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	k8scache "k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/clientcmd"
)

// Client talks to the Kubernetes API directly via client-go. It works both
// in-cluster (ServiceAccount token) and locally (default kubeconfig rules:
// KUBECONFIG env var, ~/.kube/config).
type Client struct {
	clientset   kubernetes.Interface
	clusterName string

	// Short-TTL caches for pod, service, and rollout inventories. /services and /topology
	// list pods/services on every request (and every 15s auto-refresh); caching
	// for 12s eliminates duplicate API server list calls across concurrent views.
	podsCache    *cache.TTLSingleflight[[]models.PodInfo]
	svcCache     *cache.TTLSingleflight[serviceInventory]
	rolloutCache *cache.TTLSingleflight[rolloutSnapshot]
}

type rolloutSnapshot struct {
	deployments []appsv1.Deployment
	replicaSets []appsv1.ReplicaSet
}

// Just under the 15s auto-refresh so a scheduled refresh mostly reads cache;
// long enough that the occasional fresh List amortizes across viewers.
const podsCacheTTL = 12 * time.Second

func NewClient(clusterName string) (*Client, error) {
	config, err := rest.InClusterConfig()
	if err != nil {
		// Not running inside the cluster - fall back to kubeconfig (local dev)
		kubeconfig, kubeErr := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
			clientcmd.NewDefaultClientConfigLoadingRules(),
			&clientcmd.ConfigOverrides{},
		).ClientConfig()
		if kubeErr != nil {
			return nil, fmt.Errorf("no in-cluster config and no kubeconfig found: %w", err)
		}
		config = kubeconfig
	}

	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("failed to create kubernetes client: %w", err)
	}
	return NewClientWithClientset(clientset, clusterName), nil
}

// NewClientWithClientset constructs a Client over any kubernetes.Interface
// (e.g. client-go/kubernetes/fake in tests).
func NewClientWithClientset(clientset kubernetes.Interface, clusterName string) *Client {
	return &Client{
		clientset:    clientset,
		clusterName:  clusterName,
		podsCache:    newPodsCache(),
		svcCache:     newServiceCache(),
		rolloutCache: newRolloutCache(),
	}
}

func newPodsCache() *cache.TTLSingleflight[[]models.PodInfo] {
	return cache.NewTTLSingleflight[[]models.PodInfo](cache.Options[[]models.PodInfo]{
		Clone: slices.Clone[[]models.PodInfo, models.PodInfo],
	})
}

func newServiceCache() *cache.TTLSingleflight[serviceInventory] {
	return cache.NewTTLSingleflight[serviceInventory](cache.Options[serviceInventory]{})
}

func newRolloutCache() *cache.TTLSingleflight[rolloutSnapshot] {
	return cache.NewTTLSingleflight[rolloutSnapshot](cache.Options[rolloutSnapshot]{})
}

func (c *Client) ctx(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(parent, 15*time.Second)
}

func (c *Client) GetPods(ctx context.Context, namespace string) ([]models.PodInfo, error) {
	if c.podsCache == nil {
		c.podsCache = newPodsCache()
	}
	return c.podsCache.GetOrLoad(ctx, namespace, podsCacheTTL, func(loadCtx context.Context) ([]models.PodInfo, error) {
		listCtx, cancel := c.ctx(loadCtx)
		defer cancel()

		list, err := c.clientset.CoreV1().Pods(namespace).List(listCtx, metav1.ListOptions{})
		if err != nil {
			return nil, fmt.Errorf("failed to list pods: %w", err)
		}

		pods := make([]models.PodInfo, 0, len(list.Items))
		for i := range list.Items {
			p := &list.Items[i]
			status, ready, restarts, waitingReason, terminatedReason := extractPodHealth(p)
			images := make([]string, 0, len(p.Spec.Containers))
			for _, ctr := range p.Spec.Containers {
				if ctr.Image != "" {
					images = append(images, ctr.Image)
				}
			}
			pods = append(pods, models.PodInfo{
				Name:             p.Name,
				Namespace:        p.Namespace,
				Status:           status,
				Ready:            ready,
				Node:             p.Spec.NodeName,
				IP:               p.Status.PodIP,
				Restart:          restarts,
				Age:              p.CreationTimestamp.Format(time.RFC3339),
				WorkloadName:     ExtractWorkloadName(p),
				WaitingReason:    waitingReason,
				TerminatedReason: terminatedReason,
				Images:           images,
			})
		}
		return pods, nil
	})
}

func waitingReasonSeverity(reason string) int {
	switch reason {
	case "CrashLoopBackOff":
		return 100
	case "ImagePullBackOff", "ErrImagePull", "InvalidImageName":
		return 90
	case "CreateContainerConfigError", "CreateContainerError", "RunContainerError":
		return 80
	case "PodInitializing", "ContainerCreating":
		return 20
	case "":
		return 0
	default:
		return 50
	}
}

func terminatedReasonSeverity(reason string) int {
	switch reason {
	case "OOMKilled":
		return 100
	case "Error", "StartError", "ContainerCannotRun", "DeadlineExceeded":
		return 80
	case "Completed":
		return 10
	case "":
		return 0
	default:
		return 50
	}
}

func extractPodHealth(p *corev1.Pod) (status string, ready bool, restarts int32, waitingReason, terminatedReason string) {
	status = string(p.Status.Phase)
	ready = len(p.Status.ContainerStatuses) > 0

	pickWaiting := func(reason string) {
		if waitingReasonSeverity(reason) > waitingReasonSeverity(waitingReason) {
			waitingReason = reason
		}
	}
	pickTerminated := func(reason string) {
		if terminatedReasonSeverity(reason) > terminatedReasonSeverity(terminatedReason) {
			terminatedReason = reason
		}
	}

	for _, cs := range p.Status.InitContainerStatuses {
		restarts += cs.RestartCount
		if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" {
			pickWaiting(cs.State.Waiting.Reason)
			ready = false
		}
		if cs.State.Terminated != nil {
			if cs.State.Terminated.Reason != "" {
				pickTerminated(cs.State.Terminated.Reason)
			}
			if cs.State.Terminated.ExitCode != 0 {
				ready = false
			}
		}
		if cs.LastTerminationState.Terminated != nil && cs.LastTerminationState.Terminated.Reason != "" {
			pickTerminated(cs.LastTerminationState.Terminated.Reason)
		}
	}

	for _, cs := range p.Status.ContainerStatuses {
		restarts += cs.RestartCount
		if !cs.Ready {
			ready = false
		}
		if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" {
			pickWaiting(cs.State.Waiting.Reason)
		}
		if cs.State.Terminated != nil && cs.State.Terminated.Reason != "" {
			pickTerminated(cs.State.Terminated.Reason)
		}
		if cs.LastTerminationState.Terminated != nil && cs.LastTerminationState.Terminated.Reason != "" {
			pickTerminated(cs.LastTerminationState.Terminated.Reason)
		}
	}

	for _, cond := range p.Status.Conditions {
		if cond.Type == corev1.PodReady && cond.Status != corev1.ConditionTrue {
			ready = false
			break
		}
	}

	if p.DeletionTimestamp != nil {
		status = "Terminating"
		ready = false
	}

	return status, ready, restarts, waitingReason, terminatedReason
}

func (c *Client) GetClusterInfo(ctx context.Context) (*models.ClusterInfo, error) {
	reqCtx, cancel := c.ctx(ctx)
	defer cancel()

	version, err := c.clientset.Discovery().ServerVersion()
	if err != nil {
		return nil, fmt.Errorf("failed to get server version: %w", err)
	}

	nodes, err := c.clientset.CoreV1().Nodes().List(reqCtx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to list nodes: %w", err)
	}

	nodeName, nodeStatus := "unknown", "unknown"
	if len(nodes.Items) > 0 {
		nodeName = nodes.Items[0].Name
		nodeStatus = "Ready"
		for _, n := range nodes.Items {
			for _, cond := range n.Status.Conditions {
				if cond.Type == corev1.NodeReady && cond.Status != corev1.ConditionTrue {
					nodeStatus = "NotReady"
					break
				}
			}
		}
	}

	return &models.ClusterInfo{
		Name:    c.clusterName,
		Version: version.GitVersion,
		Node:    nodeName,
		Status:  nodeStatus,
	}, nil
}

func IsSystemNamespace(namespace string) bool {
	if raw := strings.TrimSpace(os.Getenv("SYSTEM_NAMESPACES")); raw != "" {
		for item := range strings.SplitSeq(raw, ",") {
			if strings.TrimSpace(item) == namespace {
				return true
			}
		}
		return false
	}
	switch namespace {
	case "kube-system", "kube-public", "kube-node-lease", "monitoring":
		return true
	default:
		return false
	}
}

func FilterUserNamespaces(namespaces []string, keep ...string) []string {
	keepSet := make(map[string]struct{}, len(keep))
	for _, ns := range keep {
		if ns != "" {
			keepSet[ns] = struct{}{}
		}
	}
	seen := make(map[string]struct{}, len(namespaces))
	out := make([]string, 0, len(namespaces))
	for _, ns := range namespaces {
		if ns == "" {
			continue
		}
		if IsSystemNamespace(ns) {
			if _, ok := keepSet[ns]; !ok {
				continue
			}
		}
		if _, ok := seen[ns]; ok {
			continue
		}
		seen[ns] = struct{}{}
		out = append(out, ns)
	}
	return out
}

func (c *Client) GetNamespaces(ctx context.Context) ([]string, error) {
	reqCtx, cancel := c.ctx(ctx)
	defer cancel()

	list, err := c.clientset.CoreV1().Namespaces().List(reqCtx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to list namespaces: %w", err)
	}

	names := make([]string, 0, len(list.Items))
	for _, ns := range list.Items {
		names = append(names, ns.Name)
	}
	return names, nil
}

// WatchAllWarningEvents watches Kubernetes Warning events across the whole
// cluster, optionally skipping system/observability namespaces.
func (c *Client) WatchAllWarningEvents(ctx context.Context, skipSystem bool, onWarning func(*corev1.Event)) error {
	return c.watchWarningEventScopes(ctx, []string{corev1.NamespaceAll}, func(event *corev1.Event) {
		if skipSystem && IsSystemNamespace(event.Namespace) {
			return
		}
		if onWarning != nil {
			onWarning(event)
		}
	})
}

// WatchWarningEvents persists only Warning events. Informer updates are
// delivered for repeated Kubernetes Events as their Count and last timestamp
// change, so callers must upsert from both AddFunc and UpdateFunc.
func (c *Client) WatchWarningEvents(ctx context.Context, namespaces []string, onWarning func(*corev1.Event)) error {
	unique := make([]string, 0, len(namespaces))
	seen := make(map[string]struct{}, len(namespaces))
	for _, namespace := range namespaces {
		if namespace == "" {
			continue
		}
		if _, exists := seen[namespace]; exists {
			continue
		}
		seen[namespace] = struct{}{}
		unique = append(unique, namespace)
	}
	if len(unique) == 0 {
		return fmt.Errorf("no namespaces configured for Kubernetes Event watching")
	}
	return c.watchWarningEventScopes(ctx, unique, onWarning)
}

func (c *Client) watchWarningEventScopes(ctx context.Context, scopes []string, onWarning func(*corev1.Event)) error {
	informers := make([]k8scache.SharedIndexInformer, 0, len(scopes))
	for _, scope := range scopes {
		listWatch := k8scache.NewFilteredListWatchFromClient(
			c.clientset.CoreV1().RESTClient(), "events", scope,
			func(*metav1.ListOptions) {},
		)
		informer := k8scache.NewSharedIndexInformer(listWatch, &corev1.Event{}, 0, k8scache.Indexers{})
		writeWarning := func(obj any) {
			event, ok := obj.(*corev1.Event)
			if !ok || event.Type != corev1.EventTypeWarning || onWarning == nil {
				return
			}
			onWarning(event.DeepCopy())
		}
		if _, err := informer.AddEventHandler(k8scache.ResourceEventHandlerFuncs{
			AddFunc:    writeWarning,
			UpdateFunc: func(_, newObj any) { writeWarning(newObj) },
		}); err != nil {
			return fmt.Errorf("register Kubernetes Event informer for scope %q: %w", scope, err)
		}
		informers = append(informers, informer)
	}

	for _, informer := range informers {
		go informer.RunWithContext(ctx)
	}
	cacheSyncs := make([]k8scache.InformerSynced, 0, len(informers))
	for _, informer := range informers {
		cacheSyncs = append(cacheSyncs, informer.HasSynced)
	}
	if !k8scache.WaitForCacheSync(ctx.Done(), cacheSyncs...) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("Kubernetes Event informer cache failed to sync")
	}
	slog.Info("Kubernetes Warning Event informers synchronized", "scopes", scopes)
	<-ctx.Done()
	return ctx.Err()
}

func EventRecord(event *corev1.Event) models.KubernetesEvent {
	count := event.Count
	if count < 1 {
		count = 1
	}
	first := event.FirstTimestamp.Time
	if first.IsZero() {
		first = event.EventTime.Time
	}
	if first.IsZero() {
		first = event.CreationTimestamp.Time
	}
	last := event.LastTimestamp.Time
	if event.Series != nil {
		if event.Series.Count > count {
			count = event.Series.Count
		}
		if !event.Series.LastObservedTime.IsZero() {
			last = event.Series.LastObservedTime.Time
		}
	}
	if last.IsZero() {
		last = first
	}
	uid := string(event.UID)
	if uid == "" {
		uid = "name-" + event.Namespace + "-" + event.Name
	}
	component := event.ReportingController
	if component == "" {
		component = event.Source.Component
	}
	return models.KubernetesEvent{
		UID:                uid,
		Namespace:          event.Namespace,
		Name:               event.Name,
		Type:               event.Type,
		Reason:             event.Reason,
		Message:            event.Message,
		Count:              count,
		FirstObservedAt:    first.UTC().Format(time.RFC3339Nano),
		LastObservedAt:     last.UTC().Format(time.RFC3339Nano),
		InvolvedObjectKind: event.InvolvedObject.Kind,
		InvolvedObjectName: event.InvolvedObject.Name,
		InvolvedObjectUID:  string(event.InvolvedObject.UID),
		ReportingComponent: component,
	}
}

func deploymentMatchesService(dep *appsv1.Deployment, service string) bool {
	if dep.Name == service {
		return true
	}
	if dep.Labels["app.kubernetes.io/name"] == service || dep.Labels["app"] == service {
		return true
	}
	if dep.Spec.Template.Labels["app.kubernetes.io/name"] == service || dep.Spec.Template.Labels["app"] == service {
		return true
	}
	return false
}

func replicaSetImages(rs *appsv1.ReplicaSet) []string {
	images := make([]string, 0, len(rs.Spec.Template.Spec.Containers))
	for _, ctr := range rs.Spec.Template.Spec.Containers {
		if ctr.Image != "" {
			images = append(images, ctr.Image)
		}
	}
	return images
}

func rolloutDiffSummary(oldImages, newImages []string) string {
	if len(newImages) == 0 {
		return ""
	}
	if len(oldImages) == 0 {
		return strings.Join(newImages, ", ")
	}
	var diffs []string
	for i, img := range newImages {
		if i < len(oldImages) && oldImages[i] != img {
			diffs = append(diffs, fmt.Sprintf("%s -> %s", shortImageRef(oldImages[i]), shortImageRef(img)))
		}
	}
	if len(diffs) == 0 {
		return shortImageRef(newImages[0]) + " (config/env change)"
	}
	return strings.Join(diffs, ", ")
}

func shortImageRef(img string) string {
	if slash := strings.LastIndexByte(img, '/'); slash >= 0 && slash+1 < len(img) {
		return img[slash+1:]
	}
	return img
}

// GetDeploymentRollouts inspects AppsV1 Deployments and ReplicaSets for a
// workload and returns revision rollout markers ordered newest-first.
func (c *Client) GetDeploymentRollouts(ctx context.Context, namespace, service string) ([]models.DeploymentRollout, error) {
	if c.rolloutCache == nil {
		c.rolloutCache = newRolloutCache()
	}
	snap, err := c.rolloutCache.GetOrLoad(ctx, namespace, podsCacheTTL, func(loadCtx context.Context) (rolloutSnapshot, error) {
		reqCtx, cancel := c.ctx(loadCtx)
		defer cancel()
		deps, err := c.clientset.AppsV1().Deployments(namespace).List(reqCtx, metav1.ListOptions{})
		if err != nil {
			return rolloutSnapshot{}, fmt.Errorf("failed to list deployments: %w", err)
		}
		rss, err := c.clientset.AppsV1().ReplicaSets(namespace).List(reqCtx, metav1.ListOptions{})
		if err != nil {
			return rolloutSnapshot{}, fmt.Errorf("failed to list replicasets: %w", err)
		}
		return rolloutSnapshot{deployments: deps.Items, replicaSets: rss.Items}, nil
	})
	if err != nil {
		return nil, err
	}

	matchingDeps := make(map[string]string)
	for i := range snap.deployments {
		dep := &snap.deployments[i]
		if deploymentMatchesService(dep, service) {
			matchingDeps[dep.Name] = dep.Name
		}
	}

	type revItem struct {
		rs       *appsv1.ReplicaSet
		depName  string
		revNum   int64
		revLabel string
	}
	var owned []revItem
	for i := range snap.replicaSets {
		rs := &snap.replicaSets[i]
		var ownerDep string
		for _, ref := range rs.OwnerReferences {
			if ref.Kind == "Deployment" {
				if _, ok := matchingDeps[ref.Name]; ok {
					ownerDep = ref.Name
					break
				}
			}
		}
		if ownerDep == "" {
			continue
		}
		revStr := rs.Annotations["deployment.kubernetes.io/revision"]
		revNum, _ := strconv.ParseInt(revStr, 10, 64)
		owned = append(owned, revItem{
			rs:       rs,
			depName:  ownerDep,
			revNum:   revNum,
			revLabel: cmp.Or(revStr, "1"),
		})
	}
	slices.SortFunc(owned, func(a, b revItem) int {
		if a.revNum != b.revNum {
			return cmp.Compare(a.revNum, b.revNum)
		}
		return a.rs.CreationTimestamp.Time.Compare(b.rs.CreationTimestamp.Time)
	})

	rollouts := make([]models.DeploymentRollout, 0, len(owned))
	var prevImages []string
	for _, item := range owned {
		curImages := replicaSetImages(item.rs)
		ts := ""
		if !item.rs.CreationTimestamp.IsZero() {
			ts = item.rs.CreationTimestamp.UTC().Format(time.RFC3339)
		}
		rollouts = append(rollouts, models.DeploymentRollout{
			Revision:   item.revLabel,
			Timestamp:  ts,
			Deployment: item.depName,
			OldImages:  prevImages,
			NewImages:  curImages,
			Summary:    rolloutDiffSummary(prevImages, curImages),
		})
		prevImages = curImages
	}
	slices.Reverse(rollouts)
	return rollouts, nil
}

// GetDeclaredServiceEndpoints dynamically inspects the Kubernetes Service spec for any namespace and service,
// returning declared ports and protocols without any hardcoded service names.
func (c *Client) GetDeclaredServiceEndpoints(ctx context.Context, namespace, serviceName string) ([]models.Endpoint, error) {
	reqCtx, cancel := c.ctx(ctx)
	defer cancel()

	svc, err := c.clientset.CoreV1().Services(namespace).Get(reqCtx, serviceName, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}

	var endpoints []models.Endpoint
	for _, port := range svc.Spec.Ports {
		proto := DetectProtocolFromPort(port.Name, port.AppProtocol, port.Port)
		path := fmt.Sprintf(":%d", port.Port)
		if port.Name != "" {
			path = fmt.Sprintf(":%d (%s)", port.Port, port.Name)
		}
		endpoints = append(endpoints, models.Endpoint{
			Service: serviceName,
			Path:    path,
			Method:  proto,
		})
	}
	return endpoints, nil
}

func (c *Client) GetServicePortProtocols(ctx context.Context, namespace string) (map[string]string, error) {
	inv, err := c.getServiceInventory(ctx, namespace)
	if err != nil {
		return nil, err
	}
	return cloneStringMap(inv.protocols), nil
}

func (c *Client) GetPersistentVolumeClaims(ctx context.Context, namespace string) ([]models.PVCInfo, error) {
	if c.clientset == nil {
		return nil, nil
	}
	reqCtx, cancel := c.ctx(ctx)
	defer cancel()

	list, err := c.clientset.CoreV1().PersistentVolumeClaims(namespace).List(reqCtx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to list persistent volume claims: %w", err)
	}

	pvcs := make([]models.PVCInfo, 0, len(list.Items))
	for _, item := range list.Items {
		capStr := ""
		if qty, ok := item.Status.Capacity[corev1.ResourceStorage]; ok {
			capStr = qty.String()
		} else if qty, ok := item.Spec.Resources.Requests[corev1.ResourceStorage]; ok {
			capStr = qty.String()
		}
		var modes []string
		for _, m := range item.Spec.AccessModes {
			modes = append(modes, string(m))
		}
		storageClass := ""
		if item.Spec.StorageClassName != nil {
			storageClass = *item.Spec.StorageClassName
		}
		age := time.Since(item.CreationTimestamp.Time).Round(time.Second).String()

		pvcs = append(pvcs, models.PVCInfo{
			Name:         item.Name,
			Namespace:    item.Namespace,
			Status:       string(item.Status.Phase),
			VolumeName:   item.Spec.VolumeName,
			Capacity:     capStr,
			StorageClass: storageClass,
			AccessModes:  modes,
			Age:          age,
		})
	}
	return pvcs, nil
}

// DetectProtocolFromPort evaluates appProtocol, port name, and port number
// to determine standard protocol (HTTP/1.1, HTTPS, gRPC, Redis (RESP), PostgreSQL, MySQL, Kafka, etc.)
func DetectProtocolFromPort(name string, appProtocol *string, port int32) string {
	if appProtocol != nil && *appProtocol != "" {
		appProto := strings.ToLower(*appProtocol)
		switch appProto {
		case "http":
			return "HTTP/1.1"
		case "https":
			return "HTTPS"
		case "grpc":
			return "gRPC"
		case "redis":
			return "Redis (RESP)"
		case "mysql":
			return "MySQL"
		case "postgres", "postgresql":
			return "PostgreSQL"
		case "mongo", "mongodb":
			return "MongoDB"
		case "kafka":
			return "Kafka"
		case "amqp", "rabbitmq":
			return "RabbitMQ"
		}
	}

	pName := strings.ToLower(name)
	if strings.Contains(pName, "redis") {
		return "Redis (RESP)"
	}
	if strings.Contains(pName, "grpc") {
		return "gRPC"
	}
	if strings.Contains(pName, "http") || strings.Contains(pName, "web") {
		return "HTTP/1.1"
	}
	if strings.Contains(pName, "postgres") || strings.Contains(pName, "pgsql") {
		return "PostgreSQL"
	}
	if strings.Contains(pName, "mysql") {
		return "MySQL"
	}
	if strings.Contains(pName, "mongo") {
		return "MongoDB"
	}
	if strings.Contains(pName, "kafka") {
		return "Kafka"
	}
	if strings.Contains(pName, "amqp") || strings.Contains(pName, "rabbit") {
		return "RabbitMQ"
	}
	if strings.Contains(pName, "dns") {
		return "DNS"
	}

	switch port {
	case 80, 8080, 8000, 3000, 5000, 8888:
		return "HTTP/1.1"
	case 443, 8443:
		return "HTTPS"
	case 6379, 6380, 26379:
		return "Redis (RESP)"
	case 5432, 5433:
		return "PostgreSQL"
	case 3306, 33060:
		return "MySQL"
	case 27017, 27018, 27019:
		return "MongoDB"
	case 9092, 9093, 9094:
		return "Kafka"
	case 5672, 15672:
		return "RabbitMQ"
	case 4222:
		return "NATS"
	case 9042:
		return "Cassandra"
	case 9200, 9300:
		return "Elasticsearch"
	case 11211:
		return "Memcached"
	case 50051, 50052:
		return "gRPC"
	}

	if raw := strings.TrimSpace(os.Getenv("EXTRA_GRPC_PORTS")); raw != "" {
		for item := range strings.SplitSeq(raw, ",") {
			if p, err := strconv.ParseInt(strings.TrimSpace(item), 10, 32); err == nil && p == int64(port) {
				return "gRPC"
			}
		}
	}

	return "TCP"
}

// ExtractServiceName derives the base service/workload name from a pod name.
func ExtractServiceName(podName string) string {
	parts := strings.Split(podName, "-")
	if len(parts) >= 2 {
		// If last part is numeric (e.g., StatefulSet pod "redis-cart-0"), strip only the index
		if _, err := strconv.Atoi(parts[len(parts)-1]); err == nil {
			return strings.Join(parts[:len(parts)-1], "-")
		}
	}
	if len(parts) >= 3 {
		return strings.Join(parts[:len(parts)-2], "-")
	}
	if len(parts) == 2 {
		return parts[0]
	}
	return podName
}

// ExtractWorkloadName resolves the top-level owner or app name for a pod.
func ExtractWorkloadName(pod *corev1.Pod) string {
	if pod == nil {
		return ""
	}
	if name, ok := pod.Labels["app.kubernetes.io/name"]; ok && name != "" {
		return name
	}
	if app, ok := pod.Labels["app"]; ok && app != "" {
		return app
	}
	if inst, ok := pod.Labels["app.kubernetes.io/instance"]; ok && inst != "" {
		return inst
	}

	for _, owner := range pod.OwnerReferences {
		if owner.Kind == "ReplicaSet" {
			idx := strings.LastIndex(owner.Name, "-")
			if idx > 0 {
				return owner.Name[:idx]
			}
			return owner.Name
		}
		if owner.Kind == "StatefulSet" || owner.Kind == "DaemonSet" || owner.Kind == "Job" {
			return owner.Name
		}
	}

	return ExtractServiceName(pod.Name)
}
