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
)

const (
	dex         = "dex"
	dexBase     = "deploy/services/dex/00-base.yml"
	dexCPH02    = "deploy/clusters/prd-cph02/platform/dex.yml"
	dexHEL01    = "deploy/clusters/stg-hel01/platform/dex.yml"
	contentJSON = "application/json"
	cph02       = "prd-cph02"
)

// staticSource serves a fixed snapshot.
type staticSource struct {
	files fstest.MapFS
}

func (s staticSource) Snapshot(context.Context) (*configuration.Snapshot, error) {
	return &configuration.Snapshot{FS: s.files, Revision: configuration.Revision{Commit: "abc"}}, nil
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
		dexCPH02:                                         release(dex, "1.2.0"),
		dexHEL01:                                         release(dex, "1.3.0"),
		"deploy/clusters/prd-cph02/monitoring/tempo.yml": release("tempo", "0.1.2"),
	}}))
}

func TestServiceList(t *testing.T) {
	t.Parallel()

	services, err := newTestService().List(t.Context())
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
		{name: "tempo", instances: 1, clusters: []string{cph02}, valueFiles: 0},
		{name: "unused", instances: 0, clusters: []string{}, valueFiles: 1},
	}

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

			if got.Status.Revision != "abc" {
				t.Errorf("got revision %q, want %q", got.Status.Revision, "abc")
			}
		})
	}
}

func TestServiceInstances(t *testing.T) {
	t.Parallel()

	instances, err := newTestService().Instances(t.Context(), dex)
	if err != nil {
		t.Fatal(err)
	}

	want := []service.InstanceSpec{
		{
			Service:     dex,
			Cluster:     cph02,
			Environment: "prd",
			Location:    "cph02",
			Tenant:      "platform",
			Chart:       service.ChartReference{Name: dex, Tag: "1.2.0"},
			ReleaseFile: dexCPH02,
			ValueFiles: []string{
				dexBase,
				"deploy/services/dex/10-env-prd.yml",
				dexCPH02,
			},
		},
		{
			Service:     dex,
			Cluster:     "stg-hel01",
			Environment: "stg",
			Location:    "hel01",
			Tenant:      "platform",
			Chart:       service.ChartReference{Name: dex, Tag: "1.3.0"},
			ReleaseFile: dexHEL01,
			ValueFiles: []string{
				dexBase,
				"deploy/services/dex/20-cluster-stg-hel01.yml",
				dexHEL01,
			},
		},
	}

	if len(instances) != len(want) {
		t.Fatalf("got %d instances, want %d", len(instances), len(want))
	}

	for index, instance := range instances {
		if !reflect.DeepEqual(instance.Spec, want[index]) {
			t.Errorf("instance %d: got %+v, want %+v", index, instance.Spec, want[index])
		}

		if instance.Metadata.Name != instance.Spec.Cluster+"/"+instance.Spec.Tenant {
			t.Errorf("instance %d: got name %q", index, instance.Metadata.Name)
		}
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
