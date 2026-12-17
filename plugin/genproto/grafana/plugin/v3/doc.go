// Package pluginv3 contains generated clients, servers, and messages for
// plugin protocol v3.
//
// Experimental: Plugin protocol v3 is a work in progress. Its APIs and wire
// format may change or be removed without notice. Use it only for
// experimentation.
package pluginv3 //nolint:revive // Match the generated protobuf package name.

//go:generate go run ./internal/genalias -import github.com/grafana/grafana-plugin-sdk-go/v3/genproto/v3/plugin -pkg pluginv3 -out aliases_gen.go
