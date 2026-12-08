package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/service"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

const (
	dex         = "dex"
	dexBase     = "deploy/services/dex/00-base.yml"
	dexCPH02    = "deploy/clusters/prd-cph02/platform/dex.yml"
	dexHEL01    = "deploy/clusters/stg-hel01/platform/dex.yml"
	contentJSON = "application/json"
	cph02       = "prd-cph02"
	tempo       = "tempo"
	// dexLatest is the version of the dex chart in charts/.
	dexLatest = "1.3.0"
	// dexDeployed is the version of the dex chart deployed to prd-cph02.
	dexDeployed = "1.2.0"
)

// revision is the commit of the test configuration.
const revision = "abc"

// checkType fails if a resource or list has an unexpected type or version.
func checkType(t *testing.T, apiVersion, kind, resourceVersion, wantKind string) {
	t.Helper()

	if apiVersion != meta.APIVersion || kind != wantKind || resourceVersion != revision {
		t.Fatalf("got %s %s at %q, want %s %s at %q",
			apiVersion, kind, resourceVersion, meta.APIVersion, wantKind, revision)
	}
}

// staticSource serves a fixed snapshot.
type staticSource struct {
	files fstest.MapFS
}

func (s staticSource) Snapshot(context.Context) (*configuration.Snapshot, error) {
	return &configuration.Snapshot{FS: s.files, Revision: configuration.Revision{Commit: revision}}, nil
}

func newTestService() *service.Service {
	release := func(chart, tag string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte("chart:\n  name: " + chart + "\n  tag: " + tag + "\nreplicas: 2\n")}
	}

	return service.NewService(service.NewRepository(staticSource{files: fstest.MapFS{
		dexBase:                              {Data: []byte("{}")},
		"deploy/services/dex/10-env-prd.yml": {Data: []byte("{}")},
		"deploy/services/dex/20-cluster-stg-hel01.yml":   {Data: []byte("{}")},
		"deploy/services/dex/README.md":                  {Data: []byte("not a value file")},
		"deploy/services/unused/00-base.yml":             {Data: []byte("{}")},
		dexCPH02:                                         release(dex, dexDeployed),
		dexHEL01:                                         release(dex, dexLatest),
		"deploy/clusters/prd-cph02/monitoring/tempo.yml": release(tempo, "0.1.2"),
		"charts/dex/Chart.yaml":                          {Data: []byte("name: dex\nversion: 1.3.0\n")},
	}}))
}

func TestServiceList(t *testing.T) {
	t.Parallel()

	list, err := newTestService().List(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		instances  int
		clusters   []string
		valueFiles int
	}{
		{name: dex, instances: 2, clusters: []string{cph02, "stg-hel01"}, valueFiles: 3},
		{name: tempo, instances: 1, clusters: []string{cph02}, valueFiles: 0},
		{name: "unused", instances: 0, clusters: []string{}, valueFiles: 1},
	}

	checkType(t, list.APIVersion, list.Kind, list.Metadata.ResourceVersion, service.KindServiceList)

	services := list.Items
	if len(services) != len(tests) {
		t.Fatalf("got %d services, want %d", len(services), len(tests))
	}

	for index, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got := services[index]
			if got.Metadata.Name != testCase.name {
				t.Fatalf("got name %q, want %q", got.Metadata.Name, testCase.name)
			}

			if got.Status.Instances != testCase.instances {
				t.Errorf("got %d instances, want %d", got.Status.Instances, testCase.instances)
			}

			if !slices.Equal(got.Status.Clusters, testCase.clusters) {
				t.Errorf("got clusters %v, want %v", got.Status.Clusters, testCase.clusters)
			}

			if len(got.Spec.ValueFiles) != testCase.valueFiles {
				t.Errorf("got value files %v, want %d", got.Spec.ValueFiles, testCase.valueFiles)
			}

			checkType(t, got.APIVersion, got.Kind, got.Metadata.ResourceVersion, service.KindService)
		})
	}
}

// expectedInstance is an instance of the dex service in the test configuration.
type expectedInstance struct {
	name   string
	spec   service.InstanceSpec
	status service.InstanceStatus
}

func expectedInstances() []expectedInstance {
	return []expectedInstance{
		{
			name: "prd-cph02.platform",
			spec: service.InstanceSpec{
				Service:     dex,
				Cluster:     cph02,
				Tenant:      "platform",
				Chart:       service.ChartReference{Name: dex, Tag: dexDeployed},
				ReleaseFile: dexCPH02,
			},
			status: service.InstanceStatus{
				Environment:     "prd",
				Location:        "cph02",
				ValueFiles:      []string{dexBase, "deploy/services/dex/10-env-prd.yml", dexCPH02},
				LatestVersion:   dexLatest,
				UpdateAvailable: true,
			},
		},
		{
			name: "stg-hel01.platform",
			spec: service.InstanceSpec{
				Service:     dex,
				Cluster:     "stg-hel01",
				Tenant:      "platform",
				Chart:       service.ChartReference{Name: dex, Tag: dexLatest},
				ReleaseFile: dexHEL01,
			},
			status: service.InstanceStatus{
				Environment:   "stg",
				Location:      "hel01",
				ValueFiles:    []string{dexBase, "deploy/services/dex/20-cluster-stg-hel01.yml", dexHEL01},
				LatestVersion: dexLatest,
			},
		},
	}
}

func TestServiceInstances(t *testing.T) {
	t.Parallel()

	list, err := newTestService().Instances(t.Context(), dex)
	if err != nil {
		t.Fatal(err)
	}

	checkType(t, list.APIVersion, list.Kind, list.Metadata.ResourceVersion, service.KindInstanceList)

	if len(list.Items) != 2 {
		t.Fatalf("got %d instances, want 2", len(list.Items))
	}

	tests := expectedInstances()

	for index, testCase := range tests {
		instance := list.Items[index]

		checkType(t, instance.APIVersion, instance.Kind, instance.Metadata.ResourceVersion, service.KindInstance)

		if instance.Metadata.Name != testCase.name {
			t.Errorf("instance %d: got name %q, want %q", index, instance.Metadata.Name, testCase.name)
		}

		if instance.Metadata.Labels[service.LabelCluster] != testCase.spec.Cluster ||
			instance.Metadata.Labels[service.LabelTenant] != testCase.spec.Tenant ||
			instance.Metadata.Labels[service.LabelService] != dex {
			t.Errorf("instance %d: unexpected labels %v", index, instance.Metadata.Labels)
		}

		if !reflect.DeepEqual(instance.Spec, testCase.spec) || !reflect.DeepEqual(instance.Status, testCase.status) {
			t.Errorf("instance %d: got %+v %+v, want %+v %+v",
				index, instance.Spec, instance.Status, testCase.spec, testCase.status)
		}
	}
}

func TestServiceAllInstances(t *testing.T) {
	t.Parallel()

	svc := newTestService()

	list, err := svc.AllInstances(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	checkType(t, list.APIVersion, list.Kind, list.Metadata.ResourceVersion, service.KindInstanceList)

	tests := []struct {
		service string
		name    string
	}{
		{service: dex, name: "prd-cph02.platform"},
		{service: dex, name: "stg-hel01.platform"},
		{service: tempo, name: "prd-cph02.monitoring"},
	}

	if len(list.Items) != len(tests) {
		t.Fatalf("got %d instances, want %d", len(list.Items), len(tests))
	}

	for index, testCase := range tests {
		instance := list.Items[index]
		if instance.Spec.Service != testCase.service || instance.Metadata.Name != testCase.name {
			t.Errorf("instance %d: got %s/%s, want %s/%s",
				index, instance.Spec.Service, instance.Metadata.Name, testCase.service, testCase.name)
		}
	}

	// The instances are the same as those listed per service.
	var want []service.Instance

	for _, name := range []string{dex, tempo} {
		instances, err := svc.Instances(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}

		want = append(want, instances.Items...)
	}

	if !reflect.DeepEqual(list.Items, want) {
		t.Fatalf("got %+v, want %+v", list.Items, want)
	}
}

func TestServiceNotFound(t *testing.T) {
	t.Parallel()

	svc := newTestService()

	_, err := svc.Get(t.Context(), "nope")
	if !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("got error %v, want %v", err, service.ErrNotFound)
	}

	_, err = svc.Instances(t.Context(), "nope")
	if !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("got error %v, want %v", err, service.ErrNotFound)
	}
}

func TestRouter(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	service.NewRouter(newTestService()).Register(mux)

	tests := []struct {
		name        string
		path        string
		status      int
		contentType string
	}{
		{name: "list", path: "/api/v1/services", status: http.StatusOK, contentType: contentJSON},
		{name: "get", path: "/api/v1/services/tempo", status: http.StatusOK, contentType: contentJSON},
		{
			name:        "instances",
			path:        "/api/v1/services/dex/instances",
			status:      http.StatusOK,
			contentType: contentJSON,
		},
		{
			name:        "missing",
			path:        "/api/v1/services/nope",
			status:      http.StatusNotFound,
			contentType: "application/problem+json",
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, testCase.path, nil))

			if rec.Code != testCase.status {
				t.Fatalf("got status %d, want %d: %s", rec.Code, testCase.status, rec.Body)
			}

			if got := rec.Header().Get("Content-Type"); got != testCase.contentType {
				t.Fatalf("got content type %q, want %q", got, testCase.contentType)
			}

			if !json.Valid(rec.Body.Bytes()) {
				t.Fatalf("invalid JSON: %s", rec.Body)
			}
		})
	}
}
