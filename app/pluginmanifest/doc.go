// Package pluginmanifest converts between app-sdk AppManifests and plugin SDK
// PluginManifests. Import combines API groups with caller-supplied plugin properties.
// Export projects one AppManifest per API group and omits plugin-only properties.
// These conversions support migration; new plugins should use native PluginManifests.
package pluginmanifest
