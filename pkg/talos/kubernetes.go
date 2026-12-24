package talos

import (
	"context"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

var (
	// ErrKubernetesTimeout is returned if a node is not ready in time.
	ErrKubernetesTimeout = errors.New("timed out waiting for the Kubernetes node")

	errNodeNotReady = errors.New("node is not ready")
)

// KubernetesNodes waits for the nodes of a Kubernetes cluster.
type KubernetesNodes struct {
	Client kubernetes.Interface
	// PollInterval is how often a node is checked. It defaults to
	// DefaultPollInterval.
	PollInterval time.Duration
}

// NewKubernetesNodes connects to the cluster of the current context of the
// kubeconfig, which is $KUBECONFIG or ~/.kube/config, as kubectl does.
func NewKubernetesNodes() (*KubernetesNodes, error) {
	config, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{},
	).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to load kubeconfig: %w", err)
	}

	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("failed to create Kubernetes client: %w", err)
	}

	return &KubernetesNodes{Client: client}, nil
}

// WaitReady waits until the node called name has the condition Ready or ctx
// is done.
func (k *KubernetesNodes) WaitReady(ctx context.Context, name string) error {
	interval := k.PollInterval
	if interval <= 0 {
		interval = DefaultPollInterval
	}

	err := poll(ctx, interval, func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, interval)
		defer cancel()

		node, err := k.Client.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("failed to get node %s: %w", name, err)
		}

		if nodeReady(node) {
			return nil
		}

		return errNodeNotReady
	})
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w %s", ErrKubernetesTimeout, name)
	}

	return err
}

// nodeReady reports whether node has the condition Ready.
func nodeReady(node *corev1.Node) bool {
	for _, condition := range node.Status.Conditions {
		if condition.Type == corev1.NodeReady && condition.Status == corev1.ConditionTrue {
			return true
		}
	}

	return false
}
