package cluster

import (
	"encoding/pem"
	"errors"
	"fmt"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// kubeloginAPIVersion is the version of the credential plugin API that
// kubelogin speaks.
const kubeloginAPIVersion = "client.authentication.k8s.io/v1"

var (
	// ErrNoKubeconfig is returned if a cluster has no OIDC authentication to
	// sign in with.
	ErrNoKubeconfig = errors.New("cluster has no OIDC authentication")
	// ErrInvalidCertificateAuthority is returned if the certificate authority
	// of a cluster is missing or not a PEM-encoded certificate.
	ErrInvalidCertificateAuthority = errors.New("certificate authority is not a PEM-encoded certificate")
)

// KubeconfigContext returns the name of the context, and of the user, that
// signs in to the cluster called name with OIDC.
func KubeconfigContext(name string) string {
	return "oidc@" + name
}

// KubeconfigFile returns the name of the file that the kubeconfig of the
// cluster called name is downloaded as.
func KubeconfigFile(name string) string {
	return name + ".yaml"
}

// Kubeconfig returns a kubeconfig that signs in to the cluster with OIDC
// using kubelogin, which kubectl runs as `kubectl oidc-login`. It contains no
// secrets, as the tokens are obtained by kubelogin.
func Kubeconfig(resource Cluster) (*clientcmdapi.Config, error) {
	name := resource.Metadata.Name

	if resource.Spec.OIDC == nil {
		return nil, fmt.Errorf("%w: %s", ErrNoKubeconfig, name)
	}

	block, _ := pem.Decode([]byte(resource.Spec.CertificateAuthority))
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("%w: %s", ErrInvalidCertificateAuthority, name)
	}

	args := []string{
		"oidc-login",
		"get-token",
		"--oidc-issuer-url=" + resource.Spec.OIDC.IssuerURL,
		"--oidc-client-id=" + resource.Spec.OIDC.ClientID,
	}
	for _, scope := range resource.Spec.OIDC.ExtraScopes {
		args = append(args, "--oidc-extra-scope="+scope)
	}

	contextName := KubeconfigContext(name)

	config := clientcmdapi.NewConfig()
	config.Clusters[name] = &clientcmdapi.Cluster{
		Server:                   resource.Spec.Endpoint,
		CertificateAuthorityData: []byte(resource.Spec.CertificateAuthority),
	}
	config.AuthInfos[contextName] = &clientcmdapi.AuthInfo{
		Exec: &clientcmdapi.ExecConfig{
			APIVersion: kubeloginAPIVersion,
			Command:    "kubectl",
			Args:       args,
			// kubelogin signs in with the browser, but falls back to reading
			// the authorization code from the terminal if there is none.
			InteractiveMode: clientcmdapi.IfAvailableExecInteractiveMode,
		},
	}
	config.Contexts[contextName] = &clientcmdapi.Context{Cluster: name, AuthInfo: contextName}
	config.CurrentContext = contextName

	return config, nil
}

// KubeconfigYAML returns the kubeconfig of the cluster as YAML.
func KubeconfigYAML(resource Cluster) ([]byte, error) {
	config, err := Kubeconfig(resource)
	if err != nil {
		return nil, err
	}

	data, err := clientcmd.Write(*config)
	if err != nil {
		return nil, fmt.Errorf("failed to encode kubeconfig: %w", err)
	}

	return data, nil
}
