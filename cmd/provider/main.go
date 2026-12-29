/*
Copyright 2023 The Crossplane Authors.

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
	"context"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/alecthomas/kingpin/v2"
	xpcontroller "github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/ratelimiter"
	"github.com/rossigee/provider-plausible/apis"
	custompropertyv1beta1 "github.com/rossigee/provider-plausible/apis/customproperty/v1beta1"
	goalv1beta1 "github.com/rossigee/provider-plausible/apis/goal/v1beta1"
	guestv1beta1 "github.com/rossigee/provider-plausible/apis/guest/v1beta1"
	sharedlinkv1beta1 "github.com/rossigee/provider-plausible/apis/sharedlink/v1beta1"
	sitev1beta1 "github.com/rossigee/provider-plausible/apis/site/v1beta1"
	teamv1beta1 "github.com/rossigee/provider-plausible/apis/team/v1beta1"
	plausiblecontroller "github.com/rossigee/provider-plausible/internal/controller"
	"github.com/rossigee/provider-plausible/internal/features"
	"github.com/rossigee/provider-plausible/internal/tracing"
	"github.com/rossigee/provider-plausible/internal/version"
	apimachineryruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
	metricserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/crossplane/crossplane-runtime/v2/pkg/statemetrics"
)

func main() {
	var (
		app                      = kingpin.New(filepath.Base(os.Args[0]), "Plausible support for Crossplane.").DefaultEnvars()
		debug                    = app.Flag("debug", "Run with debug logging.").Short('d').Bool()
		leaderElection           = app.Flag("leader-election", "Use leader election for the controller manager.").Short('l').Default("false").OverrideDefaultFromEnvar("LEADER_ELECTION").Bool()
		leaderElectionNS         = app.Flag("leader-election-namespace", "Namespace to use for leader election.").Default("crossplane-system").OverrideDefaultFromEnvar("LEADER_ELECTION_NAMESPACE").String()
		pollInterval             = app.Flag("poll", "How often individual resources will be checked for drift from the desired state").Short('p').Default("1m").Duration()
		maxReconcileRate         = app.Flag("max-reconcile-rate", "The global maximum rate per second at which resources may checked for drift from the desired state.").Default("10").Int()
		syncPeriod               = app.Flag("sync", "How often all resources will be double-checked for drift from the desired state.").Short('s').Default("1h").Duration()
		enableManagementPolicies = app.Flag("enable-management-policies", "Enable support for management policies.").Default("true").OverrideDefaultFromEnvar("ENABLE_MANAGEMENT_POLICIES").Bool()
		pollStateMetricInterval  = app.Flag("poll-state-metric", "State metric recording interval").Default("5s").Duration()
		metricsBindAddress       = app.Flag("metrics-bind-address", "The address the metrics endpoint binds to.").Default(":8080").String()
	)

	kingpin.MustParse(app.Parse(os.Args[1:]))

	zl := zap.New(zap.UseDevMode(*debug))
	log := logging.NewLogrLogger(zl.WithName("provider-plausible"))

	shutdownTracing := tracing.Init("provider-plausible")
	defer shutdownTracing(context.Background())

	// Always set the controller-runtime logger to prevent logging errors
	ctrl.SetLogger(zl)

	// Log startup information with build and configuration details
	log.Info("Provider starting up",
		"provider", "provider-plausible",
		"version", version.Version,
		"go-version", runtime.Version(),
		"platform", runtime.GOOS+"/"+runtime.GOARCH,
		"sync-period", syncPeriod.String(),
		"poll-interval", pollInterval.String(),
		"max-reconcile-rate", *maxReconcileRate,
		"leader-election", *leaderElection,
		"leader-election-namespace", *leaderElectionNS,
		"management-policies", *enableManagementPolicies,
		"debug-mode", *debug)

	log.Debug("Detailed startup configuration",
		"sync-period", syncPeriod.String(),
		"poll-interval", pollInterval.String(),
		"max-reconcile-rate", *maxReconcileRate)

	s := apimachineryruntime.NewScheme()
	if err := scheme.AddToScheme(s); err != nil {
		kingpin.FatalIfError(err, "Cannot add k8s types to scheme")
	}
	if err := apis.AddToScheme(s); err != nil {
		kingpin.FatalIfError(err, "Cannot add Plausible APIs to scheme")
	}

	cfg, err := ctrl.GetConfig()
	if err != nil {
		kingpin.FatalIfError(err, "Cannot get API server rest config")
	}

	mgr, err := ctrl.NewManager(ratelimiter.LimitRESTConfig(cfg, *maxReconcileRate), ctrl.Options{
		Cache: cache.Options{
			SyncPeriod: syncPeriod,
		},
		Scheme:                     s,
		LeaderElection:             *leaderElection,
		LeaderElectionID:           "crossplane-leader-election-provider-plausible",
		LeaderElectionNamespace:    *leaderElectionNS,
		LeaderElectionResourceLock: "leases",
		LeaseDuration:              func() *time.Duration { d := 60 * time.Second; return &d }(),
		RenewDeadline:              func() *time.Duration { d := 50 * time.Second; return &d }(),
		Metrics: metricserver.Options{
			BindAddress: *metricsBindAddress,
		},
	})
	if err != nil {
		kingpin.FatalIfError(err, "Cannot create controller manager")
	}

	mrStateMetrics := statemetrics.NewMRStateMetrics()
	metrics.Registry.MustRegister(mrStateMetrics)

	mo := xpcontroller.MetricOptions{
		PollStateMetricInterval: *pollStateMetricInterval,
		MRStateMetrics:          mrStateMetrics,
	}

	o := xpcontroller.Options{
		Logger:                  log,
		MaxConcurrentReconciles: *maxReconcileRate,
		PollInterval:            *pollInterval,
		GlobalRateLimiter:       ratelimiter.NewGlobal(*maxReconcileRate),
		Features:                &feature.Flags{},
		MetricOptions:           &mo,
	}

	if *enableManagementPolicies {
		o.Features.Enable(features.EnableAlphaManagementPolicies)
		log.Info("Alpha feature enabled", "flag", features.EnableAlphaManagementPolicies)
	}

	if err := plausiblecontroller.Setup(mgr, o); err != nil {
		kingpin.FatalIfError(err, "Cannot setup Plausible controllers")
	}

	kingpin.FatalIfError(mgr.Add(statemetrics.NewMRStateRecorder(mgr.GetClient(), o.Logger, o.MetricOptions.MRStateMetrics, &sitev1beta1.SiteList{}, o.MetricOptions.PollStateMetricInterval)), "Cannot register state metrics for Site")
	kingpin.FatalIfError(mgr.Add(statemetrics.NewMRStateRecorder(mgr.GetClient(), o.Logger, o.MetricOptions.MRStateMetrics, &goalv1beta1.GoalList{}, o.MetricOptions.PollStateMetricInterval)), "Cannot register state metrics for Goal")
	kingpin.FatalIfError(mgr.Add(statemetrics.NewMRStateRecorder(mgr.GetClient(), o.Logger, o.MetricOptions.MRStateMetrics, &custompropertyv1beta1.CustomPropertyList{}, o.MetricOptions.PollStateMetricInterval)), "Cannot register state metrics for CustomProperty")
	kingpin.FatalIfError(mgr.Add(statemetrics.NewMRStateRecorder(mgr.GetClient(), o.Logger, o.MetricOptions.MRStateMetrics, &guestv1beta1.GuestList{}, o.MetricOptions.PollStateMetricInterval)), "Cannot register state metrics for Guest")
	kingpin.FatalIfError(mgr.Add(statemetrics.NewMRStateRecorder(mgr.GetClient(), o.Logger, o.MetricOptions.MRStateMetrics, &sharedlinkv1beta1.SharedLinkList{}, o.MetricOptions.PollStateMetricInterval)), "Cannot register state metrics for SharedLink")
	kingpin.FatalIfError(mgr.Add(statemetrics.NewMRStateRecorder(mgr.GetClient(), o.Logger, o.MetricOptions.MRStateMetrics, &teamv1beta1.TeamList{}, o.MetricOptions.PollStateMetricInterval)), "Cannot register state metrics for Team")

	kingpin.FatalIfError(mgr.AddHealthzCheck("healthz", healthz.Ping), "Cannot add health check")
	kingpin.FatalIfError(mgr.AddReadyzCheck("readyz", healthz.Ping), "Cannot add ready check")

	kingpin.FatalIfError(mgr.Start(ctrl.SetupSignalHandler()), "Cannot start controller manager")
}
