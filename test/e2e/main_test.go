//go:build e2e

// Package e2e deploys the downscaler with its Helm chart onto a local cluster,
// next to real operators, and checks downscaling and upscaling end to
// end. It only runs with the e2e build tag:
//
//	go test -tags e2e -v -timeout 75m ./test/e2e/...
//
// The cluster is the current kubeconfig context, which must be a local one
// (docker-desktop or kind-*). Environment:
//
//	E2E_PROFILE=single|ha     one copy of each service (default), or three;
//	                          see profile_test.go
//	E2E_SKIP_SETUP=1          reuse the operators and services a previous run
//	                          installed, with a downscaler and services you
//	                          installed yourself: a normal run removes its own
//	                          at the end
//	E2E_SETUP_ONLY=operators  install the operators, check they are ready, and
//	                          stop without running any test, for other tools
//	                          that need the same operators on the cluster
//	E2E_TEARDOWN=1            also remove cert-manager and the operators
//	                          afterwards. Without it a run removes only the
//	                          downscaler and the services, so the next run
//	                          starts in about a minute instead of several
//	E2E_IMAGE_BUILD=local     build the downscaler on this machine, with its Go
//	                          build cache, and wrap it in a minimal image: much
//	                          faster for repeat local runs. The default builds
//	                          the release Dockerfile, which nothing else checks
//	                          before a release, so CI keeps the default
//	E2E_DOWNSCALER_LOGS=info  stream the downscaler's logs while the tests run:
//	                          "info" for scale actions, warnings and errors,
//	                          "debug" for every line
//	E2E_LOG_FILE=path         where to write a copy of all output, with a time on
//	                          every line (default test/e2e/e2e.log; the run
//	                          before is kept as e2e.prev.log)
//
// The setup matches deployments/local/README.md, so a cluster set up by hand
// from the README can be tested with E2E_SKIP_SETUP=1.
package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	testNamespace       = "downscaler-e2e"
	downscalerNamespace = "downscaler"
	release             = "gkd"
	deploymentName      = "gkd-go-kube-downscaler"
	scanInterval        = 10 * time.Second

	// Keep these in step with deployments/local/README.md.
	certManagerVersion = "v1.21.3"
	rabbitmqVersion    = "v2.23.3"
	eckVersion         = "3.5.0"
	redisVersion       = "0.27.0"
	cnpgVersion        = "0.29.1"
	mongodbVersion     = "0.13.0"
)

// resources is what the downscaler manages in the tests: the example
// definitions, the built-in operator kinds, and plain Deployments and
// StatefulSets, so operator-owned StatefulSets are seen by both scalers.
var resources = []string{
	"deployments", "statefulsets", "cnpgclusters", "mongodbcommunities",
	"rabbitmqclusters", "elasticsearches", "redisreplications", "redissentinels",
}

var localContext = regexp.MustCompile(`^(docker-desktop|kind-.+)$`)

// cluster holds the clients and the kubeconfig context every command is pinned to.
type cluster struct {
	context string
	kube    kubernetes.Interface
	client  ctrlclient.Client
}

var (
	k8s      *cluster
	repoRoot string
)

func TestMain(m *testing.M) {
	_, file, _, _ := runtime.Caller(0)
	repoRoot = filepath.Join(filepath.Dir(file), "..", "..")

	stopOutputCopy = teeOutput(logFilePath())

	code := run(m)

	progress("finished with exit code %d", code)
	stopOutputCopy()
	os.Exit(code)
}

func run(m *testing.M) (code int) { //nolint:nonamedreturns // the deferred cleanup can fail the run
	var err error

	if err = selectProfile(); err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		return 1
	}

	k8s, err = connect()
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		return 1
	}

	if only := os.Getenv("E2E_SETUP_ONLY"); only != "" {
		return setUpOnly(only)
	}

	progress("profile %s (testdata/%s)", active.name, active.namespaceFile)

	if os.Getenv("E2E_SKIP_SETUP") != "1" {
		// This run installs the downscaler and the services, so it removes them
		// again at the end, also when the run is stopped. Deferred first, so it
		// runs last: after the log streams below have stopped. A cleanup that
		// fails the run, so nothing is left behind unnoticed.
		defer func() { code = failIfPassed(code, "e2e cleanup", cleanUpAfterRun()) }()

		stopWatching := cleanUpOnStop()
		defer stopWatching()

		if err := setUp(context.Background(), false); err != nil {
			fmt.Fprintln(os.Stderr, "e2e setup:", err)
			return 1
		}
	} else if err := firstError(
		checkSkippedSetup(context.Background()),
		applyServices(context.Background()),
		checkDownscalerAccess(context.Background()),
	); err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		return 1
	}

	closeDownscalerLog := keepDownscalerLog()
	defer closeDownscalerLog()

	if err := recordRestartBaseline(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		return 1
	}

	logsCtx, stopLogs := context.WithCancel(context.Background())
	defer stopLogs()

	go followDownscalerLogs(logsCtx, os.Getenv("E2E_DOWNSCALER_LOGS"))

	code = m.Run()

	stopLogs()

	if os.Getenv("E2E_TEARDOWN") == "1" {
		code = failIfPassed(code, "e2e teardown", tearDown())
	}

	return code
}

// failIfPassed reports an error from a step after the tests, and fails a run
// that had passed, so nothing is left behind unnoticed.
func failIfPassed(code int, step string, err error) int {
	if err == nil {
		return code
	}

	fmt.Fprintln(os.Stderr, step+":", err)

	if code == 0 {
		return 1
	}

	return code
}

// setUpOnly handles E2E_SETUP_ONLY: it installs the operators, checks they are
// ready and runs no test.
func setUpOnly(only string) int {
	if only != "operators" {
		fmt.Fprintf(os.Stderr, "e2e: E2E_SETUP_ONLY=%q is not supported; use operators\n", only)
		return 1
	}

	if err := setUp(context.Background(), true); err != nil {
		fmt.Fprintln(os.Stderr, "e2e setup:", err)
		return 1
	}

	return 0
}

var errNotLocal = errors.New("refusing to run against a context that is not a local cluster")

var errUnsupportedSetting = errors.New("unsupported setting")

// connect builds clients for the current kubeconfig context, after checking it
// is a local cluster.
func connect() (*cluster, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()

	raw, err := rules.Load()
	if err != nil {
		return nil, fmt.Errorf("load kubeconfig: %w", err)
	}

	if !localContext.MatchString(raw.CurrentContext) {
		return nil, fmt.Errorf("%w: %q (want docker-desktop or kind-*)", errNotLocal, raw.CurrentContext)
	}

	config, err := clientcmd.NewDefaultClientConfig(*raw, &clientcmd.ConfigOverrides{}).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("client config: %w", err)
	}

	kube, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("kubernetes client: %w", err)
	}

	client, err := ctrlclient.New(config, ctrlclient.Options{Scheme: clientgoscheme.Scheme})
	if err != nil {
		return nil, fmt.Errorf("controller-runtime client: %w", err)
	}

	return &cluster{context: raw.CurrentContext, kube: kube, client: client}, nil
}

// setUp installs cert-manager, the five operators, the sample workloads and the
// downscaler built from this checkout. With operatorsOnly it installs only the
// operators and checks they are ready. Every step can be repeated.
func setUp(ctx context.Context, operatorsOnly bool) error {
	all := []struct {
		name     string
		operator bool // part of an operators-only setup
		run      func() error
	}{
		{"helm repositories", true, helmRepos},
		{"cert-manager", false, func() error {
			if err := helmInstall("cert-manager", "jetstack/cert-manager", certManagerVersion, "cert-manager",
				"crds.enabled=true"); err != nil {
				return err
			}

			return waitForReady(ctx,
				deployment("cert-manager", "cert-manager"),
				deployment("cert-manager", "cert-manager-cainjector"),
				deployment("cert-manager", "cert-manager-webhook"),
			)
		}},
		{"data namespace", true, func() error { return prepareNamespace(ctx) }},
		{"RabbitMQ operator", true, func() error { return installRabbitMQOperator(ctx) }},
		{"ECK operator", true, func() error {
			return helmInstall("elastic-operator", "elastic/eck-operator", eckVersion, "elastic-system")
		}},
		{"Redis operator", true, func() error {
			return helmInstall("redis-operator", "ot-helm/redis-operator", redisVersion, "redis-operator")
		}},
		{"CloudNativePG operator", true, func() error {
			return helmInstall("cnpg", "cnpg/cloudnative-pg", cnpgVersion, "cnpg-system")
		}},
		{"MongoDB Community operator", true, func() error {
			return helmInstall("community-operator", "mongodb/community-operator", mongodbVersion, "mongodb-operator",
				// Every namespace, so other tools sharing the cluster can run MongoDB
				// in their own namespaces. They bring their own database service account.
				"operator.watchNamespace=*", "database.namespace="+testNamespace)
		}},
		{"operators ready", true, func() error {
			return waitForReady(ctx,
				deployment("rabbitmq-system", "rabbitmq-cluster-operator"),
				statefulSet("elastic-system", "elastic-operator"),
				deployment("redis-operator", "redis-operator"),
				deployment("cnpg-system", "cnpg-cloudnative-pg"),
				deployment("mongodb-operator", "mongodb-kubernetes-operator"),
			)
		}},
		{"sample workloads", false, func() error { return applyServices(ctx) }},
		{"downscaler", false, func() error { return deployDownscaler(ctx) }},
		{"downscaler access", false, func() error { return checkDownscalerAccess(ctx) }},
	}

	steps := all[:0:0]

	for _, step := range all {
		if step.operator || !operatorsOnly {
			steps = append(steps, step)
		}
	}

	setupStart := time.Now()

	for i, step := range steps {
		progress("setup [%d/%d] %s", i+1, len(steps), step.name)

		start := time.Now()

		if err := step.run(); err != nil {
			progress("setup [%d/%d] %s FAILED after %s", i+1, len(steps), step.name, since(start))
			return fmt.Errorf("%s: %w", step.name, err)
		}

		progress("setup [%d/%d] %s done in %s", i+1, len(steps), step.name, since(start))
	}

	progress("setup complete in %s", since(setupStart))

	return nil
}

// applyServices clears what earlier runs left behind, then applies the
// profile's services file, which puts every setting in it back.
func applyServices(ctx context.Context) error {
	if err := clearLeftovers(ctx); err != nil {
		return err
	}

	return applyFile(ctx, filepath.Join(repoRoot, "test", "e2e", "testdata", active.namespaceFile), testNamespace)
}

// progress prints a timestamped line to stderr, which go test shows as it happens.
func progress(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "%s e2e: %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, args...))
}

// since is the time elapsed since start, rounded for reading.
func since(start time.Time) time.Duration {
	return time.Since(start).Round(time.Second)
}

// deployDownscaler builds the controller image with Buildx, as the release
// workflow does unless E2E_IMAGE_BUILD=local, and loads it into the local
// Docker image store, which Docker Desktop's cluster pulls from directly. The image is for this machine's own
// architecture. It then applies the example DownscaleResources and installs the
// chart from this checkout.
func deployDownscaler(ctx context.Context) error {
	tag := fmt.Sprintf("e2e-%d", time.Now().Unix())
	image := "gokubedownscaler"

	if err := buildImage(image + ":" + tag); err != nil {
		return err
	}

	if strings.HasPrefix(k8s.context, "kind-") {
		if err := command("kind", "load", "docker-image", image+":"+tag,
			"--name", strings.TrimPrefix(k8s.context, "kind-")); err != nil {
			return err
		}
	}

	// Helm installs the chart's CRDs only on the first install, never on an
	// upgrade, so apply them first: an existing release still gets the current ones.
	if err := applyFile(ctx, filepath.Join(repoRoot, "deployments", "chart", "crds"), ""); err != nil {
		return err
	}

	if err := applyDownscaleResources(ctx); err != nil {
		return err
	}

	// Never take over a downscaler someone installed themselves.
	owner, err := downscalerRelease()
	if err != nil {
		return err
	}

	if owner == otherRelease {
		return fmt.Errorf("release %s in namespace %s %w; remove it or run with E2E_SKIP_SETUP=1 to test against it",
			release, downscalerNamespace, errNotSuites)
	}

	existed, err := namespaceExists(ctx, downscalerNamespace)
	if err != nil {
		return err
	}

	err = helm("upgrade", "--install", release, filepath.Join(repoRoot, "deployments", "chart"),
		"-n", downscalerNamespace, "--create-namespace",
		"--set", "includedResources={"+strings.Join(resources, ",")+"}",
		"--set", "constrainedNamespaces={"+testNamespace+"}",
		"--set", "image.repository="+image, "--set", "image.tag="+tag,
		// No grace period: the workloads are only minutes old when the tests
		// force downtime, and the default 15 minutes would hold every one back.
		"--set", "extraArguments={--interval="+scanInterval.String()+",--debug,--grace-period=0}",
		"--wait", "--timeout=5m")
	if err != nil {
		return err
	}

	if err := markCreated(ctx, downscalerNamespace, existed); err != nil {
		return err
	}

	return waitForCustomResourceAccess(ctx)
}

// applyDownscaleResources applies the chart's example DownscaleResources and the
// ClusterRole that lets the downscaler scale their custom resources. They are
// cluster-wide, so another downscaler in the cluster may use them as well:
// applying them directly instead of through the chart lets several installs
// share them, in any order. This is the "created outside the chart" path.
func applyDownscaleResources(ctx context.Context) error {
	chart := filepath.Join(repoRoot, "deployments", "chart")

	render := exec.Command("helm", "template", "examples", chart,
		"--show-only", "templates/downscaleresources.yaml",
		"-f", filepath.Join(chart, "examples", "downscale-resources.yaml"))

	manifests, err := render.Output()
	if err != nil {
		return fmt.Errorf("render the example downscale resources: %w", err)
	}

	if err := applyManifests(ctx, manifests, ""); err != nil {
		return fmt.Errorf("the example downscale resources: %w", err)
	}

	return applyFile(ctx, filepath.Join(repoRoot, "test", "e2e", "testdata", "downscale-resources-rbac.yaml"), "")
}

// waitForCustomResourceAccess waits until Kubernetes has copied the labeled
// ClusterRole's rules into the release's aggregated ClusterRole, which it does
// shortly after the release creates it.
func waitForCustomResourceAccess(ctx context.Context) error {
	name := deploymentName + "-custom-resources"
	deadline := time.Now().Add(time.Minute)

	for {
		role, err := k8s.kube.RbacV1().ClusterRoles().Get(ctx, name, metav1.GetOptions{})
		if err == nil && len(role.Rules) > 0 {
			return nil
		}

		if time.Now().After(deadline) {
			return fmt.Errorf("ClusterRole %s has no aggregated rules after a minute (err: %w)", name, err)
		}

		time.Sleep(2 * time.Second)
	}
}

// buildImage builds the downscaler image: from the release Dockerfile by
// default, or with E2E_IMAGE_BUILD=local from a binary built on this machine.
func buildImage(ref string) error {
	switch mode := os.Getenv("E2E_IMAGE_BUILD"); mode {
	case "":
		return command("docker", "buildx", "build", "--load", "--progress=plain",
			"-f", filepath.Join(repoRoot, "build", "kubedownscaler", "Dockerfile"),
			"-t", ref, repoRoot)
	case "local":
		return buildLocalImage(ref)
	default:
		return fmt.Errorf("%w: E2E_IMAGE_BUILD=%q, use local or leave it unset", errUnsupportedSetting, mode)
	}
}

// buildLocalImage builds the downscaler for Linux with this machine's Go build
// cache, so a rebuild only compiles what changed, then wraps the binary in an
// image like the release Dockerfile's final stage.
func buildLocalImage(ref string) error {
	dir, err := os.MkdirTemp("", "gokubedownscaler-e2e-image-")
	if err != nil {
		return fmt.Errorf("failed to create the image build folder: %w", err)
	}

	defer func() { _ = os.RemoveAll(dir) }()

	build := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w",
		"-o", filepath.Join(dir, "gokubedownscaler"), "./cmd/kubedownscaler")
	build.Dir = repoRoot

	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")

	if err := runCommand(build); err != nil {
		return err
	}

	dockerfile := "FROM scratch\nCOPY gokubedownscaler /app/gokubedownscaler\nENTRYPOINT [\"/app/gokubedownscaler\"]\n"
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o600); err != nil {
		return fmt.Errorf("failed to write the image Dockerfile: %w", err)
	}

	return command("docker", "buildx", "build", "--load", "--progress=plain", "-t", ref, dir)
}

// tearDown removes the test namespace, then cert-manager and the operators,
// but only those whose namespace this suite created: anything that was
// already in the cluster stays. Every failure is reported.
func tearDown() error {
	progress("teardown")

	ctx := context.Background()

	errs := []error{}

	if err := kubectl("delete", "namespace", testNamespace, "--ignore-not-found", "--wait=true", "--timeout=10m"); err != nil {
		errs = append(errs, fmt.Errorf("delete namespace %s: %w", testNamespace, err))
	}

	for _, r := range []struct{ release, namespace string }{
		{release, downscalerNamespace},
		{"community-operator", "mongodb-operator"},
		{"cnpg", "cnpg-system"},
		{"redis-operator", "redis-operator"},
		{"elastic-operator", "elastic-system"},
		{"cert-manager", "cert-manager"},
	} {
		errs = append(errs, removeIfSuites(ctx, r.release, r.namespace))
	}

	errs = append(errs, removeRabbitMQOperatorIfSuites(ctx))

	return errors.Join(errs...)
}

// removeIfSuites uninstalls a release and deletes its namespace, when this
// suite created the namespace.
func removeIfSuites(ctx context.Context, name, namespace string) error {
	ours, err := createdBySuite(ctx, namespace)
	if err != nil {
		return err
	}

	if !ours {
		progress("leaving %s in %s: the e2e suite didn't install it", name, namespace)
		return nil
	}

	return errors.Join(
		helm("uninstall", name, "-n", namespace, "--ignore-not-found"),
		kubectl("delete", "namespace", namespace, "--ignore-not-found", "--wait=false"),
	)
}

// removeRabbitMQOperatorIfSuites removes the RabbitMQ operator, when this suite
// created its namespace.
func removeRabbitMQOperatorIfSuites(ctx context.Context) error {
	ours, err := createdBySuite(ctx, "rabbitmq-system")
	if err != nil {
		return err
	}

	if !ours {
		progress("leaving the RabbitMQ operator: the e2e suite didn't install it")
		return nil
	}

	return kubectl("delete", "--ignore-not-found", "-f",
		"https://github.com/rabbitmq/cluster-operator/releases/download/"+rabbitmqVersion+"/cluster-operator.yml")
}

func helm(args ...string) error {
	if args[0] != "repo" {
		args = append([]string{"--kube-context", k8s.context}, args...)
	}

	return command("helm", args...)
}

func kubectl(args ...string) error {
	return command("kubectl", append([]string{"--context", k8s.context}, args...)...)
}

func command(name string, args ...string) error {
	return runCommand(exec.Command(name, args...))
}

// runCommand runs cmd, streaming its output to stderr indented under the command
// line, and returns the output in the error when it fails.
func runCommand(cmd *exec.Cmd) error {
	var output bytes.Buffer

	fmt.Fprintf(os.Stderr, "         $ %s\n", strings.Join(cmd.Args, " "))

	live := &indentWriter{out: os.Stderr, prefix: "         | "}
	both := io.MultiWriter(&output, live)
	cmd.Stdout = both
	cmd.Stderr = both

	err := cmd.Run()

	live.flush()

	if err != nil {
		return fmt.Errorf("%s: %w\n%s", strings.Join(cmd.Args, " "), err, output.String())
	}

	return nil
}

// indentWriter writes each complete line it receives to out with a prefix.
type indentWriter struct {
	mu      sync.Mutex
	out     io.Writer
	prefix  string
	pending []byte
}

func (w *indentWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.pending = append(w.pending, p...)

	for {
		i := bytes.IndexByte(w.pending, '\n')
		if i < 0 {
			break
		}

		fmt.Fprintf(w.out, "%s%s\n", w.prefix, bytes.TrimRight(w.pending[:i], "\r"))
		w.pending = w.pending[i+1:]
	}

	return len(p), nil
}

// flush writes a last line that did not end in a newline.
func (w *indentWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()

	if len(w.pending) > 0 {
		fmt.Fprintf(w.out, "%s%s\n", w.prefix, w.pending)
		w.pending = nil
	}
}

func firstError(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}

	return nil
}

// Custom resource kinds the tests read.
var (
	rabbitmqClusterGVK  = schema.GroupVersionKind{Group: "rabbitmq.com", Version: "v1beta1", Kind: "RabbitmqCluster"}
	elasticsearchGVK    = schema.GroupVersionKind{Group: "elasticsearch.k8s.elastic.co", Version: "v1", Kind: "Elasticsearch"}
	redisReplicationGVK = schema.GroupVersionKind{Group: "redis.redis.opstreelabs.in", Version: "v1beta2", Kind: "RedisReplication"}
	redisSentinelGVK    = schema.GroupVersionKind{Group: "redis.redis.opstreelabs.in", Version: "v1beta2", Kind: "RedisSentinel"}
	cnpgClusterGVK      = schema.GroupVersionKind{Group: "postgresql.cnpg.io", Version: "v1", Kind: "Cluster"}
	mongoDBCommunityGVK = schema.GroupVersionKind{Group: "mongodbcommunity.mongodb.com", Version: "v1", Kind: "MongoDBCommunity"}
)
