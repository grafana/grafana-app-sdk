package app

import (
	jsonv1 "encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestManifestVersionKeepsLegacyJSONEncoding(t *testing.T) {
	type plain ManifestVersion
	for _, version := range []ManifestVersion{{Name: "v1"}, {Name: "v1", Kinds: []ManifestVersionKind{{Kind: "Widget"}}}} {
		expected, err := jsonv1.Marshal(plain(version))
		require.NoError(t, err)
		actual, err := jsonv1.Marshal(version)
		require.NoError(t, err)
		require.JSONEq(t, string(expected), string(actual))
	}
}
