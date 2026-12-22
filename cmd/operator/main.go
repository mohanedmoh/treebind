/*
Copyright The Treebind Authors.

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
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
	"github.com/mohanedmoh/treebind/internal/agent/githubapp"
	"github.com/mohanedmoh/treebind/internal/controller"
	"github.com/mohanedmoh/treebind/internal/statusclient"
	"github.com/mohanedmoh/treebind/internal/webhookcert"
	"github.com/mohanedmoh/treebind/internal/webhookreceiver"
	// +kubebuilder:scaffold:imports
)

// defaultAgentImage is the sync agent image used when neither --agent-image nor
// the AGENT_IMAGE environment variable sets one.
const defaultAgentImage = "ghcr.io/mohanedmoh/treebind-agent:latest"

// The timing of leader election. They are set here, and not left to the library's
// defaults, because docs/operator-replicas.md states how long a failover takes and
// that figure must not change with a library upgrade.
//
// A standby takes the lease over once it has seen no renewal for the lease
// duration, so a leader that dies without releasing it is replaced after about
// that long. A leader that can no longer renew gives up after the renew deadline,
// which has to be shorter than the lease duration: the old leader has stopped
// reconciling before a new one starts. client-go refuses to start with values that
// break that order, and main_test.go checks them against the same rule. Every
// candidate tries to acquire or renew the lease once per retry period.
const (
	leaderLeaseDuration = 15 * time.Second
	leaderRenewDeadline = 10 * time.Second
	leaderRetryPeriod   = 2 * time.Second
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))

	utilruntime.Must(treebindv1alpha1.AddToScheme(scheme))
	// +kubebuilder:scaffold:scheme
}

// arbitraryUserIDEnv is the variable that tells the operator to give every sync pod the passwd file of the user
// that it runs as, so that it runs under any user ID that the platform gives it (docs/adr/0042).
const arbitraryUserIDEnv = "AGENT_ARBITRARY_USER_ID"

// parseArbitraryUserID reads the setting of arbitraryUserIDEnv: off when it is empty, and a boolean otherwise.
func parseArbitraryUserID(value string) (bool, error) {
	if value == "" {
		return false, nil
	}
	on, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("%s and --agent-arbitrary-user-id take true or false, not %q", arbitraryUserIDEnv, value)
	}
	return on, nil
}

// githubAppHostsEnv is the variable that names the hosts, besides github.com and the ones under
// ghe.com, that a Treebind may use a GitHub App with: the hosts of GitHub Enterprise Server of the
// installation, separated by commas, each with its port when it is not 443, or * for any host. It is
// empty by default (docs/adr/0081).
const githubAppHostsEnv = "AGENT_GITHUB_APP_HOSTS"

// parseGitHubAppHosts reads the setting of githubAppHostsEnv. A value that is not a list of host names, or *, stops the
// operator.
func parseGitHubAppHosts(value string) ([]string, error) {
	hosts, err := githubapp.ParseHosts(value)
	if err != nil {
		return nil, fmt.Errorf("%s and --github-app-hosts take host names separated by commas: %w", githubAppHostsEnv, err)
	}
	return hosts, nil
}

// maxUnavailableEnv is the variable that says how many sync pods the operator replaces at a time for a change of the
// pod template that the spec of a Treebind did not make, such as the new agent image of an upgrade (docs/adr/0060).
const maxUnavailableEnv = "AGENT_MAX_UNAVAILABLE"

// defaultMaxUnavailable is that number when nothing sets it: one sync pod at a time, as a DaemonSet replaces its pods
// by default, so that an agent image that does not work stops one sync and not every one (docs/adr/0060).
const defaultMaxUnavailable = 1

// parseMaxUnavailable reads the setting of maxUnavailableEnv: defaultMaxUnavailable when it is empty, and a whole
// number of 1 or more otherwise. 0 would never replace a sync pod for an upgrade, so it is refused like a word.
func parseMaxUnavailable(value string) (int, error) {
	if value == "" {
		return defaultMaxUnavailable, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%s and --agent-max-unavailable take a whole number of 1 or more, not %q",
			maxUnavailableEnv, value)
	}
	return n, nil
}

// servesTheSidecarWebhook says whether the operator registers the webhook that adds the sidecar to the pods of an
// application. The webhook server does not start without a certificate, and a manager that has a webhook and no server
// that starts does not start either, so the operator registers it only when it is given the directory of a
// certificate or makes one itself, and its port is not -1.
func servesTheSidecarWebhook(port int, certPath string, certificates bool) bool {
	return port >= 0 && (certPath != "" || certificates)
}

// webhookCertificates is what the operator needs to make its own certificate for the webhook: the Service that the
// API server calls, and the configuration that it puts the authority into. The manifests make both, and the operator is
// allowed to get and update that one configuration and nothing else.
type webhookCertificates struct {
	Service, Configuration, Namespace string
}

// webhookCertificatesEnv is the variable that sets the default of --webhook-certificates.
const webhookCertificatesEnv = "WEBHOOK_CERTIFICATES"

// parseWebhookCertificatesEnv reads the setting of webhookCertificatesEnv: off when it is empty, and a boolean
// otherwise. A word that is not one is an error, since the webhook would be off without a sign of it and the pods
// would start with no sidecar.
func parseWebhookCertificatesEnv(value string) (bool, error) {
	if value == "" {
		return false, nil
	}
	on, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("%s and --webhook-certificates take true or false, not %q", webhookCertificatesEnv, value)
	}
	return on, nil
}

// parseWebhookCertificates checks the options of the certificate that the operator makes. It returns nil when the
// option is off, and when the webhook server is (port -1), which needs no certificate. A directory of certificates
// as well would leave two certificates for the one server, so it is refused.
func parseWebhookCertificates(
	on bool, port int, certPath, service, configuration, namespace string,
) (*webhookCertificates, error) {
	if !on || port < 0 {
		return nil, nil
	}
	switch {
	case certPath != "":
		return nil, errors.New("--webhook-certificates and --webhook-cert-path both say where the certificate of the " +
			"webhook is from, give one of them")
	case service == "":
		return nil, errors.New("--webhook-certificates needs --webhook-service, the Service that the API server calls")
	case configuration == "":
		return nil, errors.New("--webhook-certificates needs --webhook-configuration, the MutatingWebhookConfiguration")
	case namespace == "":
		return nil, errors.New("--webhook-certificates needs the namespace of the operator, which is POD_NAMESPACE")
	}
	return &webhookCertificates{Service: service, Configuration: configuration, Namespace: namespace}, nil
}

// DNSNames are the names that the API server may call the Service by.
func (c *webhookCertificates) DNSNames() []string {
	base := c.Service + "." + c.Namespace + ".svc"
	return []string{base, base + ".cluster.local"}
}

// withIssuedCertificate makes the webhook server serve what the issuer makes, in place of a certificate that it would
// read from a directory. It leaves the options that it is given as they are.
func withIssuedCertificate(options webhook.Options, issuer *webhookcert.Issuer) webhook.Options {
	options.TLSOpts = append(slices.Clone(options.TLSOpts), func(c *tls.Config) {
		c.GetCertificate = issuer.GetCertificate
	})
	return options
}

// webhookReceiverEnv is the variable that sets the default of --webhook-receiver-bind-address.
const webhookReceiverEnv = "WEBHOOK_RECEIVER_BIND_ADDRESS"

// parseWebhookReceiverAddress reads the address that the receiver of the webhook of a Git host listens on
// (docs/adr/0088): nothing, or 0, for none, which is what it is by default, and otherwise the host, which may be
// empty, and a port, as :8082. A value that is not one stops the operator, since the receiver would be off with no
// sign of it and the Git host would find nobody there.
func parseWebhookReceiverAddress(value string) (string, error) {
	if value == "" || value == "0" {
		return "", nil
	}
	host, port, err := net.SplitHostPort(value)
	number, convErr := strconv.Atoi(port)
	valid := err == nil && convErr == nil && number >= 1 && number <= 65535 && strconv.Itoa(number) == port
	if !valid || strings.ContainsAny(host, " \t\r\n/") {
		return "", fmt.Errorf("%s and --webhook-receiver-bind-address take an address with a port, "+
			"such as :8082, or 0 for none, not %q", webhookReceiverEnv, value)
	}
	return value, nil
}

// gitHostPollsEnv and gitHostPollsByHostEnv are the variables that set the budget of polls a minute that the sync
// agents of one Git host are held to: of every host, and of those that are named (docs/adr/0091).
const (
	gitHostPollsEnv       = "GIT_HOST_POLLS_PER_MINUTE"
	gitHostPollsByHostEnv = "GIT_HOST_POLLS_PER_MINUTE_BY_HOST"
)

// parseHostBudget reads the two settings of the budget of the Git hosts. A value that cannot be read stops the
// operator.
func parseHostBudget(perMinute, byHost string) (controller.HostBudget, error) {
	if _, err := controller.ParseHostBudget(perMinute, ""); err != nil {
		return controller.HostBudget{}, fmt.Errorf("%s and --git-host-polls-per-minute: %w", gitHostPollsEnv, err)
	}
	budget, err := controller.ParseHostBudget(perMinute, byHost)
	if err != nil {
		return controller.HostBudget{}, fmt.Errorf("%s and --git-host-polls-per-minute-by-host: %w",
			gitHostPollsByHostEnv, err)
	}
	return budget, nil
}

// envOrDefault returns the value of the environment variable, or fallback when
// it is unset or empty.
func envOrDefault(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

// nolint:gocyclo
func main() {
	var metricsAddr string
	var metricsCertPath, metricsCertName, metricsCertKey string
	var webhookCertPath, webhookCertName, webhookCertKey string
	var webhookPort int
	var webhookCertificatesOn bool
	var webhookService, webhookConfiguration string
	var enableLeaderElection bool
	var probeAddr string
	var secureMetrics bool
	var enableHTTP2 bool
	var agentImage string
	var arbitraryUserID string
	var maxUnavailable string
	var gitHostPolls, gitHostPollsByHost string
	var githubAppHosts string
	var statusIssuer, statusSubject string
	var watchNamespaces string
	var webhookReceiverAddress string
	var tlsOpts []func(*tls.Config)
	flag.StringVar(&metricsAddr, "metrics-bind-address", "0", "The address the metrics endpoint binds to. "+
		"Use :8443 for HTTPS or :8080 for HTTP, or leave as 0 to disable the metrics service.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.BoolVar(&secureMetrics, "metrics-secure", true,
		"If set, the metrics endpoint is served securely via HTTPS. Use --metrics-secure=false to use HTTP instead.")
	flag.StringVar(&webhookCertPath, "webhook-cert-path", "", "The directory that contains the webhook certificate.")
	flag.StringVar(&webhookCertName, "webhook-cert-name", "tls.crt", "The name of the webhook certificate file.")
	flag.StringVar(&webhookCertKey, "webhook-cert-key", "tls.key", "The name of the webhook key file.")
	webhookCertificatesDefault, webhookCertificatesErr := parseWebhookCertificatesEnv(os.Getenv(webhookCertificatesEnv))
	flag.BoolVar(&webhookCertificatesOn, "webhook-certificates", webhookCertificatesDefault,
		"If set, the operator makes the certificate of its webhook itself, in memory, and puts its authority into "+
			"--webhook-configuration. Defaults to true when the WEBHOOK_CERTIFICATES environment variable is true.")
	flag.StringVar(&webhookService, "webhook-service", os.Getenv("WEBHOOK_SERVICE"),
		"The Service that the API server calls the webhook by, which the certificate is made for.")
	flag.StringVar(&webhookConfiguration, "webhook-configuration", os.Getenv("WEBHOOK_CONFIGURATION"),
		"The MutatingWebhookConfiguration that the operator puts the authority of its certificate into.")
	flag.IntVar(&webhookPort, "webhook-port", 9443, "Port the webhook server listens on. "+
		"Defaults to 9443. Set -1 to disable the webhook server.")
	flag.StringVar(&metricsCertPath, "metrics-cert-path", "",
		"The directory that contains the metrics server certificate.")
	flag.StringVar(&metricsCertName, "metrics-cert-name", "tls.crt", "The name of the metrics server certificate file.")
	flag.StringVar(&metricsCertKey, "metrics-cert-key", "tls.key", "The name of the metrics server key file.")
	flag.BoolVar(&enableHTTP2, "enable-http2", false,
		"If set, HTTP/2 will be enabled for the metrics and webhook servers")
	flag.StringVar(&agentImage, "agent-image", envOrDefault("AGENT_IMAGE", defaultAgentImage),
		"The image of the sync agent container. Defaults to the AGENT_IMAGE environment variable.")
	flag.StringVar(&arbitraryUserID, "agent-arbitrary-user-id", os.Getenv(arbitraryUserIDEnv),
		"true gives every sync pod the passwd file of the user it runs as, so that it runs under any user ID, "+
			"and replaces every sync pod once. Defaults to the "+arbitraryUserIDEnv+" environment variable, and to false.")
	flag.StringVar(&githubAppHosts, "github-app-hosts", os.Getenv(githubAppHostsEnv),
		"The hosts of GitHub Enterprise Server, separated by commas, that a Treebind may use a GitHub App with, besides "+
			"github.com and the hosts under ghe.com: a host name, with its port when it is not 443, or * for any host. "+
			"Defaults to the "+githubAppHostsEnv+" environment variable, and to none.")
	flag.StringVar(&maxUnavailable, "agent-max-unavailable", os.Getenv(maxUnavailableEnv),
		"The most sync pods that are replaced at a time for a change that no Treebind's spec made, such as a new agent "+
			"image: the next ones are replaced when those are ready. Defaults to the "+maxUnavailableEnv+
			" environment variable, and to 1.")
	flag.StringVar(&gitHostPolls, "git-host-polls-per-minute", os.Getenv(gitHostPollsEnv),
		"The budget of polls a minute of the repositories that the sync agents of one Git host share: each gets the floor "+
			"under its pull interval that keeps them within it. 0 means none. Defaults to the "+gitHostPollsEnv+
			" environment variable, and to "+strconv.Itoa(controller.DefaultPollsPerMinute)+".")
	flag.StringVar(&gitHostPollsByHost, "git-host-polls-per-minute-by-host", os.Getenv(gitHostPollsByHostEnv),
		"Git hosts with a budget of their own, as host=polls joined by commas, such as github.com=900,git.example.com=0. "+
			"Defaults to the "+gitHostPollsByHostEnv+" environment variable.")
	flag.StringVar(&statusIssuer, "status-issuer", os.Getenv("STATUS_ISSUER"),
		"The issuer of the cluster's service account tokens, which the sync agents check in the operator's token. "+
			"Read from the API server when empty.")
	flag.StringVar(&statusSubject, "status-subject", os.Getenv("STATUS_SUBJECT"),
		"The operator's service account as its tokens name it, system:serviceaccount:<namespace>:<name>. "+
			"Built from POD_NAMESPACE and POD_SERVICE_ACCOUNT when empty. The operator asks for tokens of this "+
			"account to call the sync agents, and the Role in its namespace allows that for its own account only.")
	flag.StringVar(&watchNamespaces, "watch-namespaces", "",
		"The namespaces whose Treebinds the operator serves, separated by commas. Empty means every namespace, "+
			"which needs a ClusterRole. With a list the operator never reads outside it, which is what a Role in "+
			"each of those namespaces allows (docs/rbac.md).")
	flag.StringVar(&webhookReceiverAddress, "webhook-receiver-bind-address", os.Getenv(webhookReceiverEnv),
		"The address that the receiver of the webhook of a Git host listens on, as :8082, in plain HTTP: TLS ends at "+
			"the ingress or the gateway of the cluster (docs/adr/0088). Empty or 0 means none. Defaults to the "+
			webhookReceiverEnv+" environment variable.")
	opts := zap.Options{
		Development: true,
	}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	agentArbitraryUserID, err := parseArbitraryUserID(arbitraryUserID)
	if err != nil {
		setupLog.Error(err, "Invalid --agent-arbitrary-user-id")
		os.Exit(1)
	}

	gitHubAppHosts, err := parseGitHubAppHosts(githubAppHosts)
	if err != nil {
		setupLog.Error(err, "Invalid --github-app-hosts")
		os.Exit(1)
	}

	agentMaxUnavailable, err := parseMaxUnavailable(maxUnavailable)
	if err != nil {
		setupLog.Error(err, "Invalid --agent-max-unavailable")
		os.Exit(1)
	}

	gitHostBudget, err := parseHostBudget(gitHostPolls, gitHostPollsByHost)
	if err != nil {
		setupLog.Error(err, "Invalid --git-host-polls-per-minute or --git-host-polls-per-minute-by-host")
		os.Exit(1)
	}

	namespaces, err := controller.ParseWatchNamespaces(watchNamespaces)
	if err != nil {
		setupLog.Error(err, "Invalid --watch-namespaces")
		os.Exit(1)
	}
	if len(namespaces) > 0 {
		setupLog.Info("Serving only the Treebinds of these namespaces", "namespaces", namespaces)
	}

	receiverAddress, err := parseWebhookReceiverAddress(webhookReceiverAddress)
	if err != nil {
		setupLog.Error(err, "Invalid --webhook-receiver-bind-address")
		os.Exit(1)
	}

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

	if webhookCertificatesErr != nil {
		setupLog.Error(webhookCertificatesErr, "Invalid "+webhookCertificatesEnv)
		os.Exit(1)
	}
	certificates, err := parseWebhookCertificates(webhookCertificatesOn, webhookPort, webhookCertPath, webhookService,
		webhookConfiguration, os.Getenv("POD_NAMESPACE"))
	if err != nil {
		setupLog.Error(err, "Invalid options of the webhook certificate")
		os.Exit(1)
	}
	// The issuer is given the clients of the manager when they exist, which is after the server is made, and the server
	// asks it for the certificate at each handshake.
	var issuer *webhookcert.Issuer
	if certificates != nil {
		issuer = &webhookcert.Issuer{
			Configuration: certificates.Configuration, DNSNames: certificates.DNSNames(),
			PathPrefix: controller.SidecarWebhookPath,
		}
		webhookServerOptions = withIssuedCertificate(webhookServerOptions, issuer)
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
		// The wrapper answers a token that the API server does not accept with 401, where the filter has 500 and an error.
		metricsServerOptions.FilterProvider = controller.WithBadTokenUnauthorized(filters.WithAuthenticationAndAuthorization)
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

	// The manager takes the timings by pointer, and a constant has no address.
	leaseDuration, renewDeadline, retryPeriod := leaderLeaseDuration, leaderRenewDeadline, leaderRetryPeriod

	restConfig := ctrl.GetConfigOrDie()
	get, err := apiGetter(restConfig)
	if err != nil {
		setupLog.Error(err, "Failed to connect to the API server")
		os.Exit(1)
	}
	status, err := discoveredStatusSettings(get, statusSettings{Issuer: statusIssuer, Subject: statusSubject})
	if err != nil {
		setupLog.Error(err, "Failed to find out how the sync agents check the operator's token")
		os.Exit(1)
	}

	mgr, err := ctrl.NewManager(restConfig, ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsServerOptions,
		WebhookServer:          webhookServer,
		HealthProbeBindAddress: probeAddr,
		Cache:                  controller.CacheOptions(namespaces),
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "c4984a8a.example.org",
		LeaseDuration:          &leaseDuration,
		RenewDeadline:          &renewDeadline,
		RetryPeriod:            &retryPeriod,
		// The leader gives the lease up when the manager stops, so that a rolling
		// update or a node drain hands over within a retry period and not after a
		// full lease duration. Releasing is only safe when the process ends as soon
		// as the manager returns, and it does: nothing runs after mgr.Start. The
		// lease is released after the controllers have stopped, so the new leader
		// never overlaps one that is still reconciling. A leader that is killed
		// without time to stop cleanly does not release it, and the standby waits
		// for the lease to run out.
		LeaderElectionReleaseOnCancel: true,
	})
	if err != nil {
		setupLog.Error(err, "Failed to start manager")
		os.Exit(1)
	}

	// One publisher serves both controllers, so that what it wrote is remembered once. With the keys of each agent it
	// writes the floor under the agent's pull interval that the budget of its Git host asks.
	statusKeys := &controller.StatusKeyPublisher{
		Source: controller.NewKeyFetcher(controller.APIGetter(get)),
		Pace:   &controller.Pacer{Reader: mgr.GetClient(), Budget: gitHostBudget},
	}
	// The metrics of the Treebinds are served on the metrics endpoint of the manager, with its own. Both controllers
	// record in them, each the conditions that it owns.
	treebindMetrics, err := controller.NewMetrics(metrics.Registry)
	if err != nil {
		setupLog.Error(err, "Failed to register the metrics of the Treebinds")
		os.Exit(1)
	}
	treebindReconciler := &controller.TreebindReconciler{
		Client:     mgr.GetClient(),
		Scheme:     mgr.GetScheme(),
		AgentImage: agentImage,

		AgentArbitraryUserID: agentArbitraryUserID,
		GitHubAppHosts:       gitHubAppHosts,
		AgentMaxUnavailable:  agentMaxUnavailable,
		StatusIssuer:         status.Issuer,
		StatusSubject:        status.Subject,
		StatusKeys:           statusKeys,
		Metrics:              treebindMetrics,
		APIReader:            mgr.GetAPIReader(),
		Recorder:             mgr.GetEventRecorder(controller.EventReporter),
	}
	if err := treebindReconciler.SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "treebind")
		os.Exit(1)
	}
	if servesTheSidecarWebhook(webhookPort, webhookCertPath, certificates != nil) {
		injector := &controller.SidecarInjector{Reader: mgr.GetClient(), Reconciler: treebindReconciler}
		if issuer != nil {
			injector.PathKey = issuer.PathKey
		}
		injector.SetupWithManager(mgr)
	}
	if certificates != nil {
		// The configuration is read straight from the API server: the operator may get and update that one
		// configuration, and a cache would list and watch all of them. Every replica serves, so the issuer does not
		// wait for the leader.
		issuer.Reader, issuer.Client = mgr.GetAPIReader(), mgr.GetClient()
		if err := mgr.Add(issuer); err != nil {
			setupLog.Error(err, "Failed to add the webhook certificate to the manager")
			os.Exit(1)
		}
		// A replica is not sent the calls of the API server before the configuration trusts its authority.
		if err := mgr.AddReadyzCheck("webhook-certificate", issuer.Ready); err != nil {
			setupLog.Error(err, "Failed to set up the readiness check of the webhook certificate")
			os.Exit(1)
		}
	}

	// The poller asks for tokens of the service account that the agents accept.
	operatorNamespace, operatorAccount, err := serviceAccountOf(status.Subject)
	if err != nil {
		setupLog.Error(err, "Failed to find the service account to ask for tokens of")
		os.Exit(1)
	}
	// One source of tokens serves the poller and the receiver, so that a token for an agent is asked for once.
	agents := statusclient.New(&statusclient.ServiceAccountTokens{
		Client: mgr.GetClient(), Namespace: operatorNamespace, ServiceAccount: operatorAccount,
	})
	if err := (&controller.StatusPollerReconciler{
		Client:     mgr.GetClient(),
		Scheme:     mgr.GetScheme(),
		Agents:     agents,
		StatusKeys: statusKeys,
		APIReader:  mgr.GetAPIReader(),
		Recorder:   mgr.GetEventRecorder(controller.EventReporter),
		Metrics:    treebindMetrics,
		// The settings of the reconcile of the spec, from which the poller computes the
		// hash of the pod template that the spec gives.
		AgentImage:           agentImage,
		AgentArbitraryUserID: agentArbitraryUserID,
		StatusIssuer:         status.Issuer,
		StatusSubject:        status.Subject,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "treebind-status")
		os.Exit(1)
	}
	if receiverAddress != "" {
		// Every replica serves it, since a Service sends a delivery to any of them: the receiver writes nothing, reads
		// the Treebinds from the cache, lists pods past it as the poller does, and asks for the tokens that the poller
		// asks for (docs/adr/0088).
		receiver := &webhookreceiver.Receiver{
			Reader:    mgr.GetClient(),
			Forwarder: &controller.WebhookForwarder{Agents: agents, APIReader: mgr.GetAPIReader()},
			Record:    treebindMetrics.RecordWebhookDelivery,
		}
		if err := mgr.Add(&webhookreceiver.Server{Address: receiverAddress, Handler: receiver}); err != nil {
			setupLog.Error(err, "Failed to add the receiver of the webhook to the manager")
			os.Exit(1)
		}
		setupLog.Info("Serving the webhook of the Git host", "address", receiverAddress)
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
