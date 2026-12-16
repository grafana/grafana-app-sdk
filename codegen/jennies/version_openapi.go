package jennies

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/grafana/codejen"
	"k8s.io/kube-openapi/pkg/spec3"
	"k8s.io/kube-openapi/pkg/validation/spec"

	"github.com/grafana/grafana-app-sdk/codegen"
	"github.com/grafana/grafana-app-sdk/codegen/internal/openapiutil"
)

// VersionOpenAPI generates one OpenAPI 3 document per served version of an app manifest.
// Each document describes everything the version serves: the standard Kubernetes calls for each kind
// (list, create, get, replace, update, delete, deletecollection, and the same for each subresource),
// plus the version's custom routes, with the schemas they reference.
//
// Paths are relative to the version root, /apis/{group}/{version}, which is the document's only server.
type VersionOpenAPI struct{}

var _ codejen.OneToMany[codegen.AppManifest] = &VersionOpenAPI{}

func (*VersionOpenAPI) JennyName() string { return "VersionOpenAPI" }

// Generate returns a JSON file named <group>-<version>.openapi.json for each served version of the manifest.
func (v *VersionOpenAPI) Generate(appManifest codegen.AppManifest) (codejen.Files, error) {
	manifestData, err := buildManifestData(appManifest, false)
	if err != nil {
		return nil, err
	}
	group := manifestData.Group
	if group == "" {
		// Nothing is served without a group
		return nil, nil
	}
	versions := make(map[string]codegen.Version, len(appManifest.Versions()))
	for _, version := range appManifest.Versions() {
		versions[version.Name()] = version
	}

	files := make(codejen.Files, 0, len(manifestData.Versions))
	for _, mv := range manifestData.Versions {
		if !mv.Served {
			continue
		}
		doc, err := buildVersionOpenAPIDocument(group, versions[mv.Name], mv.OpenAPI.Paths, mv.OpenAPI.Components.Schemas)
		if err != nil {
			return nil, fmt.Errorf("version %s: %w", mv.Name, err)
		}
		b, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return nil, err
		}
		files = append(files, codejen.File{
			RelativePath: fmt.Sprintf("%s-%s.openapi.json", group, mv.Name),
			Data:         append(b, '\n'),
			From:         []codejen.NamedJenny{v},
		})
	}
	return files, nil
}

const (
	openAPIStatusSchema = "Status"
	openAPIPatchSchema  = "Patch"

	mediaTypeJSON       = "application/json"
	mediaTypeJSONPatch  = "application/json-patch+json"
	mediaTypeMergePatch = "application/merge-patch+json"
)

// buildVersionOpenAPIDocument assembles the document of a version from its kinds and its already-built
// custom route paths and schemas (the same ones the app manifest carries in its openapi section).
func buildVersionOpenAPIDocument(group string, version codegen.Version, routePaths map[string]spec3.PathProps, routeSchemas map[string]spec.Schema) (*spec3.OpenAPI, error) {
	doc := &spec3.OpenAPI{
		Version: "3.0.0",
		Info: &spec.Info{InfoProps: spec.InfoProps{
			Title:   fmt.Sprintf("%s %s", group, version.Name()),
			Version: version.Name(),
		}},
		Servers: []*spec3.Server{{ServerProps: spec3.ServerProps{URL: fmt.Sprintf("/apis/%s/%s", group, version.Name())}}},
		Paths:   &spec3.Paths{Paths: map[string]*spec3.Path{}},
		Components: &spec3.Components{Schemas: map[string]*spec.Schema{
			openAPIStatusSchema: statusSchema(),
			openAPIPatchSchema:  {SchemaProps: spec.SchemaProps{Type: []string{"object"}, Description: "Patch is a patch body, as the Content-Type header describes."}},
		}},
	}

	paths := make(map[string]spec3.PathProps)
	for _, kind := range version.Kinds() {
		schemas, err := kindResourceSchemas(kind)
		if err != nil {
			return nil, err
		}
		for name, schema := range schemas {
			doc.Components.Schemas[name] = &schema
		}
		doc.Components.Schemas[kind.Kind+"List"] = listSchema(kind.Kind, group, version.Name())
		kindPaths := kindCRUDPaths(kind, subresourceNames(schemas[kind.Kind]))
		for path, props := range kindPaths {
			paths[path] = props
		}
	}
	// Custom routes are merged over the kinds' standard paths, so a route adds to a kind's paths (a subresource, say)
	paths, err := openapiutil.MergePaths(paths, routePaths)
	if err != nil {
		return nil, err
	}
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		props := paths[path]
		doc.Paths.Paths[path] = &spec3.Path{PathProps: props}
	}
	if err := checkUniqueOperationIDs(doc.Paths.Paths); err != nil {
		return nil, err
	}
	for name, schema := range routeSchemas {
		doc.Components.Schemas[name] = &schema
	}
	return doc, nil
}

// subresourceNames are the top-level fields of a kind's resource schema which are served as subresources:
// everything but the fields every object has, and the spec.
func subresourceNames(resource spec.Schema) []string {
	names := make([]string, 0)
	for name := range resource.Properties {
		switch name {
		case keyAPIVersion, keyKind, keyMetadata, keySpec:
		default:
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func kindCRUDPaths(kind codegen.VersionedKind, subresources []string) map[string]spec3.PathProps {
	resource := kindResource(kind)
	prefix := "/" + resource
	namespaced := kind.Scope != "Cluster"
	if namespaced {
		prefix = "/namespaces/{namespace}" + prefix
	}
	var common []*spec3.Parameter
	if namespaced {
		common = append(common, pathParameter("namespace", "object name and auth scope, such as for teams and projects"))
	}
	itemCommon := append(slices.Clone(common), pathParameter("name", "name of the "+kind.Kind))

	ref := schemaRef(kind.Kind)
	list := schemaRef(kind.Kind + "List")
	status := schemaRef(openAPIStatusSchema)
	patch := schemaRef(openAPIPatchSchema)

	paths := map[string]spec3.PathProps{
		prefix: {
			Parameters: common,
			Get:        operation("list"+kind.Kind, "list objects of kind "+kind.Kind, nil, list, listQueryParameters()...),
			Post:       operation("create"+kind.Kind, "create a "+kind.Kind, &ref, ref),
			Delete:     operation("deletecollection"+kind.Kind, "delete collection of "+kind.Kind, nil, status, listQueryParameters()...),
		},
		prefix + "/{name}": {
			Parameters: itemCommon,
			Get:        operation("get"+kind.Kind, "read the specified "+kind.Kind, nil, ref),
			Put:        operation("replace"+kind.Kind, "replace the specified "+kind.Kind, &ref, ref),
			Patch:      patchOperation("update"+kind.Kind, "partially update the specified "+kind.Kind, patch, ref),
			Delete:     operation("delete"+kind.Kind, "delete a "+kind.Kind, nil, status),
		},
	}
	for _, sub := range subresources {
		suffix := exportField(sub)
		paths[prefix+"/{name}/"+sub] = spec3.PathProps{
			Parameters: itemCommon,
			Get:        operation("get"+kind.Kind+suffix, "read "+sub+" of the specified "+kind.Kind, nil, ref),
			Put:        operation("replace"+kind.Kind+suffix, "replace "+sub+" of the specified "+kind.Kind, &ref, ref),
			Patch:      patchOperation("update"+kind.Kind+suffix, "partially update "+sub+" of the specified "+kind.Kind, patch, ref),
		}
	}
	return paths
}

func schemaRef(name string) spec.Schema {
	return spec.Schema{SchemaProps: spec.SchemaProps{Ref: spec.MustCreateRef("#/components/schemas/" + name)}}
}

func pathParameter(name, description string) *spec3.Parameter {
	return &spec3.Parameter{ParameterProps: spec3.ParameterProps{
		Name: name, In: "path", Required: true, Description: description,
		Schema: &spec.Schema{SchemaProps: spec.SchemaProps{Type: []string{"string"}}},
	}}
}

func queryParameter(name, description, typ string) *spec3.Parameter {
	return &spec3.Parameter{ParameterProps: spec3.ParameterProps{
		Name: name, In: "query", Description: description,
		Schema: &spec.Schema{SchemaProps: spec.SchemaProps{Type: []string{typ}}},
	}}
}

func listQueryParameters() []*spec3.Parameter {
	return []*spec3.Parameter{
		queryParameter("labelSelector", "a selector to restrict the list of returned objects by their labels", "string"),
		queryParameter("fieldSelector", "a selector to restrict the list of returned objects by their fields", "string"),
		queryParameter("limit", "the maximum number of responses to return for a list call", "integer"),
		queryParameter("continue", "the continue option, from a previous list call, to retrieve the next page of results", "string"),
		queryParameter("resourceVersion", "when specified with a list call, shows changes that occur after that particular version of a resource", "string"),
	}
}

func jsonContent(schema spec.Schema) map[string]*spec3.MediaType {
	return map[string]*spec3.MediaType{mediaTypeJSON: {MediaTypeProps: spec3.MediaTypeProps{Schema: &schema}}}
}

func operation(id, summary string, body *spec.Schema, response spec.Schema, params ...*spec3.Parameter) *spec3.Operation {
	op := &spec3.Operation{OperationProps: spec3.OperationProps{
		OperationId: id,
		Summary:     summary,
		Parameters:  params,
		Responses: &spec3.Responses{ResponsesProps: spec3.ResponsesProps{StatusCodeResponses: map[int]*spec3.Response{
			200: {ResponseProps: spec3.ResponseProps{Description: "OK", Content: jsonContent(response)}},
		}}},
	}}
	if body != nil {
		op.RequestBody = &spec3.RequestBody{RequestBodyProps: spec3.RequestBodyProps{Required: true, Content: jsonContent(*body)}}
	}
	return op
}

func patchOperation(id, summary string, body, response spec.Schema) *spec3.Operation {
	op := operation(id, summary, nil, response)
	content := map[string]*spec3.MediaType{}
	for _, mediaType := range []string{mediaTypeJSONPatch, mediaTypeMergePatch} {
		content[mediaType] = &spec3.MediaType{MediaTypeProps: spec3.MediaTypeProps{Schema: &body}}
	}
	op.RequestBody = &spec3.RequestBody{RequestBodyProps: spec3.RequestBodyProps{Required: true, Content: content}}
	return op
}

func listSchema(kind, group, version string) *spec.Schema {
	return &spec.Schema{SchemaProps: spec.SchemaProps{
		Description: fmt.Sprintf("%sList is a list of %s objects of %s/%s.", kind, kind, group, version),
		Type:        []string{"object"},
		Required:    []string{"items"},
		Properties: map[string]spec.Schema{
			keyAPIVersion: apiVersionPropSchema,
			keyKind:       kindPropSchema,
			keyMetadata: {SchemaProps: spec.SchemaProps{
				Type: []string{"object"},
				Properties: map[string]spec.Schema{
					"resourceVersion": {SchemaProps: spec.SchemaProps{Type: []string{"string"}}},
					"continue":        {SchemaProps: spec.SchemaProps{Type: []string{"string"}}},
				},
			}},
			"items": {SchemaProps: spec.SchemaProps{
				Type:  []string{"array"},
				Items: &spec.SchemaOrArray{Schema: &[]spec.Schema{schemaRef(kind)}[0]},
			}},
		},
	}}
}

func statusSchema() *spec.Schema {
	str := spec.Schema{SchemaProps: spec.SchemaProps{Type: []string{"string"}}}
	return &spec.Schema{SchemaProps: spec.SchemaProps{
		Description: "Status is a return value for calls that don't return other objects.",
		Type:        []string{"object"},
		Properties: map[string]spec.Schema{
			keyAPIVersion: apiVersionPropSchema,
			keyKind:       kindPropSchema,
			"status":      str,
			"message":     str,
			"reason":      str,
			"code":        {SchemaProps: spec.SchemaProps{Type: []string{"integer"}, Format: "int32"}},
		},
	}}
}

// checkUniqueOperationIDs errors if two operations share an operationId, which clients are generated from.
// This happens when a custom route is named like one of the standard calls of a kind, such as getFoo.
func checkUniqueOperationIDs(paths map[string]*spec3.Path) error {
	seen := make(map[string]string)
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		operations := map[string]*spec3.Operation{
			"GET": paths[path].Get, "PUT": paths[path].Put, "POST": paths[path].Post, "DELETE": paths[path].Delete,
			"OPTIONS": paths[path].Options, "HEAD": paths[path].Head, "PATCH": paths[path].Patch, "TRACE": paths[path].Trace,
		}
		for _, method := range slices.Sorted(maps.Keys(operations)) {
			op := operations[method]
			if op == nil || op.OperationId == "" {
				continue
			}
			call := method + " " + path
			if other, ok := seen[op.OperationId]; ok {
				return fmt.Errorf("operationId %q is used by both %q and %q; rename the custom route, as the standard calls of a kind cannot be renamed", op.OperationId, other, call)
			}
			seen[op.OperationId] = call
		}
	}
	return nil
}
