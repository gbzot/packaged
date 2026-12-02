package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/remotecommand"
	executil "k8s.io/client-go/util/exec"
	"io"
	"sync"
)

type Config struct {
	Kubernetes KubernetesConfig  `json:"kubernetes" mapstructure:"kubernetes"`
	Packages   map[string]string `json:"packages" mapstructure:"packages"`
}

type KubernetesConfig struct {
	Kubeconfig  string   `json:"Kubeconfig" mapstructure:"kubeconfig"`
	Cluster     string   `json:"Cluster" mapstructure:"cluster"`
	Namespace   string   `json:"Namespace" mapstructure:"namespace"`
	Deployments []string `json:"Deployments" mapstructure:"deployments"`
}

type packageManager string

const (
	pkgMgrDpkg packageManager = "dpkg"
	pkgMgrApk  packageManager = "apk"
	pkgMgrRpm  packageManager = "rpm"
)

var (
	errVersionMismatch = errors.New("version mismatch")
	errNotInstalled    = errors.New("package not installed")
)

// detectPackageManager probes the container once to determine which package manager is available.
func detectPackageManager(
	ctx context.Context,
	restCfg *rest.Config,
	clientset *kubernetes.Clientset,
	namespace, podName, containerName string,
) (packageManager, error) {
	probe := []string{
		"sh", "-c",
		`if command -v dpkg-query >/dev/null 2>&1; then echo dpkg;
		 elif command -v apk >/dev/null 2>&1; then echo apk;
		 elif command -v rpm >/dev/null 2>&1; then echo rpm;
		 else echo unknown; fi`,
	}

	out, err := execInContainer(ctx, restCfg, clientset, namespace, podName, containerName, probe)
	if err != nil {
		return "", fmt.Errorf("failed to probe package manager: %w", err)
	}

	switch pm := packageManager(strings.TrimSpace(out)); pm {
	case pkgMgrDpkg, pkgMgrApk, pkgMgrRpm:
		return pm, nil
	default:
		return "", fmt.Errorf("unsupported or missing package manager in container")
	}
}

var syncCmd = &cobra.Command{
	Use:     "sync",
	Short:   "Sync packages across containers",
	PreRunE: checkConfigExists,
	RunE:    runSync,
}

func init() {
	rootCmd.AddCommand(syncCmd)
}

const maxConcurrency = 5

func runSync(cmd *cobra.Command, args []string) error {
	var cfg Config
	if err := viper.Unmarshal(&cfg); err != nil {
		return fmt.Errorf("failed to parse config: %w", err)
	}

	kubeconfig := os.ExpandEnv(cfg.Kubernetes.Kubeconfig)
	if kubeconfig == "" {
		return errors.New("kubernetes.kubeconfig is empty or environment variable is not set")
	}
	if len(cfg.Kubernetes.Deployments) == 0 {
		return errors.New("no deployments specified in config")
	}
	if len(cfg.Packages) == 0 {
		return errors.New("no packages specified in config")
	}

	restCfg, clientset, err := newKubeClient(kubeconfig, cfg.Kubernetes.Cluster)
	if err != nil {
		return err
	}

	ctx := cmd.Context()
	out := cmd.OutOrStdout()
	ns := cfg.Kubernetes.Namespace

	var (
		wg    sync.WaitGroup
		outMu sync.Mutex
		sem   = make(chan struct{}, maxConcurrency)
	)

	for _, deployment := range cfg.Kubernetes.Deployments {
		fmt.Fprintf(out, "\nChecking deployment %q (namespace: %s):\n", deployment, ns)

		pods, err := getDeploymentPods(ctx, clientset, ns, deployment)
		if err != nil {
			return fmt.Errorf("deployment %q: %w", deployment, err)
		}
		if len(pods) == 0 {
			fmt.Fprintf(out, "  [WARN]  no running pods found\n")
			continue
		}

		for _, pod := range pods {
			for _, container := range pod.Spec.Containers {
				wg.Add(1)
				go func(podName, containerName string) {
					defer wg.Done()

					// Acquire semaphore slot (respecting context cancellation)
					select {
					case sem <- struct{}{}:
						defer func() { <-sem }()
					case <-ctx.Done():
						return
					}

					syncContainer(ctx, restCfg, clientset, ns, podName, containerName, cfg.Packages, out, &outMu)
				}(pod.Name, container.Name)
			}
		}

		// Wait for this deployment's containers to finish before printing the next deployment header
		wg.Wait()
	}

	return nil
}

func syncContainer(
	ctx context.Context,
	restCfg *rest.Config,
	clientset *kubernetes.Clientset,
	ns, podName, containerName string,
	packages map[string]string,
	out io.Writer,
	outMu *sync.Mutex,
) {
	logf := func(format string, args ...any) {
		outMu.Lock()
		defer outMu.Unlock()
		fmt.Fprintf(out, format, args...)
	}

	pm, err := detectPackageManager(ctx, restCfg, clientset, ns, podName, containerName)
	if err != nil {
		logf("  [SKIP]  %s/%s: %v\n", podName, containerName, err)
		return
	}

	// Keep packages sequential per container—apt/zypper/dnf hold a lockfile and cannot run in parallel inside the same container.
	for pkg, expectedVersion := range packages {
		actual, err := verifyPackageVersion(ctx, restCfg, clientset, ns, podName, containerName, pm, pkg, expectedVersion)
		if err == nil {
			logf("  [OK]    %s/%s (%s): %s == %s\n", podName, containerName, pm, pkg, actual)
			continue
		}

		if !errors.Is(err, errVersionMismatch) && !errors.Is(err, errNotInstalled) {
			logf("  [FAIL]  %s/%s (%s): %s -> %v\n", podName, containerName, pm, pkg, err)
			continue
		}

		from := actual
		if errors.Is(err, errNotInstalled) {
			from = "not installed"
		}

		logf("  [SYNC]  %s/%s (%s): %s (%s -> %s)...\n", podName, containerName, pm, pkg, from, expectedVersion)
		if err := installPackageVersion(ctx, restCfg, clientset, ns, podName, containerName, pm, pkg, expectedVersion); err != nil {
			logf("  [FAIL]  %s/%s (%s): failed to install %s -> %v\n", podName, containerName, pm, pkg, err)
			continue
		}

		logf("  [FIXED] %s/%s (%s): %s == %s\n", podName, containerName, pm, pkg, expectedVersion)
	}
}

// newKubeClient loads the kubeconfig file and optionally selects a specific context/cluster.
func newKubeClient(kubeconfigPath, contextName string) (*rest.Config, *kubernetes.Clientset, error) {
	loadingRules := &clientcmd.ClientConfigLoadingRules{ExplicitPath: kubeconfigPath}
	overrides := &clientcmd.ConfigOverrides{}
	if contextName != "" {
		overrides.CurrentContext = contextName
	}

	restCfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, overrides).ClientConfig()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load kubeconfig: %w", err)
	}

	clientset, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create kubernetes client: %w", err)
	}

	return restCfg, clientset, nil
}

// getDeploymentPods resolves a deployment's label selector and returns its running pods.
func getDeploymentPods(ctx context.Context, clientset *kubernetes.Clientset, namespace, deploymentName string) ([]corev1.Pod, error) {
	dep, err := clientset.AppsV1().Deployments(namespace).Get(ctx, deploymentName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("get deployment: %w", err)
	}

	selector, err := metav1.LabelSelectorAsSelector(dep.Spec.Selector)
	if err != nil {
		return nil, fmt.Errorf("parse label selector: %w", err)
	}

	podList, err := clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: selector.String(),
		FieldSelector: "status.phase=Running",
	})
	if err != nil {
		return nil, fmt.Errorf("list pods: %w", err)
	}

	return podList.Items, nil
}

// verifyPackageVersion checks which base image is present, then checks for which packagemanager
// to use and runs a package-query command inside a container and compares the result.
func verifyPackageVersion(
	ctx context.Context,
	restCfg *rest.Config,
	clientset *kubernetes.Clientset,
	namespace, podName, containerName string,
	pm packageManager,
	pkg, expectedVersion string,
) (string, error) {
	if expectedVersion == "" {
		return "", fmt.Errorf("no expected version specified")
	}

	var command []string
	switch pm {
	case pkgMgrDpkg:
		command = []string{"dpkg-query", "-W", "-f=${Version}", pkg}
	case pkgMgrApk:
		command = []string{"apk", "info", "-v", "-e", pkg}
	case pkgMgrRpm:
		command = []string{"rpm", "-q", "--qf", "%{VERSION}", pkg}
	default:
		return "", fmt.Errorf("unsupported package manager %q", pm)
	}

	actual, err := execInContainer(ctx, restCfg, clientset, namespace, podName, containerName, command)
	if err != nil {
		var exitErr executil.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitStatus() == 1 {
			return "", fmt.Errorf("%w: %v", errNotInstalled, err)
		}
		return "", fmt.Errorf("query failed: %w", err)
	}

	actual = strings.TrimSpace(actual)
	if pm == pkgMgrApk {
		// apk info -v -e outputs "<pkg>-<version>" (e.g., "curl-8.5.0-r0")
		actual = strings.TrimPrefix(actual, pkg+"-")
	}

	if actual != expectedVersion {
		return actual, fmt.Errorf("%w (got %q, want %q)", errVersionMismatch, actual, expectedVersion)
	}

	return actual, nil
}

// installPackageVersion installs or downgrades a package to the exact targetVersion.
func installPackageVersion(
	ctx context.Context,
	restCfg *rest.Config,
	clientset *kubernetes.Clientset,
	namespace, podName, containerName string,
	pm packageManager,
	pkg, targetVersion string,
) error {
	var command []string

	switch pm {
	case pkgMgrDpkg:
		command = []string{
			"sh", "-c",
			`DEBIAN_FRONTEND=noninteractive apt-get update -qq && apt-get install -y --allow-downgrades "$1=$2"`,
			"_", pkg, targetVersion,
		}
	case pkgMgrApk:
		command = []string{
			"apk", "add", "--no-cache", fmt.Sprintf("%s=%s", pkg, targetVersion),
		}
	case pkgMgrRpm:
		// Detect the high-level RPM frontend and allow downgrades
		command = []string{
			"sh", "-c",
			`if command -v zypper >/dev/null 2>&1; then
				zypper --non-interactive install --oldpackage "$1=$2"
			 elif command -v dnf >/dev/null 2>&1; then
				dnf install -y "$1-$2*" || dnf downgrade -y "$1-$2*"
			 elif command -v yum >/dev/null 2>&1; then
				yum install -y "$1-$2*" || yum downgrade -y "$1-$2*"
			 elif command -v microdnf >/dev/null 2>&1; then
				microdnf install -y "$1-$2*"
			 else
				echo "no supported rpm package manager found" >&2; exit 1
			 fi`,
			"_", pkg, targetVersion,
		}
	default:
		return fmt.Errorf("unsupported package manager %q", pm)
	}

	_, err := execInContainer(ctx, restCfg, clientset, namespace, podName, containerName, command)
	return err
}

func execInContainer(
	ctx context.Context,
	restCfg *rest.Config,
	clientset *kubernetes.Clientset,
	namespace, podName, containerName string,
	command []string,
) (string, error) {
	req := clientset.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(podName).
		Namespace(namespace).
		SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: containerName,
			Command:   command,
			Stdout:    true,
			Stderr:    true,
		}, scheme.ParameterCodec)

	exec, err := remotecommand.NewSPDYExecutor(restCfg, "POST", req.URL())
	if err != nil {
		return "", err
	}

	var stdout, stderr bytes.Buffer
	if err := exec.StreamWithContext(ctx, remotecommand.StreamOptions{
		Stdout: &stdout,
		Stderr: &stderr,
	}); err != nil {
		return "", fmt.Errorf("%w (%s)", err, strings.TrimSpace(stderr.String()))
	}

	return stdout.String(), nil
}
