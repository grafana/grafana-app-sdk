package pluginmanifest

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	sdkmanifest "github.com/grafana/grafana-plugin-sdk-go/v3/manifest"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/app/pluginmanifest/internal/legacy"
)

// AccessFromAppManifest returns the access one app-sdk declaration requests and
// the roles it declares, as FromAppManifests imports them into the plugin that
// owns it. Merge them across a plugin's declarations with sdkmanifest.MergeAccess
// and sdkmanifest.MergeRoles. A role's kinds are in the declaration's group.
// Role routes and additional role bindings have no PluginManifest equivalent,
// so they are an error rather than dropped. Unlike GroupFromAppManifest, it
// does not check the declaration's API, so one whose group cannot be converted
// still yields its access.
func AccessFromAppManifest(manifest app.ManifestData) (sdkmanifest.PluginAccess, sdkmanifest.PluginRoles, error) {
	data := legacy.ManifestData{Group: manifest.Group}
	if p := manifest.ExtraPermissions; p != nil {
		data.ExtraPermissions = &legacy.Permissions{AccessKinds: kindPermissions(p.AccessKinds), DelegatedAccessKinds: kindPermissions(p.DelegatedAccessKinds)}
	}
	if b := manifest.RoleBindings; b != nil {
		data.RoleBindings = &legacy.RoleBindings{
			Viewer: slices.Clone(b.Viewer), Editor: slices.Clone(b.Editor), Admin: slices.Clone(b.Admin), Additional: maps.Clone(b.Additional),
		}
	}
	if manifest.Roles != nil {
		data.Roles = make(map[string]legacy.ManifestRole, len(manifest.Roles))
	}
	for name, role := range manifest.Roles {
		converted := legacy.ManifestRole{Title: role.Title, Description: role.Description, Routes: slices.Clone(role.Routes)}
		for _, kind := range role.Kinds {
			converted.Kinds = append(converted.Kinds, legacy.ManifestRoleKind{Kind: kind.Kind, Verbs: slices.Clone(kind.Verbs), PermissionSet: kind.PermissionSet})
		}
		data.Roles[name] = converted
	}
	roles, err := legacyRoles(data)
	if err != nil {
		return sdkmanifest.PluginAccess{}, sdkmanifest.PluginRoles{}, fmt.Errorf("group %q: %w", manifest.Group, err)
	}
	return legacyAccess(data), roles, nil
}

func kindPermissions(grants []app.KindPermission) []sdkmanifest.KindPermission {
	if len(grants) == 0 {
		return nil
	}
	out := make([]sdkmanifest.KindPermission, 0, len(grants))
	for _, grant := range grants {
		p := sdkmanifest.KindPermission{Group: grant.Group, Resource: grant.Resource}
		for _, action := range grant.Actions {
			p.Actions = append(p.Actions, sdkmanifest.KindPermissionAction(action))
		}
		out = append(out, p)
	}
	return out
}

func legacyAccess(data legacy.ManifestData) sdkmanifest.PluginAccess {
	if data.ExtraPermissions == nil {
		return sdkmanifest.PluginAccess{}
	}
	return sdkmanifest.PluginAccess{Kinds: data.ExtraPermissions.AccessKinds, Delegated: data.ExtraPermissions.DelegatedAccessKinds}
}

func legacyRoles(data legacy.ManifestData) (sdkmanifest.PluginRoles, error) {
	access := sdkmanifest.PluginRoles{}
	if b := data.RoleBindings; b != nil {
		if len(b.Additional) > 0 {
			return sdkmanifest.PluginRoles{}, errors.New("legacy roleBindings.additional is not supported by PluginManifest")
		}
		access.Bindings = &sdkmanifest.RoleBindings{Viewer: b.Viewer, Editor: b.Editor, Admin: b.Admin}
	}
	if data.Roles != nil {
		access.Declare = map[string]sdkmanifest.Role{}
	}
	for _, name := range slices.Sorted(maps.Keys(data.Roles)) {
		old := data.Roles[name]
		if len(old.Routes) > 0 {
			return sdkmanifest.PluginRoles{}, fmt.Errorf("legacy role %q uses routes; declare route authz requirements and matching role kind permissions instead", name)
		}
		role := sdkmanifest.Role{Title: old.Title, Description: old.Description}
		for _, kind := range old.Kinds {
			role.Kinds = append(role.Kinds, sdkmanifest.RoleKind{Group: data.Group, Kind: kind.Kind, Verbs: kind.Verbs, PermissionSet: kind.PermissionSet})
		}

		access.Declare[name] = role
	}
	return access, nil
}

func legacyForGroup(manifest sdkmanifest.PluginManifest, group sdkmanifest.GroupDefinition) legacy.ManifestData {
	group = group.DeepCopy()
	data := legacy.ManifestData{AppName: manifest.ID, AppDisplayName: manifest.Title, Group: group.Group, Versions: group.Versions, Kinds: group.Kinds, PreferredVersion: group.PreferredVersion}
	if data.AppDisplayName == "" {
		data.AppDisplayName = manifest.ID
	}
	access := manifest.Access.DeepCopy()
	roles := manifest.Roles.DeepCopy()
	if len(access.Kinds) > 0 || len(access.Delegated) > 0 {
		data.ExtraPermissions = &legacy.Permissions{AccessKinds: access.Kinds, DelegatedAccessKinds: access.Delegated}
	}
	for name, role := range roles.Declare {
		old := legacy.ManifestRole{Title: role.Title, Description: role.Description}
		for _, kind := range role.Kinds {
			if kind.Group == group.Group {
				old.Kinds = append(old.Kinds, legacy.ManifestRoleKind{Kind: kind.Kind, Verbs: kind.Verbs, PermissionSet: kind.PermissionSet})
			}
		}

		if len(old.Kinds) > 0 || len(role.Kinds) == 0 {
			if data.Roles == nil {
				data.Roles = map[string]legacy.ManifestRole{}
			}
			data.Roles[name] = old
		}
	}
	if roles.Bindings != nil {
		filter := func(roles []string) []string {
			return slices.DeleteFunc(roles, func(name string) bool { _, ok := data.Roles[name]; return !ok })
		}
		b := roles.Bindings
		b.Viewer = filter(b.Viewer)
		b.Editor = filter(b.Editor)
		b.Admin = filter(b.Admin)
		data.RoleBindings = &legacy.RoleBindings{Viewer: b.Viewer, Editor: b.Editor, Admin: b.Admin}
	}
	return data
}
