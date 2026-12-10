package operator

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/grafana/grafana-app-sdk/resource"
)

func TestFinalizerUpdater_ReplaceFinalizer(t *testing.T) {
	const (
		toReplace   = "wip.v1.kind.group"
		replaceWith = "operator.v1.kind.group"
		other       = "other.finalizer"
	)

	schema := resource.NewSimpleSchema("group", "v1", &resource.TypedSpecObject[string]{}, &resource.TypedList[*resource.TypedSpecObject[string]]{})

	for _, tc := range []struct {
		name      string
		initial   []string
		wantPatch bool
		wantOp    resource.PatchOp
		wantPath  string
		wantValue any
	}{
		{
			name:      "toReplace missing with no finalizers adds replaceWith",
			initial:   nil,
			wantPatch: true,
			wantOp:    resource.PatchOpAdd,
			wantPath:  "/metadata/finalizers",
			wantValue: []string{replaceWith},
		},
		{
			name:      "toReplace missing with other finalizers appends replaceWith",
			initial:   []string{other},
			wantPatch: true,
			wantOp:    resource.PatchOpAdd,
			wantPath:  "/metadata/finalizers/-",
			wantValue: replaceWith,
		},
		{
			name:      "toReplace present replaces it in place with replaceWith",
			initial:   []string{other, toReplace},
			wantPatch: true,
			wantOp:    resource.PatchOpReplace,
			wantPath:  "/metadata/finalizers/1",
			wantValue: replaceWith,
		},
		{
			name:      "replaceWith already present and toReplace absent is a no-op",
			initial:   []string{replaceWith},
			wantPatch: false,
		},
		{
			name:      "replaceWith and toReplace both present removes toReplace",
			initial:   []string{toReplace, replaceWith},
			wantPatch: true,
			wantOp:    resource.PatchOpReplace,
			wantPath:  "/metadata/finalizers",
			wantValue: []string{replaceWith},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := schema.ZeroValue()
			obj.SetName("test-obj")
			obj.SetNamespace("default")
			obj.SetResourceVersion("1")
			obj.SetFinalizers(tc.initial)

			var gotReq *resource.PatchRequest
			client := &mockPatchClient{
				PatchIntoFunc: func(_ context.Context, _ resource.Identifier, req resource.PatchRequest, _ resource.PatchOptions, _ resource.Object) error {
					gotReq = &req
					return nil
				},
			}

			updater := newFinalizerUpdater(client)
			err := updater.ReplaceFinalizer(t.Context(), obj, toReplace, replaceWith)
			require.NoError(t, err)

			if !tc.wantPatch {
				assert.Nil(t, gotReq)
				return
			}

			require.NotNil(t, gotReq)
			require.Len(t, gotReq.Operations, 2)
			assert.Equal(t, tc.wantOp, gotReq.Operations[0].Operation)
			assert.Equal(t, tc.wantPath, gotReq.Operations[0].Path)
			assert.Equal(t, tc.wantValue, gotReq.Operations[0].Value)
			assert.Equal(t, resource.PatchOpReplace, gotReq.Operations[1].Operation)
			assert.Equal(t, "/metadata/resourceVersion", gotReq.Operations[1].Path)
			assert.Equal(t, "1", gotReq.Operations[1].Value)
		})
	}
}
