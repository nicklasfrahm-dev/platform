package apidocs

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
)

// maxDepth limits how deep schemas are expanded, should a schema nest itself
// through anonymous schemas, which cannot be detected by name.
const maxDepth = 16

// Field documents a schema, as the root of a body or a property of an object.
type Field struct {
	// Name is the name of the property, empty for roots and items.
	Name string
	// Type describes the type, such as string, Cluster, array[Node] or
	// map[string].
	Type string
	// Ref is the component schema that the type links to, if any.
	Ref         string
	Format      string
	Required    bool
	Description string
	Enum        []string
	Example     string
	// Fields are the properties of an object, or of the items or values of
	// an array or a map.
	Fields []Field
}

// newField documents a schema. Seen are the component schemas the field is
// nested in, which are not expanded again.
func newField(name string, ref *openapi3.SchemaRef, required bool, seen []string) Field {
	field := Field{Name: name, Required: required, Type: "any"}

	if ref == nil || ref.Value == nil || len(seen) > maxDepth {
		return field
	}

	schema := ref.Value
	field.Description = schema.Description

	// A single allOf overrides the description of the schema it refers to.
	if len(schema.AllOf) == 1 && len(schema.Properties) == 0 && typeOf(schema) == "" {
		inner := newField(name, schema.AllOf[0], required, seen)
		inner.Description = cmp.Or(field.Description, inner.Description)

		return inner
	}

	refName := schemaName(ref)
	expand := !slices.Contains(seen, refName)

	if refName != "" {
		seen = append(slices.Clip(seen), refName)
	}

	field.Format = schema.Format
	field.Enum = enum(schema.Enum)

	if schema.Example != nil {
		field.Example = fmt.Sprint(schema.Example)
	}

	field.setType(schema, refName, expand, seen)

	return field
}

// setType describes the type of the schema, which is the component schema
// refName if it is set, and documents its fields unless expand is unset.
func (f *Field) setType(schema *openapi3.Schema, refName string, expand bool, seen []string) {
	switch typ := typeOf(schema); typ {
	case openapi3.TypeArray:
		items := newField("", schema.Items, false, seen)
		f.Type = "array[" + items.Type + "]"
		f.Ref = items.Ref
		f.Enum = items.Enum
		f.Fields = items.Fields
	case openapi3.TypeObject:
		f.setObjectType(schema, refName, expand, seen)
	default:
		f.Type = cmp.Or(refName, typ, "any")
		f.Ref = refName
	}
}

// setObjectType describes an object, which is a map if it only has
// additional properties.
func (f *Field) setObjectType(schema *openapi3.Schema, refName string, expand bool, seen []string) {
	f.Type = cmp.Or(refName, openapi3.TypeObject)
	f.Ref = refName

	if additional := schema.AdditionalProperties.Schema; additional != nil && len(schema.Properties) == 0 {
		values := newField("", additional, false, seen)
		f.Type = cmp.Or(refName, "map["+values.Type+"]")
		f.Ref = cmp.Or(refName, values.Ref)
		f.Fields = values.Fields
	}

	if !expand {
		return
	}

	for _, property := range properties(schema) {
		required := slices.Contains(schema.Required, property)
		f.Fields = append(f.Fields, newField(property, schema.Properties[property], required, seen))
	}
}

// schemaName returns the name of the component schema that ref refers to.
func schemaName(ref *openapi3.SchemaRef) string {
	name, _ := strings.CutPrefix(ref.Ref, schemaPrefix)
	if name == ref.Ref {
		return ""
	}

	return name
}

// typeOf returns the type of a schema, inferring objects and arrays from
// their keywords if the type is not declared.
func typeOf(schema *openapi3.Schema) string {
	if schema.Type != nil {
		if types := schema.Type.Slice(); len(types) > 0 {
			return types[0]
		}
	}

	switch {
	case len(schema.Properties) > 0 || schema.AdditionalProperties.Schema != nil:
		return openapi3.TypeObject
	case schema.Items != nil:
		return openapi3.TypeArray
	default:
		return ""
	}
}

// properties returns the names of the properties of an object: the required
// ones in the order they are required in, followed by the others in
// alphabetical order. The order of the specification is lost when it is
// parsed, but resources list apiVersion, kind and metadata as required first.
func properties(schema *openapi3.Schema) []string {
	names := make([]string, 0, len(schema.Properties))

	for _, name := range schema.Required {
		if _, ok := schema.Properties[name]; ok && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}

	for _, name := range sortedKeys(schema.Properties) {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}

	return names
}

func enum(values []any) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		result = append(result, fmt.Sprint(value))
	}

	return result
}

// object is a JSON object that keeps the order of its members.
type object []member

type member struct {
	key   string
	value any
}

// MarshalJSON encodes the members in their order.
func (o object) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer

	buf.WriteByte('{')

	for i, entry := range o {
		if i > 0 {
			buf.WriteByte(',')
		}

		key, err := encode(entry.key)
		if err != nil {
			return nil, err
		}

		value, err := encode(entry.value)
		if err != nil {
			return nil, err
		}

		buf.Write(key)
		buf.WriteByte(':')
		buf.Write(value)
	}

	buf.WriteByte('}')

	return buf.Bytes(), nil
}

// example generates an example of a schema from the examples, defaults and
// first enum values of the schema and its properties. Other values are
// placeholders of their type.
func example(ref *openapi3.SchemaRef, seen []string) any {
	seen, ok := visit(ref, seen)
	if !ok {
		return nil
	}

	schema := ref.Value

	switch {
	case schema.Example != nil:
		return ordered(schema.Example, ref)
	case schema.Default != nil:
		return schema.Default
	case len(schema.Enum) > 0:
		return schema.Enum[0]
	case len(schema.AllOf) > 0 && typeOf(schema) == "":
		return example(schema.AllOf[0], seen)
	default:
		return typeExample(schema, seen)
	}
}

// ordered orders the members of the objects of an example like the
// properties of their schema, as the order of the specification is lost when
// it is parsed. Members that are not properties follow in alphabetical order.
func ordered(value any, ref *openapi3.SchemaRef) any {
	if ref == nil || ref.Value == nil {
		return value
	}

	schema := ref.Value
	if len(schema.AllOf) == 1 && typeOf(schema) == "" {
		return ordered(value, schema.AllOf[0])
	}

	switch typed := value.(type) {
	case map[string]any:
		return orderedObject(typed, schema)
	case []any:
		items := make([]any, 0, len(typed))
		for _, item := range typed {
			items = append(items, ordered(item, schema.Items))
		}

		return items
	default:
		return value
	}
}

// orderedObject orders the members of an object like the properties of its
// schema.
func orderedObject(members map[string]any, schema *openapi3.Schema) object {
	result := make(object, 0, len(members))

	for _, name := range properties(schema) {
		if value, ok := members[name]; ok {
			result = append(result, member{key: name, value: ordered(value, schema.Properties[name])})
		}
	}

	for _, name := range sortedKeys(members) {
		if _, ok := schema.Properties[name]; !ok {
			result = append(result, member{key: name, value: ordered(members[name], schema.AdditionalProperties.Schema)})
		}
	}

	return result
}

// visit marks the component schema that ref refers to as seen. It
// reports false if the schema is empty, was seen already or is nested too
// deep.
func visit(ref *openapi3.SchemaRef, seen []string) ([]string, bool) {
	if ref == nil || ref.Value == nil || len(seen) > maxDepth {
		return seen, false
	}

	name := schemaName(ref)
	if name == "" {
		return seen, true
	}

	if slices.Contains(seen, name) {
		return seen, false
	}

	return append(slices.Clip(seen), name), true
}

// typeExample generates an example of a schema from its type.
func typeExample(schema *openapi3.Schema, seen []string) any {
	switch typeOf(schema) {
	case openapi3.TypeObject:
		return objectExample(schema, seen)
	case openapi3.TypeArray:
		return []any{example(schema.Items, seen)}
	case openapi3.TypeString:
		return stringExample(schema.Format)
	case openapi3.TypeInteger, openapi3.TypeNumber:
		return 0
	case openapi3.TypeBoolean:
		return true
	default:
		return nil
	}
}

// objectExample generates an example of an object, which has a single key
// if it is a map.
func objectExample(schema *openapi3.Schema, seen []string) any {
	if additional := schema.AdditionalProperties.Schema; additional != nil && len(schema.Properties) == 0 {
		return object{{key: "key", value: example(additional, seen)}}
	}

	// Properties that nest a schema in itself have no example.
	members := object{}

	for _, name := range properties(schema) {
		if value := example(schema.Properties[name], seen); value != nil {
			members = append(members, member{key: name, value: value})
		}
	}

	return members
}

func stringExample(format string) string {
	switch format {
	case "date":
		return "2026-01-01"
	case "date-time":
		return "2026-01-01T00:00:00Z"
	case "uri", "url":
		return "https://example.com"
	case "email":
		return "user@example.com"
	default:
		return "string"
	}
}

// marshalExample encodes an example as indented JSON, or returns an empty
// string if there is none.
func marshalExample(value any) string {
	if value == nil {
		return ""
	}

	data, err := encode(value)
	if err != nil {
		return ""
	}

	var buf bytes.Buffer

	err = json.Indent(&buf, data, "", "  ")
	if err != nil {
		return ""
	}

	return buf.String()
}

// encode encodes a value as JSON without escaping HTML, as examples are
// shown as text.
func encode(value any) ([]byte, error) {
	var buf bytes.Buffer

	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)

	err := encoder.Encode(value)
	if err != nil {
		return nil, fmt.Errorf("failed to encode example: %w", err)
	}

	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}
