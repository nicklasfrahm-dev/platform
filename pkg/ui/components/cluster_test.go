package components_test

import (
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"github.com/nicklasfrahm-dev/platform/pkg/ui/components"
)

// certificateAuthority is a PEM block of a certificate, whose content the
// kubeconfig embeds without parsing it.
const certificateAuthority = "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"

func TestKubeconfigHighlighted(t *testing.T) {
	t.Parallel()

	resource := cluster.Cluster{
		Metadata: meta.ObjectMeta{Name: "cph02"},
		Spec: cluster.ClusterSpec{
			Endpoint:             "https://cph02.example.com:6443",
			CertificateAuthority: certificateAuthority,
			OIDC:                 &cluster.OIDC{IssuerURL: "https://auth.example.com", ClientID: "kubernetes"},
		},
	}

	var html strings.Builder

	err := components.Kubeconfig(resource).Render(t.Context(), &html)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}

	for _, want := range []string{
		`<pre class="code-block"><code>`,
		`<span class="tok-key">apiVersion</span>`,
		`<span class="tok-key">server</span>`,
	} {
		if !strings.Contains(html.String(), want) {
			t.Errorf("kubeconfig does not contain %q:\n%s", want, html.String())
		}
	}
}
