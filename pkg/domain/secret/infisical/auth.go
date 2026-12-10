package infisical

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

const (
	// DefaultAudience is the audience of the service account tokens that
	// Infisical accepts, which its JWT Auth binds.
	DefaultAudience = "infisical"
	// DefaultServiceAccount is the service account of up, whose tokens are
	// requested for local development.
	DefaultServiceAccount = "platform/up"
	// tokenExpiration is the lifetime of requested service account tokens,
	// which are only used to sign in. It is the minimum Kubernetes allows.
	tokenExpiration = 10 * time.Minute
)

var (
	errEmptyToken            = errors.New("service account token is empty")
	errInvalidServiceAccount = errors.New("service account must be given as <namespace>/<name>")
)

// Authenticator signs in to Infisical as a machine identity.
type Authenticator interface {
	// Login returns the path and body of the login request.
	Login(ctx context.Context) (string, any, error)
}

// UniversalAuth signs in with the client ID and secret of a machine
// identity.
type UniversalAuth struct {
	ClientID     string
	ClientSecret string
}

// Login implements Authenticator.
func (a UniversalAuth) Login(context.Context) (string, any, error) {
	return "/api/v1/auth/universal-auth/login", map[string]string{
		"clientId":     a.ClientID,
		"clientSecret": a.ClientSecret,
	}, nil
}

// JWTAuth signs in with a Kubernetes service account token, which the JWT
// Auth of the machine identity verifies with the public keys of the issuer
// of the cluster, so that there is no password to manage.
type JWTAuth struct {
	// IdentityID is the ID of the machine identity.
	IdentityID string
	// Tokens provides the service account token for every sign in.
	Tokens TokenSource
}

// Login implements Authenticator.
func (a JWTAuth) Login(ctx context.Context) (string, any, error) {
	token, err := a.Tokens.Token(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("failed to get service account token: %w", err)
	}

	return "/api/v1/auth/jwt-auth/login", map[string]string{
		"identityId": a.IdentityID,
		"jwt":        token,
	}, nil
}

// TokenSource provides a service account token.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// FileTokenSource reads a projected service account token from a file. The
// kubelet renews the file before the token expires, so it is read for every
// sign in.
type FileTokenSource struct {
	Path string
}

// Token implements TokenSource.
func (s FileTokenSource) Token(context.Context) (string, error) {
	data, err := os.ReadFile(s.Path)
	if err != nil {
		return "", fmt.Errorf("failed to read service account token: %w", err)
	}

	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", fmt.Errorf("%w: %s", errEmptyToken, s.Path)
	}

	return token, nil
}

// KubeTokenSource requests short-lived tokens of a service account from the
// TokenRequest API, such as for local development with the context of a
// kubeconfig. The user of the context must be allowed to create tokens of
// the service account.
type KubeTokenSource struct {
	Client    kubernetes.Interface
	Namespace string
	Name      string
	Audience  string
}

// NewKubeTokenSource creates a token source for the service account
// serviceAccount, given as <namespace>/<name>, that uses the context
// kubeContext of the kubeconfig at path. An empty path uses the default
// kubeconfig, which respects $KUBECONFIG.
func NewKubeTokenSource(path, kubeContext, serviceAccount, audience string) (*KubeTokenSource, error) {
	namespace, name, ok := strings.Cut(serviceAccount, "/")
	if !ok || namespace == "" || name == "" {
		return nil, fmt.Errorf("%w: %q", errInvalidServiceAccount, serviceAccount)
	}

	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = path

	restConfig, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules,
		&clientcmd.ConfigOverrides{CurrentContext: kubeContext}).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to load context %q of kubeconfig: %w", kubeContext, err)
	}

	client, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create Kubernetes client: %w", err)
	}

	return &KubeTokenSource{Client: client, Namespace: namespace, Name: name, Audience: audience}, nil
}

// Token implements TokenSource.
func (s *KubeTokenSource) Token(ctx context.Context) (string, error) {
	expiration := int64(tokenExpiration.Seconds())

	resp, err := s.Client.CoreV1().ServiceAccounts(s.Namespace).CreateToken(ctx, s.Name,
		&authenticationv1.TokenRequest{
			Spec: authenticationv1.TokenRequestSpec{
				Audiences:         []string{s.Audience},
				ExpirationSeconds: &expiration,
			},
		}, metav1.CreateOptions{})
	if err != nil {
		return "", fmt.Errorf("failed to request token of service account %s/%s: %w", s.Namespace, s.Name, err)
	}

	return resp.Status.Token, nil
}
