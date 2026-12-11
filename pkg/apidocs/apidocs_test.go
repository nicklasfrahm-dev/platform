package apidocs_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/nicklasfrahm-dev/platform/pkg/api"
	"github.com/nicklasfrahm-dev/platform/pkg/apidocs"
)

const testSpec = `
openapi: 3.0.3
info:
  title: Test API
  version: v1
security:
  - bearer: []
tags:
  - name: widget
    x-displayName: Widgets
    description: Widgets of the test.
paths:
  /widgets/{name}:
    parameters:
      - name: name
        in: path
        required: true
        schema:
          type: string
          example: my widget
    get:
      tags: [widget]
      operationId: getWidget
      parameters:
        - name: verbose
          in: query
          schema:
            type: boolean
        - name: view
          in: query
          required: true
          schema:
            type: string
      responses:
        "200":
          description: The widget.
          content:
            application/json:
              schema:
                $ref: "#/components/schemas/Widget"
        default:
          description: A problem.
          content:
            application/problem+json:
              schema:
                $ref: "#/components/schemas/Problem"
              examples:
                missing:
                  summary: The widget does not exist.
                  value: {detail: widget not found, title: Not Found, status: 404}
                denied:
                  value: {status: 403, title: Forbidden}
  /widgets:
    post:
      tags: [widget]
      operationId: createWidget
      security: []
      requestBody:
        required: true
        content:
          application/json:
            schema:
              $ref: "#/components/schemas/Widget"
      responses:
        "201":
          description: The widget.
          content:
            text/plain:
              schema:
                type: string
components:
  securitySchemes:
    bearer:
      type: http
      scheme: bearer
  schemas:
    Widget:
      type: object
      required: [kind, name]
      properties:
        size:
          type: integer
        name:
          type: string
          example: it's mine
        kind:
          type: string
          enum: [round, square]
        labels:
          type: object
          additionalProperties:
            type: string
        parts:
          type: array
          items:
            $ref: "#/components/schemas/Part"
        enabled:
          type: boolean
        parent:
          description: The widget this widget is part of.
          allOf:
            - $ref: "#/components/schemas/Widget"
    Problem:
      type: object
      required: [title, status]
      properties:
        title:
          type: string
        status:
          type: integer
        detail:
          type: string
    Part:
      type: object
      properties:
        createdAt:
          type: string
          format: date-time
`

const (
	// parentField nests the widget in itself.
	parentField = "parent"
	// languageCurl selects the samples for cURL.
	languageCurl = "curl"
)

func newReference(t *testing.T) *apidocs.Reference {
	t.Helper()

	doc, err := openapi3.NewLoader().LoadFromData([]byte(testSpec))
	if err != nil {
		t.Fatalf("LoadFromData() error = %v", err)
	}

	ref, err := apidocs.New(doc)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	return ref
}

func TestNew(t *testing.T) {
	t.Parallel()

	ref := newReference(t)

	if len(ref.Groups) != 1 || ref.Groups[0].Name != "Widgets" {
		t.Fatalf("Groups = %+v, want one group named Widgets", ref.Groups)
	}

	ids := make([]string, 0, len(ref.Groups[0].Operations))
	for _, operation := range ref.Groups[0].Operations {
		ids = append(ids, operation.ID)
	}

	if want := []string{"createWidget", "getWidget"}; !slices.Equal(ids, want) {
		t.Errorf("operations = %v, want %v sorted by path", ids, want)
	}

	get, ok := ref.Operation("getWidget")
	if !ok {
		t.Fatal("Operation(getWidget) not found")
	}

	if !get.Secured {
		t.Error("getWidget is not secured, want the global security")
	}

	statuses := make([]string, 0, len(get.Responses))
	for _, response := range get.Responses {
		statuses = append(statuses, response.Status)
	}

	if want := []string{"200", "default"}; !slices.Equal(statuses, want) {
		t.Errorf("statuses = %v, want %v", statuses, want)
	}

	create, _ := ref.Operation("createWidget")
	if create.Secured {
		t.Error("createWidget is secured, want its empty security to override")
	}
}

func TestSchemaFields(t *testing.T) {
	t.Parallel()

	ref := newReference(t)

	widget, ok := ref.Schema("Widget")
	if !ok {
		t.Fatal("Schema(Widget) not found")
	}

	types := make(map[string]string)
	refs := make(map[string]string)

	names := make([]string, 0, len(widget.Schema.Fields))

	for _, field := range widget.Schema.Fields {
		names = append(names, field.Name)
		types[field.Name] = field.Type
		refs[field.Name] = field.Ref
	}

	// Required properties come first, in the order they are required in.
	want := []string{"kind", "name", "enabled", "labels", parentField, "parts", "size"}
	if !slices.Equal(names, want) {
		t.Errorf("fields = %v, want %v", names, want)
	}

	tests := []struct {
		field    string
		wantType string
		wantRef  string
	}{
		{field: "kind", wantType: "string"},
		{field: "labels", wantType: "map[string]"},
		{field: "parts", wantType: "array[Part]", wantRef: "Part"},
		{field: parentField, wantType: "Widget", wantRef: "Widget"},
		{field: "size", wantType: "integer"},
	}

	for _, testCase := range tests {
		if types[testCase.field] != testCase.wantType || refs[testCase.field] != testCase.wantRef {
			t.Errorf("%s = %q linking %q, want %q linking %q",
				testCase.field, types[testCase.field], refs[testCase.field], testCase.wantType, testCase.wantRef)
		}
	}
}

func TestSchemaFieldsNesting(t *testing.T) {
	t.Parallel()

	ref := newReference(t)
	widget, _ := ref.Schema("Widget")

	for _, field := range widget.Schema.Fields {
		if field.Name != parentField {
			continue
		}

		if len(field.Fields) != 0 {
			t.Error("parent expands the widget it is nested in")
		}

		if field.Description != "The widget this widget is part of." {
			t.Errorf("parent description = %q, want the one next to allOf", field.Description)
		}
	}
}

func TestExample(t *testing.T) {
	t.Parallel()

	ref := newReference(t)
	widget, _ := ref.Schema("Widget")

	want := `{
  "kind": "round",
  "name": "it's mine",
  "enabled": true,
  "labels": {
    "key": "string"
  },
  "parts": [
    {
      "createdAt": "2026-01-01T00:00:00Z"
    }
  ],
  "size": 0
}`
	if widget.Example != want {
		t.Errorf("Example =\n%s\nwant\n%s", widget.Example, want)
	}
}

type sampleTest struct {
	name      string
	operation apidocs.Operation
	values    apidocs.Values
	language  string
	contains  []string
	excludes  []string
}

// valueSampleTests checks samples with values entered by a user.
func valueSampleTests(get, create apidocs.Operation) []sampleTest {
	body := `{"name":"mine"}`
	partial := `{"name":`

	return []sampleTest{
		{
			name:      "values replace examples",
			operation: get,
			values:    apidocs.Values{Params: map[string]string{"path.name": "a/b", "query.verbose": "true"}},
			language:  languageCurl,
			contains:  []string{"/widgets/a%2Fb?verbose=true&view=<view>"},
		},
		{
			name:      "bodies are indented",
			operation: create,
			values:    apidocs.Values{Body: &body},
			language:  "go",
			contains:  []string{"strings.NewReader(`{\n  \"name\": \"mine\"\n}`)"},
		},
		{
			name:      "invalid bodies are kept",
			operation: create,
			values:    apidocs.Values{Body: &partial},
			language:  languageCurl,
			contains:  []string{`--data '{"name":'`},
		},
	}
}

// sampleTests checks the samples of a request with a JSON response and
// parameters, and of one with a JSON body and a text response.
func sampleTests(get, create apidocs.Operation) []sampleTest {
	return append(valueSampleTests(get, create), []sampleTest{
		{
			name:      "curl fills in parameters",
			operation: get,
			language:  languageCurl,
			contains: []string{
				"curl --request GET",
				"--url 'https://up.example.com/widgets/my%20widget?view=<view>'",
				`--header "Authorization: Bearer $UP_TOKEN"`,
			},
			excludes: []string{"verbose"},
		},
		{
			name:      "curl escapes quotes of the body",
			operation: create,
			language:  languageCurl,
			contains:  []string{`"name": "it'\''s mine"`, "--header 'Content-Type: application/json'"},
			excludes:  []string{"Authorization"},
		},
		{
			name:      "javascript parses JSON responses",
			operation: get,
			language:  "javascript",
			contains:  []string{"Authorization: `Bearer ${process.env.UP_TOKEN}`", "await response.json()"},
		},
		{
			name:      "javascript reads text responses",
			operation: create,
			language:  "javascript",
			contains:  []string{"body: JSON.stringify({", `method: "POST"`, "await response.text()"},
		},
		{
			name:      "python uses Python literals",
			operation: create,
			language:  "python",
			contains:  []string{`"enabled": True`, "json={", "print(response.text)"},
			excludes:  []string{"import os", "true"},
		},
		{
			name:      "go sends the body",
			operation: create,
			language:  "go",
			contains: []string{
				`http.NewRequest(http.MethodPost, "https://up.example.com/widgets", body)`,
				"strings.NewReader(`{",
			},
			excludes: []string{`"os"`},
		},
		{
			name:      "go sends the token",
			operation: get,
			language:  "go",
			contains:  []string{`os.Getenv("UP_TOKEN")`, "http.MethodGet"},
			excludes:  []string{`"strings"`},
		},
	}...)
}

func TestSamples(t *testing.T) {
	t.Parallel()

	ref := newReference(t)
	get, _ := ref.Operation("getWidget")
	create, _ := ref.Operation("createWidget")

	for _, testCase := range sampleTests(get, create) {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			var code string

			for _, sample := range testCase.operation.Samples("https://up.example.com/", testCase.values) {
				if sample.Language.ID == testCase.language {
					code = sample.Code
				}
			}

			for _, want := range testCase.contains {
				if !strings.Contains(code, want) {
					t.Errorf("sample does not contain %q:\n%s", want, code)
				}
			}

			for _, unwanted := range testCase.excludes {
				if strings.Contains(code, unwanted) {
					t.Errorf("sample contains %q:\n%s", unwanted, code)
				}
			}
		})
	}
}

func TestHighlightJSON(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		src  string
		want []apidocs.Token
	}{
		{
			name: "object",
			src:  `{"a": "b\"c", "n": -1.5e3, "t": null}`,
			want: []apidocs.Token{
				{Kind: apidocs.TokenPlain, Text: "{"},
				{Kind: apidocs.TokenKey, Text: `"a"`},
				{Kind: apidocs.TokenPlain, Text: ": "},
				{Kind: apidocs.TokenString, Text: `"b\"c"`},
				{Kind: apidocs.TokenPlain, Text: ", "},
				{Kind: apidocs.TokenKey, Text: `"n"`},
				{Kind: apidocs.TokenPlain, Text: ": "},
				{Kind: apidocs.TokenNumber, Text: "-1.5e3"},
				{Kind: apidocs.TokenPlain, Text: ", "},
				{Kind: apidocs.TokenKey, Text: `"t"`},
				{Kind: apidocs.TokenPlain, Text: ": "},
				{Kind: apidocs.TokenLiteral, Text: "null"},
				{Kind: apidocs.TokenPlain, Text: "}"},
			},
		},
		{
			name: "unterminated string",
			src:  `["a`,
			want: []apidocs.Token{
				{Kind: apidocs.TokenPlain, Text: "["},
				{Kind: apidocs.TokenString, Text: `"a`},
			},
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got := apidocs.HighlightJSON(testCase.src)
			if !slices.Equal(got, testCase.want) {
				t.Errorf("HighlightJSON() = %+v, want %+v", got, testCase.want)
			}
		})
	}
}

// TestAPI documents the API of up, so that its specification stays
// renderable.
func TestAPI(t *testing.T) {
	t.Parallel()

	doc, err := api.Load(t.Context())
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	ref, err := apidocs.New(doc)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	for _, group := range ref.Groups {
		if len(group.Operations) == 0 {
			t.Errorf("tag %s has no operations", group.Tag)
		}

		for _, operation := range group.Operations {
			for _, response := range operation.Responses {
				if response.Schema != nil && strings.HasSuffix(response.ContentType, "json") && len(response.Examples) == 0 {
					t.Errorf("%s responds %s without an example", operation.ID, response.Status)
				}
			}
		}
	}
}

func TestResponseExamples(t *testing.T) {
	t.Parallel()

	ref := newReference(t)
	get, _ := ref.Operation("getWidget")

	var problem apidocs.Response

	for _, response := range get.Responses {
		if response.Status == "default" {
			problem = response
		}
	}

	labels := make([]string, 0, len(problem.Examples))
	for _, example := range problem.Examples {
		labels = append(labels, example.Label)
	}

	if want := []string{"403", "404"}; !slices.Equal(labels, want) {
		t.Fatalf("labels = %v, want %v sorted by status", labels, want)
	}

	missing := problem.Examples[1]
	if missing.Summary != "The widget does not exist." {
		t.Errorf("Summary = %q, want the summary of the example", missing.Summary)
	}

	// The members follow the order of the properties of the schema.
	want := "{\n  \"title\": \"Not Found\",\n  \"status\": 404,\n  \"detail\": \"widget not found\"\n}"
	if missing.JSON != want {
		t.Errorf("JSON =\n%s\nwant\n%s", missing.JSON, want)
	}
}
