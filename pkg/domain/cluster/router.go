package cluster

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/problem"
)

var _ StrictServerInterface = (*Router)(nil)

// Reader provides read access to the cluster domain, either directly or from
// the cache.
type Reader interface {
	List(ctx context.Context) (ClusterList, error)
	Get(ctx context.Context, name string) (Cluster, error)
}

// Router exposes the cluster domain via HTTP.
type Router struct {
	service Reader
}

// NewRouter creates a router for the service.
func NewRouter(service Reader) *Router {
	return &Router{service: service}
}

// Register registers the API routes on mux.
func (r *Router) Register(mux *http.ServeMux) {
	strict := NewStrictHandlerWithOptions(r, nil, StrictHTTPServerOptions{
		RequestErrorHandlerFunc:  problem.BadRequest,
		ResponseErrorHandlerFunc: problem.InternalError,
	})

	HandlerWithOptions(strict, StdHTTPServerOptions{
		BaseRouter:       mux,
		ErrorHandlerFunc: problem.BadRequest,
	})
}

// ListClusters implements StrictServerInterface.
func (r *Router) ListClusters(ctx context.Context, _ ListClustersRequestObject) (ListClustersResponseObject, error) {
	clusters, err := r.service.List(ctx)
	if err != nil {
		status, ok := errorStatus(err)
		if !ok {
			return nil, fmt.Errorf("failed to list clusters: %w", err)
		}

		return ListClustersdefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return ListClusters200JSONResponse(clusters), nil
}

// GetCluster implements StrictServerInterface.
func (r *Router) GetCluster(ctx context.Context, req GetClusterRequestObject) (GetClusterResponseObject, error) {
	cluster, err := r.service.Get(ctx, req.Name)
	if err != nil {
		status, ok := errorStatus(err)
		if !ok {
			return nil, fmt.Errorf("failed to get cluster: %w", err)
		}

		return GetClusterdefaultApplicationProblemPlusJSONResponse{StatusCode: status, Body: newProblem(status, err)}, nil
	}

	return GetCluster200JSONResponse(cluster), nil
}

// GetClusterKubeconfig implements StrictServerInterface.
func (r *Router) GetClusterKubeconfig(
	ctx context.Context,
	req GetClusterKubeconfigRequestObject,
) (GetClusterKubeconfigResponseObject, error) {
	cluster, err := r.service.Get(ctx, req.Name)
	if err != nil {
		return kubeconfigProblem(err)
	}

	data, err := KubeconfigYAML(cluster)
	if err != nil {
		return kubeconfigProblem(err)
	}

	return GetClusterKubeconfig200ApplicationyamlResponse{
		Body:          bytes.NewReader(data),
		ContentLength: int64(len(data)),
		Headers: GetClusterKubeconfig200ResponseHeaders{
			ContentDisposition: mime.FormatMediaType("attachment",
				map[string]string{"filename": KubeconfigFile(cluster.Metadata.Name)}),
		},
	}, nil
}

func kubeconfigProblem(err error) (GetClusterKubeconfigResponseObject, error) {
	status, ok := errorStatus(err)
	if !ok {
		return nil, fmt.Errorf("failed to get kubeconfig: %w", err)
	}

	return GetClusterKubeconfigdefaultApplicationProblemPlusJSONResponse{
		StatusCode: status,
		Body:       newProblem(status, err),
	}, nil
}

// errorStatus maps domain errors to HTTP status codes. Unknown errors are
// reported as internal errors by the caller.
func errorStatus(err error) (int, bool) {
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrNoKubeconfig):
		return http.StatusNotFound, true
	case errors.Is(err, configuration.ErrUnavailable):
		return http.StatusServiceUnavailable, true
	default:
		return 0, false
	}
}

func newProblem(status int, err error) Problem {
	return Problem{Title: http.StatusText(status), Status: status, Detail: err.Error()}
}
