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
)

type Config struct {
	Kubernetes KubernetesConfig  `mapstructure:"kubernetes"`
	Packages   map[string]string `mapstructure:"packages"`
}

type KubernetesConfig struct {
	Kubeconfig  string   `mapstructure:"kubeconfig"`
	Cluster     string   `mapstructure:"cluster"`
	Namespace   string   `mapstructure:"namespace"`
	Deployments []string `mapstructure:"deployment"`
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

	for _, deployment := range cfg.Kubernetes.Deployments {
		fmt.Fprintf(out, "\nChecking deployment %q (namespace: %s):\n", deployment, ns)

		pods, err := getDeploymentPods(ctx, clientset, ns, deployment)
		if err != nil {
			return fmt.Errorf("deployment %q: %w", deployment, err)
		}
		if len(pods) == 0 {
			fmt.Fprintf(out, "  [WARN] no running pods found\n")
			continue
		}

		for _, pod := range pods {
			for _, container := range pod.Spec.Containers {
				for pkg, expectedVersion := range cfg.Packages {
					actual, err := verifyPackageVersion(ctx, restCfg, clientset, ns, pod.Name, container.Name, pkg, expectedVersion)
					if err != nil {
						fmt.Fprintf(out, "  [FAIL] %s/%s: %s -> %v\n", pod.Name, container.Name, pkg, err)
						continue
					}
					fmt.Fprintf(out, "  [OK]   %s/%s: %s == %s\n", pod.Name, container.Name, pkg, actual)
				}
			}
		}
	}

	return nil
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

// verifyPackageVersion runs a package-query command inside a container and compares the result.
func verifyPackageVersion(
	ctx context.Context,
	restCfg *rest.Config,
	clientset *kubernetes.Clientset,
	namespace, podName, containerName, pkg, expectedVersion string,
) (string, error) {
	if expectedVersion == "" {
		return "", fmt.Errorf("no expected version specified")
	}

	// Default command assumes Debian/Ubuntu (dpkg). Swap as needed for your base images.
	command := []string{"dpkg-query", "-W", "-f=${Version}", pkg}

	actual, err := execInContainer(ctx, restCfg, clientset, namespace, podName, containerName, command)
	if err != nil {
		return "", fmt.Errorf("not installed or query failed: %w", err)
	}

	actual = strings.TrimSpace(actual)
	if actual != expectedVersion {
		return actual, fmt.Errorf("version mismatch (got %q, want %q)", actual, expectedVersion)
	}

	return actual, nil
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
