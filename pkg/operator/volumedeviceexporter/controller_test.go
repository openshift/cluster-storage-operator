package volumedeviceexporter

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	operatorapi "github.com/openshift/api/operator/v1"
	"github.com/openshift/cluster-storage-operator/assets"
	"github.com/openshift/cluster-storage-operator/pkg/csoclients"
	"github.com/openshift/library-go/pkg/operator/events"
	monitoringv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/yaml"
)

func TestNewControllers(t *testing.T) {
	clients := csoclients.NewFakeClients(&csoclients.FakeTestObjects{})
	recorder := events.NewInMemoryRecorder("test", clocktesting.NewFakePassiveClock(time.Now()))

	var got []string
	for _, c := range NewControllers(clients, recorder) {
		got = append(got, c.Name())
	}
	want := []string{
		"VolumeDeviceExporterStaticResources-StaticResources",
		"CSIVolumeDeviceExporterClientCA-ResourceSync",
		daemonSetControllerName,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("controllers = %v, want %v", got, want)
	}
}

func TestLogLevelToExporter(t *testing.T) {
	for _, tc := range []struct {
		name     string
		logLevel operatorapi.LogLevel
		want     string
	}{
		{name: "empty", logLevel: "", want: "info"},
		{name: "Normal", logLevel: operatorapi.Normal, want: "info"},
		{name: "Debug", logLevel: operatorapi.Debug, want: "debug"},
		{name: "Trace", logLevel: operatorapi.Trace, want: "debug"},
		{name: "TraceAll", logLevel: operatorapi.TraceAll, want: "debug"},
		{name: "unknown", logLevel: operatorapi.LogLevel("bogus"), want: "info"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := logLevelToExporter(tc.logLevel); got != tc.want {
				t.Fatalf("logLevelToExporter(%q) = %q, want %q", tc.logLevel, got, tc.want)
			}
		})
	}
}

func TestApplyDaemonSetTLS(t *testing.T) {
	for _, tc := range []struct {
		name           string
		observedConfig string
		wantTLSArgs    []string
		wantError      bool
	}{
		{
			name:           "without TLS groups",
			observedConfig: `{"targetcsiconfig":{"servingInfo":{"minTLSVersion":"VersionTLS12","cipherSuites":["TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256"]}}}`,
			wantTLSArgs: []string{
				"--tls-min-version=VersionTLS12",
				"--tls-cipher-suites=TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256",
			},
		},
		{
			name:           "with TLS groups",
			observedConfig: `{"targetcsiconfig":{"servingInfo":{"minTLSVersion":"VersionTLS12","cipherSuites":["TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256"],"curvePreferences":["secp256r1"]}}}`,
			wantTLSArgs: []string{
				"--tls-min-version=VersionTLS12",
				"--tls-cipher-suites=TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256",
				"--tls-curve-preferences=23",
			},
		},
		{
			name:           "TLS 1.3 with empty cipher suites",
			observedConfig: `{"targetcsiconfig":{"servingInfo":{"minTLSVersion":"VersionTLS13","cipherSuites":[]}}}`,
			wantTLSArgs:    []string{"--tls-min-version=VersionTLS13"},
		},
		{name: "not yet observed", wantError: true},
		{name: "missing TLS config", observedConfig: `{}`, wantError: true},
		{name: "malformed config", observedConfig: `{`, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clients := csoclients.NewFakeClients(&csoclients.FakeTestObjects{})
			c := &controller{
				clients:  clients,
				recorder: events.NewInMemoryRecorder("test", clocktesting.NewFakePassiveClock(time.Now())),
			}
			spec := &operatorapi.OperatorSpec{ObservedConfig: runtime.RawExtension{Raw: []byte(tc.observedConfig)}}
			daemonSet, err := c.applyDaemonSet(context.Background(), spec, &operatorapi.OperatorStatus{})
			if tc.wantError {
				if err == nil {
					t.Fatal("expected TLS configuration error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if daemonSet.Spec.Template.Spec.PriorityClassName != "system-cluster-critical" {
				t.Errorf("priority class = %q, want system-cluster-critical", daemonSet.Spec.Template.Spec.PriorityClassName)
			}
			if _, exists := daemonSet.Spec.Template.Labels["priorityClassName"]; exists {
				t.Error("priorityClassName must be a pod spec field, not a label")
			}
			if got := daemonSet.Spec.Template.Annotations["target.workload.openshift.io/management"]; got != `{"effect": "PreferredDuringScheduling"}` {
				t.Errorf("management workload annotation = %q", got)
			}
			foundClientCAVolume := false
			for _, volume := range daemonSet.Spec.Template.Spec.Volumes {
				if volume.Name == "client-ca" {
					foundClientCAVolume = true
					if volume.ConfigMap == nil || volume.ConfigMap.Name != clientCAConfigMapName {
						t.Fatalf("client CA volume must reference %s: %#v", clientCAConfigMapName, volume)
					}
					if len(volume.ConfigMap.Items) != 1 || volume.ConfigMap.Items[0].Key != clientCAConfigMapKey || volume.ConfigMap.Items[0].Path != "client-ca.crt" {
						t.Errorf("unexpected client CA volume items: %v", volume.ConfigMap.Items)
					}
				}
			}
			if !foundClientCAVolume {
				t.Fatal("missing client CA volume")
			}
			for _, container := range daemonSet.Spec.Template.Spec.Containers {
				wantClientCA := container.Name == "kube-rbac-proxy"
				foundClientCAMount := false
				for _, mount := range container.VolumeMounts {
					if mount.Name == "client-ca" {
						foundClientCAMount = true
						if mount.MountPath != "/etc/tls/client" || !mount.ReadOnly || mount.SubPath != "" || mount.SubPathExpr != "" {
							t.Errorf("client CA must be mounted read-only as a directory for rotation: %#v", mount)
						}
					}
				}
				if foundClientCAMount != wantClientCA {
					t.Errorf("%s client CA mount present = %t, want %t", container.Name, foundClientCAMount, wantClientCA)
				}
				foundClientCAArg := false
				var tlsArgs []string
				for _, arg := range container.Args {
					if strings.HasPrefix(arg, "--client-ca-file") {
						foundClientCAArg = true
						if arg != "--client-ca-file=/etc/tls/client/client-ca.crt" {
							t.Errorf("unexpected client CA argument: %s", arg)
						}
					}
					if strings.Contains(arg, "${TLS_") || strings.Contains(arg, "${DEVICE_EXPORTER_LOG_LEVEL}") {
						t.Fatalf("unresolved placeholder in %s: %s", container.Name, arg)
					}
					if strings.HasPrefix(arg, "--tls-") && !strings.HasPrefix(arg, "--tls-cert-") && !strings.HasPrefix(arg, "--tls-private-key-") {
						tlsArgs = append(tlsArgs, arg)
					}
				}
				if foundClientCAArg != wantClientCA {
					t.Errorf("%s client CA argument present = %t, want %t", container.Name, foundClientCAArg, wantClientCA)
				}
				var want []string
				if container.Name == "kube-rbac-proxy" {
					want = tc.wantTLSArgs
				}
				if !reflect.DeepEqual(tlsArgs, want) {
					t.Errorf("%s TLS arguments = %v, want %v", container.Name, tlsArgs, want)
				}
			}
		})
	}
}

func TestApplyDaemonSetLogLevel(t *testing.T) {
	observedConfig := `{"targetcsiconfig":{"servingInfo":{"minTLSVersion":"VersionTLS12","cipherSuites":["TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256"]}}}`
	for _, tc := range []struct {
		name     string
		logLevel operatorapi.LogLevel
		wantArg  string
	}{
		{name: "default", logLevel: "", wantArg: "--log-level=info"},
		{name: "Normal", logLevel: operatorapi.Normal, wantArg: "--log-level=info"},
		{name: "Debug", logLevel: operatorapi.Debug, wantArg: "--log-level=debug"},
		{name: "Trace", logLevel: operatorapi.Trace, wantArg: "--log-level=debug"},
		{name: "TraceAll", logLevel: operatorapi.TraceAll, wantArg: "--log-level=debug"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clients := csoclients.NewFakeClients(&csoclients.FakeTestObjects{})
			c := &controller{
				clients:  clients,
				recorder: events.NewInMemoryRecorder("test", clocktesting.NewFakePassiveClock(time.Now())),
			}
			spec := &operatorapi.OperatorSpec{
				LogLevel:       tc.logLevel,
				ObservedConfig: runtime.RawExtension{Raw: []byte(observedConfig)},
			}
			daemonSet, err := c.applyDaemonSet(context.Background(), spec, &operatorapi.OperatorStatus{})
			if err != nil {
				t.Fatal(err)
			}
			if got := exporterLogLevelArg(t, daemonSet); got != tc.wantArg {
				t.Fatalf("exporter log-level arg = %q, want %q", got, tc.wantArg)
			}
		})
	}
}

func exporterLogLevelArg(t *testing.T, daemonSet *appsv1.DaemonSet) string {
	t.Helper()
	for _, container := range daemonSet.Spec.Template.Spec.Containers {
		if container.Name != "exporter" {
			continue
		}
		for _, arg := range container.Args {
			if strings.Contains(arg, "${DEVICE_EXPORTER_LOG_LEVEL}") {
				t.Fatalf("unresolved log level placeholder: %s", arg)
			}
			if strings.HasPrefix(arg, "--log-level=") {
				return arg
			}
		}
	}
	t.Fatal("exporter container missing --log-level argument")
	return ""
}

// The exporter is reconciled on every cluster CSO manages, so these
// DaemonSet fields are what keep it on supported nodes.
func TestApplyDaemonSetSchedulingConstraints(t *testing.T) {
	clients := csoclients.NewFakeClients(&csoclients.FakeTestObjects{})
	c := &controller{
		clients:  clients,
		recorder: events.NewInMemoryRecorder("test", clocktesting.NewFakePassiveClock(time.Now())),
	}
	spec := &operatorapi.OperatorSpec{
		ObservedConfig: runtime.RawExtension{Raw: []byte(`{"targetcsiconfig":{"servingInfo":{"minTLSVersion":"VersionTLS12","cipherSuites":["TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256"]}}}`)},
	}
	daemonSet, err := c.applyDaemonSet(context.Background(), spec, &operatorapi.OperatorStatus{})
	if err != nil {
		t.Fatal(err)
	}
	podSpec := daemonSet.Spec.Template.Spec

	if got := podSpec.NodeSelector["kubernetes.io/os"]; got != "linux" {
		t.Errorf("kubernetes.io/os node selector = %q, want linux", got)
	}

	if podSpec.Affinity == nil || podSpec.Affinity.NodeAffinity == nil ||
		podSpec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil {
		t.Fatal("missing required node affinity")
	}
	terms := podSpec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms
	if len(terms) == 0 {
		t.Fatal("required node affinity has no node selector terms")
	}
	excludeArbiter := corev1.NodeSelectorRequirement{Key: "node-role.kubernetes.io/arbiter", Operator: corev1.NodeSelectorOpDoesNotExist}
	for i, term := range terms {
		// Terms are ORed, so every term must exclude arbiter nodes.
		if !slices.ContainsFunc(term.MatchExpressions, func(r corev1.NodeSelectorRequirement) bool {
			return reflect.DeepEqual(r, excludeArbiter)
		}) {
			t.Errorf("node selector term %d does not exclude arbiter nodes: %v", i, term.MatchExpressions)
		}
	}

	if !slices.Contains(podSpec.Tolerations, corev1.Toleration{Operator: corev1.TolerationOpExists}) {
		t.Errorf("tolerations must tolerate all taints: %v", podSpec.Tolerations)
	}

	rollingUpdate := daemonSet.Spec.UpdateStrategy.RollingUpdate
	if rollingUpdate == nil || rollingUpdate.MaxUnavailable == nil || rollingUpdate.MaxUnavailable.String() != "33%" {
		t.Errorf("rolling update maxUnavailable must be 33%%: %v", rollingUpdate)
	}
}

func TestServiceMonitorClientCertificateAuthentication(t *testing.T) {
	data, err := assets.ReadFile("volumedeviceexporter/07_servicemonitor.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var monitor monitoringv1.ServiceMonitor
	if err := yaml.UnmarshalStrict(data, &monitor); err != nil {
		t.Fatal(err)
	}
	if len(monitor.Spec.Endpoints) != 1 {
		t.Fatalf("endpoints = %d, want 1", len(monitor.Spec.Endpoints))
	}
	endpoint := monitor.Spec.Endpoints[0]
	if endpoint.BearerTokenFile != "" || endpoint.Authorization != nil || endpoint.BearerTokenSecret != nil {
		t.Error("scraping must use client certificate authentication, not bearer tokens")
	}
	if endpoint.Scheme == nil || *endpoint.Scheme != "https" || endpoint.TLSConfig == nil {
		t.Fatal("scraping must use HTTPS with TLS configuration")
	}
	tls := endpoint.TLSConfig
	if monitor.Spec.ScrapeClassName == nil || *monitor.Spec.ScrapeClassName != "tls-client-certificate-auth" {
		t.Fatalf("scraping must use the monitoring client certificate scrape class: %v", monitor.Spec.ScrapeClassName)
	}
	if tls.CertFile != "" || tls.KeyFile != "" || tls.CAFile != "" {
		t.Errorf("certificate paths must be inherited from the scrape class: %#v", tls)
	}
	if tls.ServerName == nil || *tls.ServerName != "csi-volume-device-exporter.openshift-cluster-storage-operator.svc" {
		t.Errorf("unexpected server verification configuration: %#v", tls)
	}
}

func TestUpdateStatusDoesNotReportPodReadiness(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status appsv1.DaemonSetStatus
	}{
		{
			name:   "initial deployment or upgrade",
			status: appsv1.DaemonSetStatus{DesiredNumberScheduled: 1},
		},
		{
			name: "available",
			status: appsv1.DaemonSetStatus{
				ObservedGeneration:     1,
				DesiredNumberScheduled: 1,
				UpdatedNumberScheduled: 1,
				NumberAvailable:        1,
			},
		},
		{
			name: "node added",
			status: appsv1.DaemonSetStatus{
				ObservedGeneration: 1, DesiredNumberScheduled: 2,
				UpdatedNumberScheduled: 1, NumberAvailable: 1, NumberUnavailable: 1,
			},
		},
		{
			name: "node rebooted",
			status: appsv1.DaemonSetStatus{
				ObservedGeneration: 1, DesiredNumberScheduled: 1,
				UpdatedNumberScheduled: 1, NumberUnavailable: 1,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clients := csoclients.NewFakeClients(&csoclients.FakeTestObjects{})
			c := &controller{operatorClient: clients.OperatorClient}
			daemonSet := &appsv1.DaemonSet{
				ObjectMeta: metav1.ObjectMeta{
					Name: "csi-volume-device-exporter", Namespace: csoclients.OperatorNamespace, Generation: 1,
				},
				Status: tc.status,
			}
			if err := c.updateStatus(context.Background(), daemonSet); err != nil {
				t.Fatal(err)
			}
			_, status, _, err := clients.OperatorClient.GetOperatorState()
			if err != nil {
				t.Fatal(err)
			}
			if len(status.Conditions) != 0 {
				t.Errorf("pod readiness must not affect operator conditions: %v", status.Conditions)
			}
			wantGenerations := []operatorapi.GenerationStatus{{
				Group: "apps", Resource: "daemonsets", Namespace: daemonSet.Namespace,
				Name: daemonSet.Name, LastGeneration: daemonSet.Generation,
			}}
			if !reflect.DeepEqual(status.Generations, wantGenerations) {
				t.Errorf("generations = %v, want %v", status.Generations, wantGenerations)
			}
		})
	}
}
