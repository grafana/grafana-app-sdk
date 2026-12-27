package legacy

import (
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	sdkmanifest "github.com/grafana/grafana-plugin-sdk-go/v3/manifest"
	"github.com/grafana/grafana-plugin-sdk-go/v3/resource"
	"k8s.io/kube-openapi/pkg/spec3"
	"k8s.io/kube-openapi/pkg/validation/spec"

	wire "github.com/grafana/grafana-app-sdk/app/appmanifest/v1alpha2"
	"github.com/grafana/grafana-app-sdk/app/internal/manifestjson"
	"github.com/grafana/grafana-app-sdk/app/pluginmanifest/internal/manifestutil"
)

// ToManifestData is a function which converts this specific version of the wire.AppManifestSpec (v1alpha2)
// to the generic ManifestData type for temporary import into a sdkmanifest.PluginManifest.
// nolint:gocognit,funlen,gocyclo
func ToManifestData(s *wire.AppManifestSpec) (ManifestData, error) {
	data := ManifestData{
		AppName:        s.AppName,
		AppDisplayName: s.AppDisplayName,
		Group:          s.Group,
		Versions:       make([]sdkmanifest.VersionDefinition, len(s.Versions)),
	}
	unusedEmbed := maps.Clone(s.Embed)
	conversions := conversionDeclarations{}
	folders := make(map[string][]*bool)
	admission := admissionDeclarations{}
	// Versions
	for idx, version := range s.Versions {
		v := sdkmanifest.VersionDefinition{
			Name:   version.Name,
			Served: true,
		}
		if version.Rewrite != nil {
			if version.Served != nil || len(version.Kinds) > 0 || version.Routes != nil || version.Openapi != nil {
				return ManifestData{}, fmt.Errorf("rewrite version %q must only declare name and rewrite", version.Name)
			}
			if *version.Rewrite == "" {
				return ManifestData{}, fmt.Errorf("rewrite version %q has an empty target", version.Name)
			}
			data.Versions[idx] = sdkmanifest.VersionDefinition{Name: version.Name, Rewrite: *version.Rewrite}
			continue
		}
		if version.Served != nil {
			v.Served = *version.Served
		}

		for _, kind := range version.Kinds {
			k := sdkmanifest.KindDefinition{
				Resource: strings.ToLower(kind.Kind) + "s",
			}
			vk := sdkmanifest.VersionedKindDefinition{SelectableFields: kind.SelectableFields}
			if kind.Scope == "Cluster" {
				k.ClusterScoped = &sdkmanifest.ClusterScopedKind{UserReadable: kind.UserReadable != nil && *kind.UserReadable}
			}
			// Folder scope, conversion and admission may differ between versions:
			// folderScope and the declarations settle them once every version is read.
			folders[kind.Kind] = append(folders[kind.Kind], kind.FolderScoped)
			// The plugin SDK serves query and health when they are declared:
			// a legacy declaration with endpoint: false is left out.
			if kind.Query != nil && endpointEnabled(kind.Query.Endpoint) {
				vk.Query = &sdkmanifest.Query{}
			}
			if kind.Health != nil && endpointEnabled(kind.Health.Endpoint) {
				vk.Health = &sdkmanifest.Health{}
				if kind.Health.Details != nil {
					details, err := sdkmanifest.RawSchemaFromMap(maps.Clone(map[string]any(*kind.Health.Details)), "HealthCheckDetails")
					if err != nil {
						return ManifestData{}, fmt.Errorf("health.details for %s: %w", kind.Kind, err)
					}
					vk.Health.Details = *details
				}
			}
			if kind.Storage != nil {
				k.Capabilities.Storage = &sdkmanifest.Storage{ListKeys: kind.Storage.ListKeys}
			}
			k.FixedNames = slices.Clone(kind.FixedNames)
			k.NamingStrategy = namingStrategyToManifestData(kind.NamingStrategy)
			if kind.Plural != nil {
				k.Resource = strings.ToLower(*kind.Plural)
			}
			if kind.Resource != nil {
				k.Resource = *kind.Resource
			}
			conversions.add(kind.Kind, version.Name, kind.Conversion != nil && *kind.Conversion)
			if a := kind.Admission; a != nil {
				if a.Validation != nil && len(a.Validation.Operations) > 0 {
					admission.add(kind.Kind, "validation", version.Name, a.Validation.Operations)
				}
				if a.Mutation != nil && len(a.Mutation.Operations) > 0 {
					admission.add(kind.Kind, "mutation", version.Name, a.Mutation.Operations)
				}
			}
			// PrinterColumns
			if kind.AdditionalPrinterColumns != nil {
				vk.AdditionalPrinterColumns = make([]sdkmanifest.AdditionalPrinterColumn, len(kind.AdditionalPrinterColumns))
				for i, col := range kind.AdditionalPrinterColumns {
					translated := sdkmanifest.AdditionalPrinterColumn{
						Name:     col.Name,
						Type:     col.Type,
						JSONPath: col.JsonPath,
					}
					if col.Format != nil {
						translated.Format = *col.Format
					}
					if col.Description != nil {
						translated.Description = *col.Description
					}
					if col.Priority != nil {
						copied := *col.Priority
						translated.Priority = &copied
					}
					vk.AdditionalPrinterColumns[i] = translated
				}
			}
			for _, value := range kind.Secure {
				entry := sdkmanifest.SecureValue{Key: value.Key}
				if value.Description != nil {
					entry.Description = *value.Description
				}
				vk.SecureValues = append(vk.SecureValues, entry)
			}
			// SearchFields
			if len(kind.SearchFields) > 0 {
				vk.SearchFields = make([]sdkmanifest.SearchField, len(kind.SearchFields))
				for i, sf := range kind.SearchFields {
					translated := sdkmanifest.SearchField{
						Name:         sf.Name,
						Type:         string(sf.Type),
						Capabilities: make([]string, len(sf.Capabilities)),
					}
					for ci, c := range sf.Capabilities {
						translated.Capabilities[ci] = string(c)
					}
					if sf.Path != nil {
						translated.Path = *sf.Path
					}
					if sf.Array != nil {
						translated.Array = *sf.Array
					}
					if sf.EmitZeroIfAbsent != nil {
						translated.EmitZeroIfAbsent = *sf.EmitZeroIfAbsent
					}
					if sf.Description != nil {
						translated.Description = *sf.Description
					}
					vk.SearchFields[i] = translated
				}
			}
			// Search endpoints
			if kind.Search != nil {
				k.Capabilities.Search = &sdkmanifest.Search{
					Endpoint: kind.Search.Endpoint,
					Trash:    kind.Search.Trash,
					Hybrid:   kind.Search.Hybrid,
					Global:   kind.Search.Global,
				}
			}
			if kind.Embed != nil {
				vk.Embed = &sdkmanifest.Embed{}
				if kind.Embed.Fields != nil {
					vk.Embed.Fields = make([]sdkmanifest.EmbedField, len(kind.Embed.Fields))
					for i, field := range kind.Embed.Fields {
						vk.Embed.Fields[i].Name = field.Name
						vk.Embed.Fields[i].Path = field.Path
					}
				}
			}
			if kind.Extensions != nil {
				if kind.Extensions.Provisioning != nil {
					k.Capabilities.Provisioning = &sdkmanifest.Provisioning{Enabled: kind.Extensions.Provisioning.Enabled}
				}
				if ui := kind.Extensions.Ui; ui != nil {
					k.Capabilities.UI = &sdkmanifest.UI{}
					if ui.Icon != nil {
						k.Capabilities.UI.Icon = *ui.Icon
					}
					if ui.Route != nil {
						k.Capabilities.UI.Route = *ui.Route
					}
					if ui.CreateRoute != nil {
						k.Capabilities.UI.CreateRoute = *ui.CreateRoute
					}
					if ui.Label != nil {
						k.Capabilities.UI.Label = *ui.Label
					}
					if ui.LabelPlural != nil {
						k.Capabilities.UI.LabelPlural = *ui.LabelPlural
					}
				}
			}
			// Schema
			// A kind without a schema keeps none, so it is served with the plugin
			// SDK's default schema instead of an empty one.
			if len(kind.Schemas) > 0 {
				toParse := make(map[string]any)
				maps.Copy(toParse, kind.Schemas)
				if _, ok := toParse[kind.Kind]; !ok {
					return ManifestData{}, fmt.Errorf("schemas for %v must contain an entry named '%v'", kind.Kind, kind.Kind)
				}

				var err error
				vk.Schema, err = sdkmanifest.RawSchemaFromMap(toParse, kind.Kind)
				if err != nil {
					return ManifestData{}, err
				}
			}
			// Routes
			if len(kind.Routes) > 0 {
				vk.Routes = make(map[string]spec3.PathProps)
				marshaled, err := json.Marshal(kind.Routes, jsonv1.DefaultOptionsV1())
				if err != nil {
					return ManifestData{}, err
				}
				err = json.Unmarshal(marshaled, &vk.Routes, jsonv1.DefaultOptionsV1())
				if err != nil {
					return ManifestData{}, err
				}
			}
			if data.Kinds == nil {
				data.Kinds = map[string]sdkmanifest.KindDefinition{}
			}
			if embed, ok := s.Embed[k.Resource]; ok {
				delete(unusedEmbed, k.Resource)
				k.Capabilities.Embed = &sdkmanifest.ResourceEmbed{ReembedVersion: int(embed.ReembedVersion)}
			}
			if err := manifestutil.AddVersion(data.Kinds, kind.Kind, version.Name, k, vk); err != nil {
				return ManifestData{}, err
			}
		}

		routes := manifestutil.LegacyRoutes{}
		if version.Routes != nil {
			if len(version.Routes.Namespaced) > 0 {
				routes.Namespaced = make(map[string]spec3.PathProps)
				marshaled, err := json.Marshal(version.Routes.Namespaced, jsonv1.DefaultOptionsV1())
				if err != nil {
					return ManifestData{}, err
				}
				err = json.Unmarshal(marshaled, &routes.Namespaced, jsonv1.DefaultOptionsV1())
				if err != nil {
					return ManifestData{}, err
				}
			}
			if len(version.Routes.Cluster) > 0 {
				routes.Cluster = make(map[string]spec3.PathProps)
				marshaled, err := json.Marshal(version.Routes.Cluster, jsonv1.DefaultOptionsV1())
				if err != nil {
					return ManifestData{}, err
				}
				err = json.Unmarshal(marshaled, &routes.Cluster, jsonv1.DefaultOptionsV1())
				if err != nil {
					return ManifestData{}, err
				}
			}
			if len(version.Routes.Schemas) > 0 {
				routes.Schemas = make(map[string]spec.Schema)
				marshaled, err := json.Marshal(version.Routes.Schemas, jsonv1.DefaultOptionsV1())
				if err != nil {
					return ManifestData{}, err
				}
				err = json.Unmarshal(marshaled, &routes.Schemas, jsonv1.DefaultOptionsV1())
				if err != nil {
					return ManifestData{}, err
				}
			}
		}

		if version.Openapi != nil {
			raw, err := json.Marshal(version.Openapi, jsonv1.DefaultOptionsV1())
			if err != nil {
				return ManifestData{}, err
			}
			if err := json.Unmarshal(raw, &v.OpenAPI, jsonv1.DefaultOptionsV1()); err != nil {
				return ManifestData{}, err
			}
			// paths is always serialized (it is required), so normalize an empty map back to nil
			if len(v.OpenAPI.Paths) == 0 {
				v.OpenAPI.Paths = nil
			}
		}
		if version.Openapi != nil {
			manifestjson.PreserveOperationExtensions(v.OpenAPI.Paths, version.Openapi.Paths)
		}
		if version.Routes != nil {
			manifestjson.PreserveOperationExtensions(routes.Namespaced, version.Routes.Namespaced)
			manifestjson.PreserveOperationExtensions(routes.Cluster, version.Routes.Cluster)
		}
		for _, kind := range version.Kinds {
			manifestjson.PreserveOperationExtensions(data.Kinds[kind.Kind].Versions[version.Name].Routes, kind.Routes)
		}
		manifestutil.NormalizeLegacyRoutes(&v, routes, data.Kinds)
		data.Versions[idx] = v
	}
	if len(unusedEmbed) > 0 {
		return ManifestData{}, fmt.Errorf("embed configuration references unknown resource %q", slices.Sorted(maps.Keys(unusedEmbed))[0])
	}
	for name, kind := range data.Kinds {
		kind.FolderScoped = folderScope(kind, folders[name])
		hooks := admission.hooks(name, kind)
		kind.Hooks.Validation, kind.Hooks.Mutation = hooks.Validation, hooks.Mutation
		kind.Hooks.Conversions = conversions.hooks(name)
		data.Kinds[name] = kind
	}
	served := slices.ContainsFunc(data.Versions, func(v sdkmanifest.VersionDefinition) bool { return v.Served })
	switch {
	case !served:
		// Nothing is served, so nothing is preferred, and the group converts
		// to one a caller can see serves nothing.
	case s.PreferredVersion != nil:
		data.PreferredVersion = *s.PreferredVersion
	default:
		// Preserve legacy ordering among served versions.
		for _, version := range data.Versions {
			if version.Served {
				data.PreferredVersion = version.Name
			}
		}
	}
	// Permissions
	if s.ExtraPermissions != nil && (s.ExtraPermissions.AccessKinds != nil || s.ExtraPermissions.DelegatedAccessKinds != nil) {
		data.ExtraPermissions = &Permissions{
			AccessKinds:          kindPermissionsToManifestData(s.ExtraPermissions.AccessKinds),
			DelegatedAccessKinds: kindPermissionsToManifestData(s.ExtraPermissions.DelegatedAccessKinds),
		}
	}
	// Roles and RoleBindings
	if s.Roles != nil {
		data.Roles = make(map[string]ManifestRole)
		for k, v := range s.Roles {
			converted := ManifestRole{
				Title:       v.Title,
				Description: v.Description,
				Kinds:       make([]ManifestRoleKind, len(v.Kinds)),
				Routes:      make([]string, len(v.Routes)),
			}
			for idx, k2 := range v.Kinds {
				switch knd := k2.(type) {
				case wire.AppManifestRoleKindWithPermissionSet:
					perms := string(knd.PermissionSet)
					converted.Kinds[idx] = ManifestRoleKind{
						Kind:          knd.Kind,
						PermissionSet: &perms,
					}
				case wire.AppManifestRoleKindWithVerbs:
					verbs := make([]string, len(knd.Verbs))
					copy(verbs, knd.Verbs)
					converted.Kinds[idx] = ManifestRoleKind{
						Kind:  knd.Kind,
						Verbs: verbs,
					}
				case map[string]any:
					kindVal, ok := knd["kind"]
					if !ok {
						return ManifestData{}, fmt.Errorf("unable to parse roles: missing kind in role %s, kind index %d", k, idx)
					}
					kindStr, ok := kindVal.(string)
					if !ok {
						return ManifestData{}, fmt.Errorf("unable to parse roles: invalid kind in role %s, kind index %d (expected 'kind' type string, got %v)", k, idx, reflect.TypeOf(kindVal))
					}
					roleKind := ManifestRoleKind{
						Kind: kindStr,
					}
					if permSetVal, ok := knd["permissionSet"]; ok {
						str, ok := permSetVal.(string)
						if !ok {
							return ManifestData{}, fmt.Errorf("unable to parse roles: invalid kind in role %s, kind index %d (expected 'permissionSet' type string, got %v)", k, idx, reflect.TypeOf(permSetVal))
						}
						roleKind.PermissionSet = &str
					} else if verbVals, ok := knd["verbs"]; ok {
						verbs, ok := verbVals.([]any)
						if !ok {
							return ManifestData{}, fmt.Errorf("unable to parse roles: invalid kind in role %s, kind index %d (expected 'verbs' type []any, got %v)", k, idx, reflect.TypeOf(verbVals))
						}
						roleKind.Verbs = make([]string, len(verbs))
						for vidx, verb := range verbs {
							v, ok := verb.(string)
							if !ok {
								return ManifestData{}, fmt.Errorf("unable to parse roles: invalid kind in role %s, kind index %d, verbs index %d (expected element type 'string', got %v)", k, idx, vidx, reflect.TypeOf(verb))
							}
							roleKind.Verbs[vidx] = v
						}
					}
					converted.Kinds[idx] = roleKind
				default:
					return ManifestData{}, fmt.Errorf("unable to parse roles: invalid kind type %v for role %s, kind index %d", reflect.TypeOf(knd), k, idx)
				}
			}
			copy(converted.Routes, v.Routes)
			data.Roles[k] = converted
		}
	}
	if s.RoleBindings != nil {
		data.RoleBindings = &RoleBindings{
			Viewer:     s.RoleBindings.Viewer,
			Editor:     s.RoleBindings.Editor,
			Admin:      s.RoleBindings.Admin,
			Additional: s.RoleBindings.Additional,
		}
	}
	return data, nil
}

// SpecFromManifestData is a function which converts an instance of ManifestData
// to this specific version of the wire.AppManifestSpec (v1alpha2).
// nolint:gocognit,funlen,gocyclo
func SpecFromManifestData(data ManifestData) (*wire.AppManifestSpec, error) {
	// Legacy AppManifest can express only a kind-wide plugin callback.
	callbacks := make(map[string]bool)
	for name, kind := range data.Kinds {
		h := kind.Hooks
		legacy := func(a sdkmanifest.AdmissionHook) bool {
			if a.Default != nil {
				return a.Default.Engine == "plugin" && len(a.Versions) == 0
			}
			for _, handler := range a.Versions {
				if handler.Engine != "plugin" {
					return false
				}
			}
			return len(a.Versions) > 0
		}
		if h.Mutation != nil && !legacy(*h.Mutation) || len(h.Validation) > 1 || len(h.Validation) == 1 && !legacy(h.Validation[0]) {
			return nil, fmt.Errorf("legacy AppManifest cannot represent %s admission hooks", name)
		}
		for _, r := range kind.Hooks.Conversions {
			if r.Engine == "plugin" && r.Source == "" && r.Target == "" {
				callbacks[name] = true
			}
		}
		if len(kind.Hooks.Conversions) > 0 && !callbacks[name] {
			return nil, fmt.Errorf("legacy AppManifest cannot represent %s conversion without a plugin default", name)
		}
	}
	manifestSpec := wire.AppManifestSpec{
		AppName:        data.AppName,
		AppDisplayName: data.AppDisplayName,
		Group:          data.Group,
		Versions:       make([]wire.AppManifestManifestVersion, 0),
	}
	for _, kind := range data.Kinds {
		if embed := kind.Capabilities.Embed; embed != nil {
			if manifestSpec.Embed == nil {
				manifestSpec.Embed = make(map[string]wire.AppManifestResourceEmbed)
			}
			manifestSpec.Embed[kind.Resource] = wire.AppManifestResourceEmbed{ReembedVersion: int64(embed.ReembedVersion)}
		}
	}
	if data.PreferredVersion != "" {
		manifestSpec.PreferredVersion = &data.PreferredVersion
	}
	// Versions
	for _, version := range data.Versions {
		if version.Rewrite != "" {
			manifestSpec.Versions = append(manifestSpec.Versions, wire.AppManifestManifestVersion{Name: version.Name, Rewrite: &version.Rewrite})
			continue
		}
		ver := wire.AppManifestManifestVersion{
			Name:   version.Name,
			Served: &version.Served,
			Kinds:  make([]wire.AppManifestManifestVersionKind, 0),
		}
		for _, name := range data.GroupDefinition().KindNamesForVersion(version.Name) {
			kind := data.Kinds[name]
			vk := kind.Versions[version.Name]
			scope := "Namespaced"
			var userReadable *bool
			if kind.ClusterScoped != nil {
				scope = "Cluster"
				userReadable = &kind.ClusterScoped.UserReadable
			}
			k := wire.AppManifestManifestVersionKind{
				Kind:             name,
				Scope:            wire.AppManifestManifestVersionKindScope(scope),
				SelectableFields: vk.SelectableFields,
				Conversion:       new(callbacks[name]),
				UserReadable:     userReadable,
				FolderScoped:     kind.FolderScoped,
			}
			if vk.Query != nil {
				k.Query = &wire.AppManifestManifestVersionKindQuery{Endpoint: new(true)}
			}
			if vk.Health != nil {
				k.Health = &wire.AppManifestManifestVersionKindHealth{Endpoint: new(true)}
				if len(vk.Health.Details) > 0 {
					details := wire.AppManifestManifestVersionKindSchema(vk.Health.Details.AsOpenAPI3SchemasMap())
					k.Health.Details = &details
				}
			}
			if kind.Capabilities.Storage != nil {
				k.Storage = &wire.AppManifestManifestVersionKindStorage{ListKeys: kind.Capabilities.Storage.ListKeys}
			}
			k.FixedNames = slices.Clone(kind.FixedNames)
			k.NamingStrategy = namingStrategyFromManifestData(kind.NamingStrategy)
			if vk.Schema != nil {
				k.Schemas = vk.Schema.AsOpenAPI3SchemasMap()
			}
			if kind.Resource != "" {
				k.Plural = new(kind.Resource)
				k.Resource = &kind.Resource
			}
			h := kind.Hooks
			mutates := h.Mutation != nil && hookServes(*h.Mutation, version.Name)
			validates := len(h.Validation) > 0 && hookServes(h.Validation[0], version.Name)
			if mutates || validates {
				k.Admission = &wire.AppManifestAdmissionCapabilities{}
				operations := func(h sdkmanifest.AdmissionHook) []wire.AppManifestAdmissionOperation {
					ops := make([]wire.AppManifestAdmissionOperation, 0, len(h.Operations))
					for _, op := range h.Operations {
						ops = append(ops, wire.AppManifestAdmissionOperation(op))
					}
					return ops
				}
				if mutates {
					k.Admission.Mutation = &wire.AppManifestMutationCapability{Operations: operations(*h.Mutation)}
				}
				if validates {
					k.Admission.Validation = &wire.AppManifestValidationCapability{Operations: operations(h.Validation[0])}
				}
			}
			if len(vk.AdditionalPrinterColumns) > 0 {
				k.AdditionalPrinterColumns = make([]wire.AppManifestAdditionalPrinterColumns, len(vk.AdditionalPrinterColumns))
				for i := 0; i < len(vk.AdditionalPrinterColumns); i++ {
					k.AdditionalPrinterColumns[i] = wire.AppManifestAdditionalPrinterColumns{
						Name:        vk.AdditionalPrinterColumns[i].Name,
						Type:        vk.AdditionalPrinterColumns[i].Type,
						Format:      &vk.AdditionalPrinterColumns[i].Format,
						Description: &vk.AdditionalPrinterColumns[i].Description,
						Priority:    vk.AdditionalPrinterColumns[i].Priority,
						JsonPath:    vk.AdditionalPrinterColumns[i].JSONPath,
					}
				}
			}
			for _, value := range vk.SecureValues {
				entry := wire.AppManifestSecureValue{Key: value.Key}
				if value.Description != "" {
					description := value.Description
					entry.Description = &description
				}
				k.Secure = append(k.Secure, entry)
			}
			if len(vk.SearchFields) > 0 {
				k.SearchFields = make([]wire.AppManifestSearchField, len(vk.SearchFields))
				for i, sf := range vk.SearchFields {
					translated := wire.AppManifestSearchField{
						Name:         sf.Name,
						Type:         wire.AppManifestSearchFieldType(sf.Type),
						Capabilities: make([]wire.AppManifestSearchFieldCapabilities, len(sf.Capabilities)),
					}
					for ci, c := range sf.Capabilities {
						translated.Capabilities[ci] = wire.AppManifestSearchFieldCapabilities(c)
					}
					if sf.Path != "" {
						translated.Path = &sf.Path
					}
					if sf.Array {
						translated.Array = &sf.Array
					}
					if sf.EmitZeroIfAbsent {
						translated.EmitZeroIfAbsent = &sf.EmitZeroIfAbsent
					}
					if sf.Description != "" {
						translated.Description = &sf.Description
					}
					k.SearchFields[i] = translated
				}
			}
			if kind.Capabilities.Search != nil {
				k.Search = &wire.AppManifestManifestVersionKindSearch{
					Endpoint: kind.Capabilities.Search.Endpoint,
					Trash:    kind.Capabilities.Search.Trash,
					Hybrid:   kind.Capabilities.Search.Hybrid,
					Global:   kind.Capabilities.Search.Global,
				}
			}
			if vk.Embed != nil {
				k.Embed = wire.NewAppManifestManifestVersionKindEmbed()
				if vk.Embed.Fields != nil {
					k.Embed.Fields = make([]wire.AppManifestManifestVersionKindEmbedField, len(vk.Embed.Fields))
					for i, field := range vk.Embed.Fields {
						k.Embed.Fields[i].Name = field.Name
						k.Embed.Fields[i].Path = field.Path
					}
				}
			}
			if kind.Capabilities.Provisioning != nil || kind.Capabilities.UI != nil {
				k.Extensions = &wire.AppManifestManifestVersionKindExtensions{}
				if kind.Capabilities.Provisioning != nil {
					k.Extensions.Provisioning = &wire.AppManifestManifestVersionKindProvisioning{Enabled: kind.Capabilities.Provisioning.Enabled}
				}
				if ui := kind.Capabilities.UI; ui != nil {
					k.Extensions.Ui = &wire.AppManifestManifestVersionKindUI{}
					if ui.Icon != "" {
						k.Extensions.Ui.Icon = &ui.Icon
					}
					if ui.Route != "" {
						k.Extensions.Ui.Route = &ui.Route
					}
					if ui.CreateRoute != "" {
						k.Extensions.Ui.CreateRoute = &ui.CreateRoute
					}
					if ui.Label != "" {
						k.Extensions.Ui.Label = &ui.Label
					}
					if ui.LabelPlural != "" {
						k.Extensions.Ui.LabelPlural = &ui.LabelPlural
					}
				}
			}
			if len(version.OpenAPI.Paths) == 0 && vk.Routes != nil {
				routes, err := manifestjson.PathsToMap(vk.Routes)
				if err != nil {
					return nil, err
				}
				k.Routes = routes
			}
			ver.Kinds = append(ver.Kinds, k)
		}
		// Legacy readers ignore kind routes when the version has OpenAPI paths.
		// Publish all routes together in that case, leaving the native group intact.
		if len(version.OpenAPI.Paths) > 0 {
			paths, err := version.ResolvedPaths(data.Kinds)
			if err != nil {
				return nil, err
			}
			version.OpenAPI.Paths = paths
		}
		if !version.OpenAPI.IsZero() {
			raw, err := json.Marshal(version.OpenAPI, jsonv1.DefaultOptionsV1())
			if err != nil {
				return nil, err
			}
			// Preserve large integers instead of rounding them through float64.
			numbers := json.WithUnmarshalers(json.UnmarshalFromFunc(func(dec *jsontext.Decoder, value *any) error {
				if dec.PeekKind() != '0' {
					return errors.ErrUnsupported
				}
				raw, err := dec.ReadValue()
				if err == nil {
					*value = jsonv1.Number(raw)
				}
				return err
			}))
			if err := json.Unmarshal(raw, &ver.Openapi, jsonv1.DefaultOptionsV1(), numbers); err != nil {
				return nil, err
			}
			manifestjson.RestoreOperationExtensions(ver.Openapi.Paths, version.OpenAPI.Paths)
			// paths is required by the schema, so never serialize it as null
			if ver.Openapi.Paths == nil {
				ver.Openapi.Paths = map[string]any{}
			}
		}

		// Routes
		manifestSpec.Versions = append(manifestSpec.Versions, ver)
	}
	// Permissions
	if data.ExtraPermissions != nil && (data.ExtraPermissions.AccessKinds != nil || data.ExtraPermissions.DelegatedAccessKinds != nil) {
		manifestSpec.ExtraPermissions = &wire.AppManifestV1alpha2SpecExtraPermissions{
			// accessKinds is required in the spec, so it is never null.
			AccessKinds:          kindPermissionsFromManifestData(data.ExtraPermissions.AccessKinds),
			DelegatedAccessKinds: kindPermissionsFromManifestData(data.ExtraPermissions.DelegatedAccessKinds),
		}
		if manifestSpec.ExtraPermissions.AccessKinds == nil {
			manifestSpec.ExtraPermissions.AccessKinds = []wire.AppManifestKindPermission{}
		}
	}
	// Roles and RoleBindings
	if data.Roles != nil {
		manifestSpec.Roles = make(map[string]wire.AppManifestRole)
		for k, v := range data.Roles {
			converted := wire.AppManifestRole{
				Title:       v.Title,
				Description: v.Description,
				Kinds:       make([]wire.AppManifestRoleKind, len(v.Kinds)),
				Routes:      make([]string, len(v.Routes)),
			}
			for idx, knd := range v.Kinds {
				if knd.PermissionSet != nil {
					converted.Kinds[idx] = wire.AppManifestRoleKindWithPermissionSet{
						Kind:          knd.Kind,
						PermissionSet: wire.AppManifestRoleKindWithPermissionSetPermissionSet(*knd.PermissionSet),
					}
					continue
				}
				verbs := make([]string, len(knd.Verbs))
				copy(verbs, knd.Verbs)
				converted.Kinds[idx] = wire.AppManifestRoleKindWithVerbs{
					Kind:  knd.Kind,
					Verbs: verbs,
				}
			}
			copy(converted.Routes, v.Routes)
			manifestSpec.Roles[k] = converted
		}
	}
	if data.RoleBindings != nil {
		manifestSpec.RoleBindings = &wire.AppManifestV1alpha2SpecRoleBindings{
			Viewer:     data.RoleBindings.Viewer,
			Editor:     data.RoleBindings.Editor,
			Admin:      data.RoleBindings.Admin,
			Additional: data.RoleBindings.Additional,
		}
	}

	return &manifestSpec, nil
}

func namingStrategyToManifestData(in *wire.AppManifestManifestVersionKindNamingStrategy) *sdkmanifest.NamingStrategy {
	if in == nil {
		return nil
	}
	out := &sdkmanifest.NamingStrategy{Mode: in.Mode}
	if in.Owner != nil {
		out.Owner = &sdkmanifest.OwnerNamingStrategy{
			Owners:        make([]resource.Owner, 0, len(in.Owner.Owners)),
			AllowOrgAdmin: in.Owner.AllowOrgAdmin != nil && *in.Owner.AllowOrgAdmin,
		}
		for _, owner := range in.Owner.Owners {
			out.Owner.Owners = append(out.Owner.Owners, resource.Owner(owner))
		}
	}
	return out
}

func namingStrategyFromManifestData(in *sdkmanifest.NamingStrategy) *wire.AppManifestManifestVersionKindNamingStrategy {
	if in == nil {
		return nil
	}
	out := &wire.AppManifestManifestVersionKindNamingStrategy{Mode: in.Mode}
	if in.Owner != nil {
		out.Owner = &wire.AppManifestManifestVersionKindNamingStrategyOwner{
			Owners: make([]wire.AppManifestManifestVersionKindNamingStrategyOwnerOwners, 0, len(in.Owner.Owners)),
		}
		for _, owner := range in.Owner.Owners {
			out.Owner.Owners = append(out.Owner.Owners, wire.AppManifestManifestVersionKindNamingStrategyOwnerOwners(owner))
		}
		if in.Owner.AllowOrgAdmin {
			out.Owner.AllowOrgAdmin = new(true)
		}
	}
	return out
}

// kindPermissionsToManifestData converts spec kind permissions to sdkmanifest.KindPermission, keeping a nil list nil.
func kindPermissionsToManifestData(in []wire.AppManifestKindPermission) []sdkmanifest.KindPermission {
	if in == nil {
		return nil
	}
	out := make([]sdkmanifest.KindPermission, len(in))
	for idx, access := range in {
		perm := sdkmanifest.KindPermission{
			Group:    access.Group,
			Resource: access.Resource,
			Actions:  make([]sdkmanifest.KindPermissionAction, len(access.Actions)),
		}
		for aidx, action := range access.Actions {
			perm.Actions[aidx] = sdkmanifest.KindPermissionAction(action)
		}
		out[idx] = perm
	}
	return out
}

// kindPermissionsFromManifestData converts sdkmanifest.KindPermission to spec kind permissions, keeping a nil list nil.
func kindPermissionsFromManifestData(in []sdkmanifest.KindPermission) []wire.AppManifestKindPermission {
	if in == nil {
		return nil
	}
	out := make([]wire.AppManifestKindPermission, len(in))
	for idx, access := range in {
		perm := wire.AppManifestKindPermission{
			Group:    access.Group,
			Resource: access.Resource,
			Actions:  make([]string, len(access.Actions)),
		}
		for aidx, action := range access.Actions {
			perm.Actions[aidx] = string(action)
		}
		out[idx] = perm
	}
	return out
}

// endpointEnabled reports whether a legacy endpoint flag enables its route. Unset means enabled.
func endpointEnabled(endpoint *bool) bool {
	return endpoint == nil || *endpoint
}
