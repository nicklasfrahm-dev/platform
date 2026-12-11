// Package apidocs turns an OpenAPI specification into a reference that the web
// interface renders, like Stoplight Elements: the operations grouped by their
// tag, their schemas as trees of fields, examples generated from the schemas
// and request samples in several languages.
package apidocs

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
)

// displayNameExtension names a tag for humans, as in Redoc.
const displayNameExtension = "x-displayName"

// schemaPrefix prefixes the references to component schemas.
const schemaPrefix = "#/components/schemas/"

// errNoOperationID is returned for operations that cannot be linked.
var errNoOperationID = errors.New("operation has no operationId")

// Reference documents an API.
type Reference struct {
	Title       string
	Version     string
	Description string
	// Secured is set if requests need a bearer token.
	Secured bool
	// Groups hold the operations of every tag, in the order of the tags.
	Groups []Group
	// Schemas are the component schemas, sorted by name.
	Schemas []Schema

	operations map[string]Operation
	schemas    map[string]Schema
}

// Group holds the operations of a tag.
type Group struct {
	Tag         string
	Name        string
	Description string
	Operations  []Operation
}

// Operation documents an operation.
type Operation struct {
	ID          string
	Tag         string
	Method      string
	Path        string
	Summary     string
	Description string
	Secured     bool
	Parameters  []Parameter
	Body        *Body
	Responses   []Response
}

// Parameter documents a parameter of an operation.
type Parameter struct {
	Name        string
	In          string
	Description string
	Required    bool
	Type        string
	// Example is the value used in samples, if the specification has one.
	Example string
}

// Body documents the request body of an operation.
type Body struct {
	ContentType string
	Description string
	Required    bool
	Schema      Field
	Example     string
	value       any
}

// Response documents a response of an operation.
type Response struct {
	// Status is the status code or "default".
	Status      string
	Description string
	ContentType string
	// Schema is the content of the response, if it has any.
	Schema *Field
	// Examples are the named examples of JSON content, or one generated from
	// its schema.
	Examples []Example
}

// Example is an example of the content of a response.
type Example struct {
	// ID is unique among the examples of an operation.
	ID string
	// Label names the example by the status it is sent with, such as 401
	// for a problem of the default response, or else by its name.
	Label   string
	Summary string
	JSON    string
}

// Schema documents a component schema.
type Schema struct {
	Name    string
	Schema  Field
	Example string
}

// New documents the operations and schemas of doc. References must be
// resolved, as by openapi3.Loader.
func New(doc *openapi3.T) (*Reference, error) {
	ref := &Reference{
		Secured:    len(doc.Security) > 0,
		operations: make(map[string]Operation),
		schemas:    make(map[string]Schema),
	}

	if doc.Info != nil {
		ref.Title = doc.Info.Title
		ref.Version = doc.Info.Version
		ref.Description = doc.Info.Description
	}

	groups := make(map[string]int, len(doc.Tags))
	for _, tag := range doc.Tags {
		name, _ := tag.Extensions[displayNameExtension].(string)
		groups[tag.Name] = len(ref.Groups)
		ref.Groups = append(ref.Groups, Group{
			Tag:         tag.Name,
			Name:        cmp.Or(name, tag.Name),
			Description: tag.Description,
		})
	}

	operations, err := ref.collectOperations(doc)
	if err != nil {
		return nil, err
	}

	for _, operation := range operations {
		index, ok := groups[operation.Tag]
		if !ok {
			index = len(ref.Groups)
			groups[operation.Tag] = index
			ref.Groups = append(ref.Groups, Group{Tag: operation.Tag, Name: operation.Tag})
		}

		ref.Groups[index].Operations = append(ref.Groups[index].Operations, operation)
		ref.operations[operation.ID] = operation
	}

	if doc.Components != nil {
		for _, name := range sortedKeys(doc.Components.Schemas) {
			// The definition is not a reference, so it is marked as seen to
			// not expand it again in its properties.
			schemaRef := doc.Components.Schemas[name]
			seen := []string{name}
			schema := Schema{
				Name:    name,
				Schema:  newField("", schemaRef, false, seen),
				Example: marshalExample(example(schemaRef, seen)),
			}
			ref.Schemas = append(ref.Schemas, schema)
			ref.schemas[name] = schema
		}
	}

	return ref, nil
}

// Operation returns the operation with the given ID.
func (r *Reference) Operation(id string) (Operation, bool) {
	operation, ok := r.operations[id]

	return operation, ok
}

// Schema returns the component schema with the given name.
func (r *Reference) Schema(name string) (Schema, bool) {
	schema, ok := r.schemas[name]

	return schema, ok
}

// collectOperations documents all operations, sorted by path and method.
// Operations without tags are grouped under "default".
func (r *Reference) collectOperations(doc *openapi3.T) ([]Operation, error) {
	var operations []Operation

	if doc.Paths == nil {
		return nil, nil
	}

	for path, item := range doc.Paths.Map() {
		for method, spec := range item.Operations() {
			if spec.OperationID == "" {
				return nil, fmt.Errorf("%w: %s %s", errNoOperationID, method, path)
			}

			tag := "default"
			if len(spec.Tags) > 0 {
				tag = spec.Tags[0]
			}

			secured := r.Secured
			if spec.Security != nil {
				secured = len(*spec.Security) > 0
			}

			operation := Operation{
				ID:          spec.OperationID,
				Tag:         tag,
				Method:      method,
				Path:        path,
				Summary:     spec.Summary,
				Description: spec.Description,
				Secured:     secured,
				Parameters:  parameters(slices.Concat(item.Parameters, spec.Parameters)),
				Body:        body(spec.RequestBody),
				Responses:   responses(spec.Responses),
			}
			operations = append(operations, operation)
		}
	}

	slices.SortFunc(operations, func(a, b Operation) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), cmp.Compare(methodOrder(a.Method), methodOrder(b.Method)))
	})

	return operations, nil
}

// methodOrder orders methods from reading to deleting.
func methodOrder(method string) int {
	methods := []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"}

	index := slices.Index(methods, method)
	if index < 0 {
		return len(methods)
	}

	return index
}

// parameters documents the parameters in the order path, query, header and
// cookie, keeping their order otherwise.
func parameters(refs openapi3.Parameters) []Parameter {
	params := make([]Parameter, 0, len(refs))

	for _, paramRef := range refs {
		if paramRef == nil || paramRef.Value == nil {
			continue
		}

		param := paramRef.Value
		value := param.Example

		var typ string

		if param.Schema != nil {
			typ = newField("", param.Schema, false, nil).Type

			if value == nil && param.Schema.Value != nil {
				value = param.Schema.Value.Example
			}
		}

		var exampleValue string
		if value != nil {
			exampleValue = fmt.Sprint(value)
		}

		params = append(params, Parameter{
			Name:        param.Name,
			In:          param.In,
			Description: param.Description,
			Required:    param.Required,
			Type:        typ,
			Example:     exampleValue,
		})
	}

	locations := []string{openapi3.ParameterInPath, openapi3.ParameterInQuery, openapi3.ParameterInHeader}

	slices.SortStableFunc(params, func(a, b Parameter) int {
		return cmp.Compare(locationOrder(locations, a.In), locationOrder(locations, b.In))
	})

	return params
}

func locationOrder(locations []string, in string) int {
	index := slices.Index(locations, in)
	if index < 0 {
		return len(locations)
	}

	return index
}

// body documents a request body by its first content type.
func body(ref *openapi3.RequestBodyRef) *Body {
	if ref == nil || ref.Value == nil {
		return nil
	}

	contentType, media := firstContent(ref.Value.Content)
	if media == nil {
		return nil
	}

	value := mediaExample(media)

	return &Body{
		ContentType: contentType,
		Description: ref.Value.Description,
		Required:    ref.Value.Required,
		Schema:      newField("", media.Schema, false, nil),
		Example:     marshalExample(value),
		value:       value,
	}
}

// responses documents the responses, sorted by status with the default
// response last.
func responses(refs *openapi3.Responses) []Response {
	if refs == nil {
		return nil
	}

	statuses := sortedKeys(refs.Map())
	slices.SortFunc(statuses, func(a, b string) int {
		return cmp.Compare(statusOrder(a), statusOrder(b))
	})

	result := make([]Response, 0, len(statuses))

	for _, status := range statuses {
		ref := refs.Map()[status]
		if ref == nil || ref.Value == nil {
			continue
		}

		response := Response{Status: status}
		if ref.Value.Description != nil {
			response.Description = *ref.Value.Description
		}

		contentType, media := firstContent(ref.Value.Content)
		if media != nil {
			response.ContentType = contentType

			if media.Schema != nil {
				schema := newField("", media.Schema, false, nil)
				response.Schema = &schema
			}

			if isJSON(contentType) {
				response.Examples = responseExamples(status, media)
			}
		}

		result = append(result, response)
	}

	return result
}

// statusOrder orders status codes numerically, followed by the default.
func statusOrder(status string) int {
	code, err := strconv.Atoi(status)
	if err != nil {
		return 1000 //nolint:mnd // Past every status code.
	}

	return code
}

// firstContent returns the first content type in alphabetical order, which
// prefers application/json over the others.
func firstContent(content openapi3.Content) (string, *openapi3.MediaType) {
	keys := sortedKeys(content)
	if len(keys) == 0 {
		return "", nil
	}

	return keys[0], content[keys[0]]
}

// responseExamples returns the named examples of the media type of a
// response, sorted by their label, or one generated from its schema.
func responseExamples(status string, media *openapi3.MediaType) []Example {
	if len(media.Examples) == 0 {
		value := mediaExample(media)
		if value == nil {
			return nil
		}

		return []Example{{ID: status, Label: status, JSON: marshalExample(value)}}
	}

	examples := make([]Example, 0, len(media.Examples))

	for _, name := range sortedKeys(media.Examples) {
		ref := media.Examples[name]
		if ref == nil || ref.Value == nil {
			continue
		}

		examples = append(examples, Example{
			ID:      status + "-" + name,
			Label:   exampleLabel(status, name, ref.Value.Value),
			Summary: ref.Value.Summary,
			JSON:    marshalExample(ordered(ref.Value.Value, media.Schema)),
		})
	}

	slices.SortStableFunc(examples, func(a, b Example) int {
		return cmp.Or(cmp.Compare(statusOrder(a.Label), statusOrder(b.Label)), strings.Compare(a.Label, b.Label))
	})

	return examples
}

// exampleLabel labels an example by the status in its value, as problem
// details have, or by its name.
func exampleLabel(status, name string, value any) string {
	if members, ok := value.(map[string]any); ok && members["status"] != nil {
		return fmt.Sprint(members["status"])
	}

	if status == "default" {
		return name
	}

	return status + " " + name
}

// mediaExample returns the example of the media type or generates one from
// its schema.
func mediaExample(media *openapi3.MediaType) any {
	if media.Example != nil {
		return ordered(media.Example, media.Schema)
	}

	return example(media.Schema, nil)
}

// isJSON reports whether the content type is JSON, such as
// application/problem+json.
func isJSON(contentType string) bool {
	return contentType == "application/json" || strings.HasSuffix(contentType, "+json")
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}

	slices.Sort(keys)

	return keys
}
