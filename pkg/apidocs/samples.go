package apidocs

import (
	"fmt"
	"net/url"
	"strings"
)

// TokenVariable is the environment variable that holds the bearer token in
// request samples.
const TokenVariable = "UP_TOKEN"

// Language is a language that request samples are written in.
type Language struct {
	ID    string
	Label string
}

// Languages are the languages of the request samples, in the order they are
// offered in.
var Languages = []Language{ //nolint:gochecknoglobals // Constant list of languages.
	{ID: "curl", Label: "cURL"},
	{ID: "javascript", Label: "JavaScript"},
	{ID: "python", Label: "Python"},
	{ID: "go", Label: "Go"},
}

// Sample is a request sample in a language.
type Sample struct {
	Language Language
	Code     string
}

// request holds what every sample sends.
type request struct {
	method      string
	url         string
	secured     bool
	contentType string
	// body is the example of the request body, as indented JSON if the
	// content type is JSON.
	body string
	json bool
	// jsonResponse is set if the successful response is JSON.
	jsonResponse bool
}

// Samples returns samples of a request to the operation in every language.
// The URL is resolved against baseURL, such as https://up.example.com.
func (o Operation) Samples(baseURL string) []Sample {
	req := request{
		method:       o.Method,
		url:          strings.TrimSuffix(baseURL, "/") + o.target(),
		secured:      o.Secured,
		jsonResponse: o.jsonResponse(),
	}

	if o.Body != nil {
		req.contentType = o.Body.ContentType
		req.body = o.Body.Example
		req.json = isJSON(o.Body.ContentType)
	}

	return []Sample{
		{Language: Languages[0], Code: curlSample(req)},
		{Language: Languages[1], Code: javascriptSample(req)},
		{Language: Languages[2], Code: pythonSample(req)},
		{Language: Languages[3], Code: goSample(req)},
	}
}

// target returns the path with the path parameters filled in and the query
// with the required query parameters. Parameters without an example are
// filled in with their name in angle brackets.
func (o Operation) target() string {
	path := o.Path
	query := make([]string, 0, len(o.Parameters))

	for _, param := range o.Parameters {
		value := param.Example
		placeholder := value == ""

		if placeholder {
			value = "<" + param.Name + ">"
		}

		switch param.In {
		case "path":
			if !placeholder {
				value = url.PathEscape(value)
			}

			path = strings.ReplaceAll(path, "{"+param.Name+"}", value)
		case "query":
			if !param.Required {
				continue
			}

			if !placeholder {
				value = url.QueryEscape(value)
			}

			query = append(query, url.QueryEscape(param.Name)+"="+value)
		}
	}

	if len(query) > 0 {
		path += "?" + strings.Join(query, "&")
	}

	return path
}

// jsonResponse reports whether the first successful response is JSON.
func (o Operation) jsonResponse() bool {
	for _, response := range o.Responses {
		if strings.HasPrefix(response.Status, "2") {
			return isJSON(response.ContentType)
		}
	}

	return false
}

func curlSample(req request) string {
	lines := []string{
		"curl --request " + req.method,
		"--url " + shellQuote(req.url),
	}

	if req.secured {
		lines = append(lines, `--header "Authorization: Bearer $`+TokenVariable+`"`)
	}

	if req.contentType != "" {
		lines = append(lines,
			"--header "+shellQuote("Content-Type: "+req.contentType),
			"--data "+shellQuote(req.body))
	}

	return strings.Join(lines, " \\\n  ")
}

// shellQuote quotes a string for POSIX shells.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func javascriptSample(req request) string {
	var code strings.Builder

	fmt.Fprintf(&code, "const response = await fetch(%s, {\n", jsonString(req.url))
	fmt.Fprintf(&code, "  method: %s,\n", jsonString(req.method))

	if req.secured || req.contentType != "" {
		code.WriteString("  headers: {\n")

		if req.secured {
			fmt.Fprintf(&code, "    Authorization: `Bearer ${process.env.%s}`,\n", TokenVariable)
		}

		if req.contentType != "" {
			fmt.Fprintf(&code, "    \"Content-Type\": %s,\n", jsonString(req.contentType))
		}

		code.WriteString("  },\n")
	}

	if req.contentType != "" {
		if req.json {
			fmt.Fprintf(&code, "  body: JSON.stringify(%s),\n", indent(req.body, "  "))
		} else {
			fmt.Fprintf(&code, "  body: %s,\n", jsonString(req.body))
		}
	}

	code.WriteString("});\n\n")

	if req.jsonResponse {
		code.WriteString("console.log(await response.json());")
	} else {
		code.WriteString("console.log(await response.text());")
	}

	return code.String()
}

func pythonSample(req request) string {
	var code strings.Builder

	if req.secured {
		code.WriteString("import os\n\n")
	}

	code.WriteString("import requests\n\n")
	fmt.Fprintf(&code, "response = requests.request(\n    %s,\n    %s,\n", jsonString(req.method), jsonString(req.url))

	headers := make([]string, 0, 2) //nolint:mnd // Authorization and Content-Type.
	if req.secured {
		headers = append(headers, fmt.Sprintf(`"Authorization": f"Bearer {os.environ['%s']}"`, TokenVariable))
	}

	if req.contentType != "" && !req.json {
		headers = append(headers, `"Content-Type": `+jsonString(req.contentType))
	}

	if len(headers) > 0 {
		fmt.Fprintf(&code, "    headers={%s},\n", strings.Join(headers, ", "))
	}

	if req.contentType != "" {
		if req.json {
			// requests sets the content type of JSON bodies.
			fmt.Fprintf(&code, "    json=%s,\n", indent(pythonLiteral(req.body), "    "))
		} else {
			fmt.Fprintf(&code, "    data=%s,\n", jsonString(req.body))
		}
	}

	code.WriteString(")\nresponse.raise_for_status()\n\n")

	if req.jsonResponse {
		code.WriteString("print(response.json())")
	} else {
		code.WriteString("print(response.text)")
	}

	return code.String()
}

// pythonLiteral turns JSON into a Python literal.
func pythonLiteral(src string) string {
	literals := map[string]string{"true": "True", "false": "False", "null": "None"}

	var code strings.Builder

	for _, token := range HighlightJSON(src) {
		if literal, ok := literals[token.Text]; ok && token.Kind == TokenLiteral {
			code.WriteString(literal)

			continue
		}

		code.WriteString(token.Text)
	}

	return code.String()
}

func goSample(req request) string {
	imports := []string{"fmt", "io", "net/http"}
	if req.secured {
		imports = append(imports, "os")
	}

	body := "nil"

	if req.contentType != "" {
		imports = append(imports, "strings")
		body = "body"
	}

	var code strings.Builder

	code.WriteString("package main\n\nimport (\n")

	for _, pkg := range imports {
		fmt.Fprintf(&code, "\t%q\n", pkg)
	}

	code.WriteString(")\n\nfunc main() {\n")

	if req.contentType != "" {
		fmt.Fprintf(&code, "\tbody := strings.NewReader(%s)\n\n", goString(req.body))
	}

	fmt.Fprintf(&code, "\treq, err := http.NewRequest(%s, %q, %s)\n", goMethod(req.method), req.url, body)
	code.WriteString("\tif err != nil {\n\t\tpanic(err)\n\t}\n\n")

	if req.secured {
		fmt.Fprintf(&code, "\treq.Header.Set(\"Authorization\", \"Bearer \"+os.Getenv(%q))\n", TokenVariable)
	}

	if req.contentType != "" {
		fmt.Fprintf(&code, "\treq.Header.Set(\"Content-Type\", %q)\n", req.contentType)
	}

	if req.secured || req.contentType != "" {
		code.WriteString("\n")
	}

	code.WriteString("\tres, err := http.DefaultClient.Do(req)\n")
	code.WriteString("\tif err != nil {\n\t\tpanic(err)\n\t}\n")
	code.WriteString("\tdefer res.Body.Close()\n\n")
	code.WriteString("\tdata, err := io.ReadAll(res.Body)\n")
	code.WriteString("\tif err != nil {\n\t\tpanic(err)\n\t}\n\n")
	code.WriteString("\tfmt.Println(string(data))\n}")

	return code.String()
}

// goMethod returns the constant of net/http for a method, such as
// http.MethodGet, or the quoted method if there is none.
func goMethod(method string) string {
	switch method {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "TRACE", "CONNECT":
		return "http.Method" + method[:1] + strings.ToLower(method[1:])
	default:
		return fmt.Sprintf("%q", method)
	}
}

// goString quotes a string as a raw string literal if it can, which keeps
// JSON readable.
func goString(s string) string {
	if strings.Contains(s, "`") {
		return fmt.Sprintf("%q", s)
	}

	return "`" + s + "`"
}

// jsonString quotes a string as JSON, which JavaScript and Python accept.
func jsonString(s string) string {
	data, err := encode(s)
	if err != nil {
		// Strings always encode.
		return fmt.Sprintf("%q", s)
	}

	return string(data)
}

// indent indents every line but the first, which continues a line of code.
func indent(s, prefix string) string {
	return strings.ReplaceAll(s, "\n", "\n"+prefix)
}
