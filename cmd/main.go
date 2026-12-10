/*
Copyright 2026 The Arcology Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"crypto/tls"
	"flag"
	"os"
	"strings"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	arcologyv1alpha1 "github.com/skeptomai/arcology/api/v1alpha1"
	"github.com/skeptomai/arcology/internal/backend"
	"github.com/skeptomai/arcology/internal/backend/kata"
	"github.com/skeptomai/arcology/internal/backend/kubevirt"
	"github.com/skeptomai/arcology/internal/backend/plain"
	"github.com/skeptomai/arcology/internal/controller"
	"github.com/skeptomai/arcology/internal/datastore"
	etcddriver "github.com/skeptomai/arcology/internal/datastore/etcd"
	ctrlmgr "github.com/skeptomai/arcology/internal/manager"
	"github.com/skeptomai/arcology/internal/observability"
	"github.com/skeptomai/arcology/internal/pki"
	// +kubebuilder:scaffold:imports
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))

	utilruntime.Must(arcologyv1alpha1.AddToScheme(scheme))
	// +kubebuilder:scaffold:scheme
}

// nolint:gocyclo
func main() {
	var metricsAddr string
	var metricsCertPath, metricsCertName, metricsCertKey string
	var webhookCertPath, webhookCertName, webhookCertKey string
	var webhookPort int
	var enableLeaderElection bool
	var maxConcurrent int
	var backupURL, backupTokenFile, openbaoAddr, openbaoMount, openbaoTokenFile, openbaoCAFile string
	var kubeQPS float64
	var kubeBurst int
	var imageRegistry string
	var probeAddr string
	var secureMetrics bool
	var enableHTTP2 bool
	var tlsOpts []func(*tls.Config)
	flag.StringVar(&metricsAddr, "metrics-bind-address", "0", "The address the metrics endpoint binds to. "+
		"Use :8443 for HTTPS or :8080 for HTTP, or leave as 0 to disable the metrics service.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.StringVar(&imageRegistry, "image-registry", "", "Registry for the control plane component images "+
		"(default registry.k8s.io); set to a pull-through mirror.")
	flag.IntVar(&maxConcurrent, "max-concurrent-reconciles", ctrlmgr.DefaultMaxConcurrentReconciles,
		"Maximum concurrent reconciles per controller (each object is still reconciled one at a time).")
	flag.StringVar(&backupURL, "backup-store-url", "",
		"URL of the backup store (cmd/backupstore) for per-tenant backups; empty keeps them in memory (lost on restart).")
	flag.StringVar(&backupTokenFile, "backup-store-token-file", "", "File holding the backup store's bearer token.")
	flag.StringVar(&openbaoAddr, "openbao-addr", "",
		"OpenBao address for the root-material backup (CAs and service-account keys); empty disables it.")
	flag.StringVar(&openbaoMount, "openbao-mount", "arcology", "OpenBao kv-v2 mount for the root-material backup.")
	flag.StringVar(&openbaoTokenFile, "openbao-token-file", "", "File holding the OpenBao token (read on every export).")
	flag.StringVar(&openbaoCAFile, "openbao-ca-file", "",
		"CA that signed OpenBao's serving certificate (default: system roots).")
	flag.Float64Var(&kubeQPS, "kube-api-qps", 50, "Client-side rate limit (queries per second) of the API client.")
	flag.IntVar(&kubeBurst, "kube-api-burst", 100, "Client-side burst of the manager's API server client.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.BoolVar(&secureMetrics, "metrics-secure", true,
		"If set, the metrics endpoint is served securely via HTTPS. Use --metrics-secure=false to use HTTP instead.")
	flag.StringVar(&webhookCertPath, "webhook-cert-path", "", "The directory that contains the webhook certificate.")
	flag.StringVar(&webhookCertName, "webhook-cert-name", "tls.crt", "The name of the webhook certificate file.")
	flag.StringVar(&webhookCertKey, "webhook-cert-key", "tls.key", "The name of the webhook key file.")
	flag.IntVar(&webhookPort, "webhook-port", 9443, "Port the webhook server listens on. "+
		"Defaults to 9443. Set -1 to disable the webhook server.")
	flag.StringVar(&metricsCertPath, "metrics-cert-path", "",
		"The directory that contains the metrics server certificate.")
	flag.StringVar(&metricsCertName, "metrics-cert-name", "tls.crt", "The name of the metrics server certificate file.")
	flag.StringVar(&metricsCertKey, "metrics-cert-key", "tls.key", "The name of the metrics server key file.")
	flag.BoolVar(&enableHTTP2, "enable-http2", false,
		"If set, HTTP/2 will be enabled for the metrics and webhook servers")
	opts := zap.Options{
		Development: true,
	}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	// if the enable-http2 flag is false (the default), http/2 should be disabled
	// due to its vulnerabilities. More specifically, disabling http/2 will
	// prevent from being vulnerable to the HTTP/2 Stream Cancellation and
	// Rapid Reset CVEs. For more information see:
	// - https://github.com/advisories/GHSA-qppj-fm5r-hxr3
	// - https://github.com/advisories/GHSA-4374-p667-p6c8
	disableHTTP2 := func(c *tls.Config) {
		setupLog.Info("Disabling HTTP/2")
		c.NextProtos = []string{"http/1.1"}
	}

	if !enableHTTP2 {
		tlsOpts = append(tlsOpts, disableHTTP2)
	}

	// Initial webhook TLS options
	webhookTLSOpts := tlsOpts
	webhookServerOptions := webhook.Options{
		TLSOpts: webhookTLSOpts,
		Port:    webhookPort,
	}

	if len(webhookCertPath) > 0 {
		setupLog.Info("Initializing webhook certificate watcher using provided certificates",
			"webhook-cert-path", webhookCertPath, "webhook-cert-name", webhookCertName, "webhook-cert-key", webhookCertKey)

		webhookServerOptions.CertDir = webhookCertPath
		webhookServerOptions.CertName = webhookCertName
		webhookServerOptions.KeyName = webhookCertKey
	}

	webhookServer := webhook.NewServer(webhookServerOptions)

	// Metrics endpoint is enabled in 'config/default/kustomization.yaml'. The Metrics options configure the server.
	// More info:
	// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.25.0/pkg/metrics/server
	// - https://book.kubebuilder.io/reference/metrics.html
	metricsServerOptions := metricsserver.Options{
		BindAddress:   metricsAddr,
		SecureServing: secureMetrics,
		TLSOpts:       tlsOpts,
	}

	if secureMetrics {
		// FilterProvider is used to protect the metrics endpoint with authn/authz.
		// These configurations ensure that only authorized users and service accounts
		// can access the metrics endpoint. The RBAC are configured in 'config/rbac/kustomization.yaml'. More info:
		// https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.25.0/pkg/metrics/filters#WithAuthenticationAndAuthorization
		metricsServerOptions.FilterProvider = filters.WithAuthenticationAndAuthorization
	}

	// If the certificate is not specified, controller-runtime will automatically
	// generate self-signed certificates for the metrics server. While convenient for development and testing,
	// this setup is not recommended for production.
	//
	// TODO(user): If you enable certManager, uncomment the following lines:
	// - [METRICS-WITH-CERTS] at config/default/kustomization.yaml to generate and use certificates
	// managed by cert-manager for the metrics server.
	// - [PROMETHEUS-WITH-CERTS] at config/prometheus/kustomization.yaml for TLS certification.
	if len(metricsCertPath) > 0 {
		setupLog.Info("Initializing metrics certificate watcher using provided certificates",
			"metrics-cert-path", metricsCertPath, "metrics-cert-name", metricsCertName, "metrics-cert-key", metricsCertKey)

		metricsServerOptions.CertDir = metricsCertPath
		metricsServerOptions.CertName = metricsCertName
		metricsServerOptions.KeyName = metricsCertKey
	}

	observability.Register()

	restCfg := ctrl.GetConfigOrDie()
	// Explicit client limits, so a cold start of many control planes is bounded and measurable.
	restCfg.QPS, restCfg.Burst = float32(kubeQPS), kubeBurst
	mgr, err := ctrl.NewManager(restCfg, ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsServerOptions,
		WebhookServer:          webhookServer,
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "f19ffbe2.skeptomai.com",
		// LeaderElectionReleaseOnCancel defines if the leader should step down voluntarily
		// when the Manager ends. This requires the binary to immediately end when the
		// Manager is stopped, otherwise, this setting is unsafe. Setting this significantly
		// speeds up voluntary leader transitions as the new leader don't have to wait
		// LeaseDuration time first.
		//
		// In the default scaffold provided, the program ends immediately after
		// the manager stops, so would be fine to enable this option. However,
		// if you are doing or is intended to do any operation such as perform cleanups
		// after the manager stops then its usage might be unsafe.
		LeaderElectionReleaseOnCancel: true,
	})
	if err != nil {
		setupLog.Error(err, "Failed to start manager")
		os.Exit(1)
	}

	// While this replica leads, it labels its own pod so a Service can point an external Prometheus at the
	// leader (docs/runbooks/monitoring.md).
	labeler := &observability.LeaderLabeler{
		Client: mgr.GetClient(), Namespace: os.Getenv("POD_NAMESPACE"), Pod: os.Getenv("POD_NAME"),
	}
	if err := mgr.Add(labeler); err != nil {
		setupLog.Error(err, "Failed to add the leader labeler")
		os.Exit(1)
	}

	// Drivers by pool type. Per-tenant backups go to memory until durable storage exists (M13).
	var backups datastore.BackupStore = &datastore.MemoryBackupStore{}
	if backupURL != "" {
		tok, err := os.ReadFile(backupTokenFile)
		if err != nil || strings.TrimSpace(string(tok)) == "" {
			setupLog.Error(err, "Cannot read the backup store token", "file", backupTokenFile)
			os.Exit(1)
		}
		backups = &datastore.HTTPBackupStore{
			BaseURL: strings.TrimRight(backupURL, "/"), Token: strings.TrimSpace(string(tok)),
		}
		setupLog.Info("Tenant backups go to the backup store", "url", backupURL)
	} else {
		setupLog.Info("No backup store configured: tenant backups are kept in memory and lost on restart")
	}
	var exporter pki.RootMaterialExporter
	if openbaoAddr != "" {
		exporter = &pki.OpenBaoExporter{
			Addr: openbaoAddr, Mount: openbaoMount, TokenFile: openbaoTokenFile, CAFile: openbaoCAFile,
		}
		setupLog.Info("Root material is backed up to OpenBao", "addr", openbaoAddr, "mount", openbaoMount)
	} else {
		setupLog.Info("No OpenBao configured: root material (CAs, service-account keys) is NOT backed up outside the cluster")
	}
	drivers := map[arcologyv1alpha1.DataStoreType]datastore.Provisioner{
		arcologyv1alpha1.DataStoreTypeEtcd: &etcddriver.Driver{
			Client: mgr.GetClient(), Scheme: mgr.GetScheme(), Backups: backups,
		},
	}
	backends := map[arcologyv1alpha1.Backend]backend.Backend{
		arcologyv1alpha1.BackendPlain:    &plain.Backend{Client: mgr.GetClient(), Scheme: mgr.GetScheme()},
		arcologyv1alpha1.BackendKata:     kata.New(mgr.GetClient(), mgr.GetScheme()),
		arcologyv1alpha1.BackendKubeVirt: &kubevirt.Backend{Client: mgr.GetClient(), Scheme: mgr.GetScheme()},
	}
	if err := (&controller.VirtualizedControlPlaneReconciler{
		Client:    mgr.GetClient(),
		Scheme:    mgr.GetScheme(),
		Backends:  backends,
		Registry:  imageRegistry,
		Exporter:  exporter,
		Drivers:   drivers,
		APIReader: mgr.GetAPIReader(),
		Options:   ctrlmgr.ControllerOptions(maxConcurrent),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "virtualizedcontrolplane")
		os.Exit(1)
	}
	if err := (&controller.VirtualizedControlPlaneDataStoreReconciler{
		Client:    mgr.GetClient(),
		Scheme:    mgr.GetScheme(),
		Drivers:   drivers,
		APIReader: mgr.GetAPIReader(),
		Options:   ctrlmgr.ControllerOptions(maxConcurrent),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "virtualizedcontrolplanedatastore")
		os.Exit(1)
	}
	// +kubebuilder:scaffold:builder

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "Failed to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "Failed to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("Starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "Failed to run manager")
		os.Exit(1)
	}
}
