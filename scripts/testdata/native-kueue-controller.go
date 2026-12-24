// Test-only runner for the actual upstream Kueue v0.21.0 job, core and
// scheduler controllers. Build this file in its pinned upstream module with
// -mod=vendor; it is not a CCP dependency or deployed application.
package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	config "sigs.k8s.io/kueue/apis/config/v1beta2"
	kueuealpha "sigs.k8s.io/kueue/apis/kueue/v1alpha1"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"
	qcache "sigs.k8s.io/kueue/pkg/cache/queue"
	schdcache "sigs.k8s.io/kueue/pkg/cache/scheduler"
	"sigs.k8s.io/kueue/pkg/constants"
	"sigs.k8s.io/kueue/pkg/controller/concurrentadmission"
	"sigs.k8s.io/kueue/pkg/controller/core"
	"sigs.k8s.io/kueue/pkg/controller/core/indexer"
	"sigs.k8s.io/kueue/pkg/controller/jobframework"
	"sigs.k8s.io/kueue/pkg/controller/jobs/job"
	"sigs.k8s.io/kueue/pkg/features"
	"sigs.k8s.io/kueue/pkg/metrics"
	"sigs.k8s.io/kueue/pkg/scheduler"
	preemptexpectations "sigs.k8s.io/kueue/pkg/scheduler/preemption/expectations"
)

func must(err error) {
	if err != nil {
		panic(err)
	}
}
func main() {
	if len(os.Args) != 4 {
		panic("loopback URL CA token file required")
	}
	endpoint, err := url.Parse(os.Args[1])
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() != "127.0.0.1" || endpoint.Port() == "" || endpoint.User != nil || endpoint.Path != "" || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		panic("disposable loopback API required")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	ctrl.SetLogger(zap.New(zap.UseDevMode(true)))
	s := runtime.NewScheme()
	must(clientgoscheme.AddToScheme(s))
	must(config.AddToScheme(s))
	must(kueue.AddToScheme(s))
	must(kueuealpha.AddToScheme(s))
	cfg := &rest.Config{Host: os.Args[1], BearerTokenFile: os.Args[3], TLSClientConfig: rest.TLSClientConfig{CAFile: os.Args[2]}}
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{Scheme: s, Metrics: metricsserver.Options{BindAddress: "0"}, HealthProbeBindAddress: "0"})
	must(err)
	configuration := &config.Configuration{}
	s.Default(configuration)
	lqMetrics, err := metrics.NewLocalQueueMetricsConfig(configuration.Metrics.LocalQueueMetrics)
	must(err)
	labels := metrics.NewCustomLabels(configuration.Metrics.CustomLabels)
	cache := schdcache.New(mgr.GetClient(), schdcache.WithLocalQueueMetrics(lqMetrics), schdcache.WithCustomLabels(labels))
	exp := preemptexpectations.New()
	requeuer := qcache.NewRequeuer(qcache.WithInadmissibleWorkloadRequeuerConfig(&config.InadmissibleWorkloadRequeuer{BatchPeriod: &metav1.Duration{Duration: 100 * time.Millisecond}}))
	must(mgr.Add(requeuer))
	queues := qcache.NewManager(mgr.GetClient(), cache, requeuer, qcache.WithPreemptionExpectations(exp), qcache.WithLocalQueueMetrics(lqMetrics), qcache.WithCustomLabels(labels))
	im := jobframework.NewIntegrationManager()
	must(job.RegisterIntegration(im))
	im.EnableIntegration(job.FrameworkName)
	rec, err := job.NewReconciler(ctx, mgr.GetClient(), mgr.GetFieldIndexer(), mgr.GetEventRecorder(constants.JobControllerName), jobframework.WithIntegrationManager(im), jobframework.WithCache(cache), jobframework.WithQueues(queues), jobframework.WithCustomLabels(labels))
	must(err)
	must(indexer.Setup(ctx, mgr.GetFieldIndexer()))
	must(job.SetupIndexes(ctx, mgr.GetFieldIndexer()))
	must(rec.SetupWithManager(mgr))
	if name, err := core.SetupControllers(mgr, queues, cache, configuration, core.SetupControllersOpts{PreemptionExpectations: exp, CustomLabels: labels}); err != nil {
		panic(fmt.Errorf("%s: %w", name, err))
	}
	if features.Enabled(features.ConcurrentAdmission) {
		if name, err := concurrentadmission.SetupControllers(mgr, queues, configuration, nil); err != nil {
			panic(fmt.Errorf("%s: %w", name, err))
		}
	}
	must(mgr.Add(scheduler.New(queues, cache, mgr.GetClient(), mgr.GetEventRecorder(constants.AdmissionName), scheduler.WithPreemptionExpectations(exp), scheduler.WithCustomLabels(labels))))
	must(mgr.Start(ctx))
}
