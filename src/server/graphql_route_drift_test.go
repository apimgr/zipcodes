package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	graphqlapi "github.com/apimgr/zipcodes/src/graphql"
	"github.com/apimgr/zipcodes/src/swagger"
	gql "github.com/graphql-go/graphql"
)

func TestGraphQLFieldsMatchIDEAAPIInventory(t *testing.T) {
	root := projectRoot(t)
	idea := readProjectFile(t, root, "IDEA.md")
	var openAPI struct {
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
			Parameters  []struct {
				Name     string `json:"name"`
				In       string `json:"in"`
				Required bool   `json:"required"`
				Schema   struct {
					Type string `json:"type"`
				} `json:"schema"`
			} `json:"parameters"`
		} `json:"paths"`
	}
	if err := json.Unmarshal([]byte(readProjectFile(t, root, "src/swagger/openapi.json")), &openAPI); err != nil {
		t.Fatal(err)
	}
	schema, err := graphqlapi.NewSchema(nil, "en")
	if err != nil {
		t.Fatal(err)
	}
	fields := schema.QueryType().Fields()
	lines := strings.Split(idea, "\n")
	inInventory := false
	header := map[string]int{}
	var problems []string
	rows := 0
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "### ") {
			inInventory = strings.TrimSpace(strings.TrimPrefix(trimmed, "### ")) == "API routes"
			header = map[string]int{}
			continue
		}
		if !inInventory || !strings.HasPrefix(trimmed, "|") || isMarkdownSeparator(trimmed) {
			continue
		}
		cells := splitMarkdownRow(trimmed)
		if len(header) == 0 {
			for index, cell := range cells {
				name := strings.ToLower(strings.Trim(strings.TrimSpace(cell), "`* "))
				header[name] = index
			}
			for _, required := range []string{"path", "method", "graphql field"} {
				if _, exists := header[required]; !exists {
					problems = append(problems, fmt.Sprintf("IDEA API route table is missing the %q column", required))
				}
			}
			continue
		}
		if len(header) == 0 {
			continue
		}
		index := func(name string) int { return header[name] }
		if index("path") >= len(cells) || index("method") >= len(cells) || index("graphql field") >= len(cells) {
			problems = append(problems, "IDEA API route row has fewer cells than its header")
			continue
		}
		path := strings.Trim(strings.TrimSpace(cells[index("path")]), "`")
		method := strings.Trim(strings.TrimSpace(cells[index("method")]), "`")
		field := strings.TrimSpace(cells[index("graphql field")])
		if !strings.HasPrefix(path, "/api/{api_version}") {
			continue
		}
		rows++
		operationPath := strings.TrimPrefix(path, "/api/{api_version}")
		if operationPath == "" {
			operationPath = "/"
		}
		operationID := swagger.APIOperationID(method, operationPath)
		documented, exists := openAPI.Paths[operationPath][strings.ToLower(method)]
		if !exists {
			problems = append(problems, fmt.Sprintf("%s %s is missing from the OpenAPI snapshot", method, path))
			continue
		}
		if documented.OperationID != operationID {
			problems = append(problems, fmt.Sprintf("%s %s has OpenAPI operationId %q; expected %q", method, path, documented.OperationID, operationID))
		}
		want := graphQLFieldName(operationID)
		if strings.HasPrefix(field, "-") {
			if fields[want] != nil {
				problems = append(problems, fmt.Sprintf("%s %s declares no GraphQL field but Query.%s exists", method, path, want))
			}
			continue
		}
		field = strings.Trim(field, "` ")
		if field != want {
			problems = append(problems, fmt.Sprintf("%s %s declares GraphQL field %q; operationId requires %q", method, path, field, want))
		}
		if fields[field] == nil {
			problems = append(problems, fmt.Sprintf("%s %s declares missing GraphQL Query.%s", method, path, field))
			continue
		}
		if method == "GET" {
			arguments := make(map[string]*gql.Argument, len(fields[field].Args))
			for _, argument := range fields[field].Args {
				arguments[argument.Name()] = argument
			}
			for _, parameter := range documented.Parameters {
				if parameter.In != "path" && parameter.In != "query" {
					continue
				}
				argument, found := arguments[parameter.Name]
				if !found {
					problems = append(problems, fmt.Sprintf("Query.%s is missing OpenAPI %s parameter %q", field, parameter.In, parameter.Name))
					continue
				}
				typeName := map[string]string{"string": "String", "integer": "Int", "number": "Float", "boolean": "Boolean"}[parameter.Schema.Type]
				if typeName == "" {
					problems = append(problems, fmt.Sprintf("OpenAPI parameter %q has unsupported GraphQL type %q", parameter.Name, parameter.Schema.Type))
					continue
				}
				if parameter.Required || parameter.In == "path" {
					typeName += "!"
				}
				if argument.Type.String() != typeName {
					problems = append(problems, fmt.Sprintf("Query.%s(%s:) has type %s; OpenAPI requires %s", field, parameter.Name, argument.Type.String(), typeName))
				}
			}
			for name := range arguments {
				found := false
				for _, parameter := range documented.Parameters {
					if parameter.In == "path" || parameter.In == "query" {
						found = found || parameter.Name == name
					}
				}
				if !found {
					problems = append(problems, fmt.Sprintf("Query.%s has argument %q absent from OpenAPI path/query parameters", field, name))
				}
			}
		}
	}
	if rows == 0 {
		problems = append(problems, "IDEA API route inventory has no GraphQL-checked versioned API rows")
	}
	if len(problems) > 0 {
		t.Fatalf("GraphQL route inventory drift:\n- %s", strings.Join(problems, "\n- "))
	}
}

func TestTemplateAPIRootOperationMapsToTypedGraphQLField(t *testing.T) {
	operationID := swagger.APIOperationID("get", "/")
	fieldName := graphQLFieldName(operationID)
	if operationID != "getApiRoot" || fieldName != "apiRoot" {
		t.Fatalf("API-root GraphQL mapping = operation %q, field %q", operationID, fieldName)
	}
	schema, err := graphqlapi.NewSchema(nil, "en")
	if err != nil {
		t.Fatal(err)
	}
	field := schema.QueryType().Fields()[fieldName]
	if field == nil {
		t.Fatalf("template API-root operation %q has no Query.%s field", operationID, fieldName)
	}
	result, ok := field.Type.(*gql.Object)
	if !ok || result.Name() != "APIRootData" {
		t.Fatalf("Query.%s result = %s, want APIRootData", fieldName, field.Type.String())
	}
}

func graphQLFieldName(operationID string) string {
	original := operationID
	for _, prefix := range []string{"get", "list", "read", "fetch"} {
		if strings.HasPrefix(operationID, prefix) {
			operationID = strings.TrimPrefix(operationID, prefix)
			break
		}
	}
	if operationID == "" {
		operationID = original
	}
	return strings.ToLower(operationID[:1]) + operationID[1:]
}

func TestGraphQLFieldNameKeepsVerbWhenPrefixWouldEmptyName(t *testing.T) {
	if got := graphQLFieldName("get"); got != "get" {
		t.Fatalf("field name for operationId get = %q, want get", got)
	}
}

func TestServerAboutGraphQLFieldsMatchOpenAPIDataSchema(t *testing.T) {
	type schemaProperty struct {
		Type       string                    `json:"type"`
		Properties map[string]schemaProperty `json:"properties"`
	}
	var openAPI struct {
		Components struct {
			Schemas map[string]schemaProperty `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal([]byte(readProjectFile(t, projectRoot(t), "src/swagger/openapi.json")), &openAPI); err != nil {
		t.Fatal(err)
	}
	responseSchema, exists := openAPI.Components.Schemas["AboutResponse"]
	if !exists {
		t.Fatal("OpenAPI snapshot is missing AboutResponse")
	}
	dataSchema, exists := responseSchema.Properties["data"]
	if !exists {
		t.Fatal("AboutResponse is missing its data schema")
	}
	schema, err := graphqlapi.NewSchema(nil, "en")
	if err != nil {
		t.Fatal(err)
	}
	field := schema.QueryType().Fields()["serverAbout"]
	object, ok := field.Type.(*gql.Object)
	if !ok || object.Name() != "AboutData" {
		t.Fatalf("Query.serverAbout type = %T %v, want AboutData object", field.Type, field.Type)
	}
	graphqlFields := object.Fields()
	if len(graphqlFields) != len(dataSchema.Properties) {
		t.Fatalf("AboutData has %d fields; OpenAPI data has %d", len(graphqlFields), len(dataSchema.Properties))
	}
	for name, property := range dataSchema.Properties {
		graphqlField, found := graphqlFields[name]
		if !found {
			t.Errorf("AboutData is missing OpenAPI field %q", name)
			continue
		}
		if property.Type != "string" || graphqlField.Type.String() != "String" {
			t.Errorf("AboutData.%s type = %s; OpenAPI type is %q", name, graphqlField.Type.String(), property.Type)
		}
	}
}
