package appadapter

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/grafana/authlib/types"
	pluginproto "github.com/grafana/grafana-plugin-sdk-go/v3/genproto/v3/plugin"
	"github.com/grafana/grafana-plugin-sdk-go/v3/plugin/plugintest"
	resourcev3 "github.com/grafana/grafana-plugin-sdk-go/v3/resource"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/grafana/grafana-app-sdk/app"
	"github.com/grafana/grafana-app-sdk/resource"
)

type foo = resourcev3.TypedSpecObject[string]

func testKindV3() resourcev3.Kind {
	return resourcev3.Kind{
		Group: "test.grafana.app", Version: "v1alpha1", Kind: "Foo", Resource: "foos",
		NewObject: func() runtime.Object { return &foo{} },
		NewList:   func() resourcev3.ListObject { return &resourcev3.TypedList[*foo]{} },
	}
}

func newFoo(name, spec string) *foo {
	obj := &foo{Spec: spec}
	obj.APIVersion = "test.grafana.app/v1alpha1"
	obj.Kind = "Foo"
	obj.Name = name
	obj.Namespace = "default"
	return obj
}

// caller is the caller the auth interceptor puts in the context.
type caller struct {
	types.AuthInfo
	name, uid string
}

func (c caller) GetName() string             { return c.name }
func (c caller) GetUID() string              { return c.uid }
func (caller) GetGroups() []string           { return []string{"editors"} }
func (caller) GetExtra() map[string][]string { return map[string][]string{"scope": {"a"}} }
func withCaller(ctx context.Context) context.Context {
	return types.WithAuthInfo(ctx, caller{name: "ada", uid: "user:ada"})
}

func TestKindAdmissionAdapter(t *testing.T) {
	ctx := withCaller(t.Context())

	t.Run("mutates, then validates the mutated object, with warnings", func(t *testing.T) {
		var validated *AdmissionRequest
		h := NewKindAdmissionAdapter(KindAdmission{
			Kind: testKindV3(),
			MutateFunc: func(ctx context.Context, req *AdmissionRequest) (*MutatingResponse, error) {
				obj := req.Object.(*foo).DeepCopyObject().(*foo)
				obj.Spec = "mutated"
				Warn(ctx, "spec was changed")
				return &MutatingResponse{UpdatedObject: obj}, nil
			},
			ValidateFunc: func(ctx context.Context, req *AdmissionRequest) error {
				validated = req
				Warn(ctx, "validated")
				return nil
			},
		})
		rsp, err := plugintest.Admit(ctx, h, pluginproto.AdmissionReviewRequest_OPERATION_CREATE, newFoo("a", "original"), nil)
		if err != nil {
			t.Fatal(err)
		}
		if !rsp.GetAllowed() {
			t.Fatalf("denied: %v", rsp.GetError())
		}
		var stored foo
		if err := json.Unmarshal(rsp.GetObjectBytes(), &stored); err != nil {
			t.Fatal(err)
		}
		if stored.Spec != "mutated" {
			t.Errorf("stored spec = %q, want mutated", stored.Spec)
		}
		if got := validated.Object.(*foo).Spec; got != "mutated" {
			t.Errorf("validated spec = %q, want mutated", got)
		}
		// A validator written for app-sdk reads the object through its methods.
		if name, spec := validated.Object.GetName(), validated.Object.GetSpec(); name != "a" || spec != "mutated" {
			t.Errorf("GetName() = %q, GetSpec() = %v", name, spec)
		}
		if validated.Action != resource.AdmissionActionCreate || validated.OldObject != nil {
			t.Errorf("action %q, old object %v", validated.Action, validated.OldObject)
		}
		want := resource.AdmissionUserInfo{Username: "ada", UID: "user:ada", Groups: []string{"editors"}, Extra: map[string]any{"scope": []string{"a"}}}
		if got := validated.UserInfo; got.Username != want.Username || got.UID != want.UID || !slices.Equal(got.Groups, want.Groups) || len(got.Extra) != 1 {
			t.Errorf("user = %+v, want %+v", got, want)
		}
		if got := rsp.GetWarnings(); !slices.Equal(got, []string{"spec was changed", "validated"}) {
			t.Errorf("warnings = %q", got)
		}
	})

	t.Run("a denial keeps its status and the warnings", func(t *testing.T) {
		h := NewKindAdmissionAdapter(KindAdmission{
			Kind: testKindV3(),
			ValidateFunc: func(ctx context.Context, req *AdmissionRequest) error {
				Warn(ctx, "spec is deprecated")
				return apierrors.NewForbidden(schema.GroupResource{Group: "test.grafana.app", Resource: "foos"}, "a", nil)
			},
		})
		rsp, err := plugintest.Admit(ctx, h, pluginproto.AdmissionReviewRequest_OPERATION_UPDATE, newFoo("a", "new"), newFoo("a", "old"))
		if err != nil {
			t.Fatal(err)
		}
		if rsp.GetAllowed() || rsp.GetError().GetCode() != http.StatusForbidden || rsp.GetError().GetReason() != "Forbidden" {
			t.Errorf("allowed %v, error %v", rsp.GetAllowed(), rsp.GetError())
		}
		if len(rsp.GetObjectBytes()) > 0 {
			t.Error("a denial returned an object")
		}
		if got := rsp.GetWarnings(); !slices.Equal(got, []string{"spec is deprecated"}) {
			t.Errorf("warnings = %q", got)
		}
	})

	t.Run("delete has only the old object", func(t *testing.T) {
		var got *AdmissionRequest
		h := NewKindAdmissionAdapter(KindAdmission{
			Kind:         testKindV3(),
			ValidateFunc: func(_ context.Context, req *AdmissionRequest) error { got = req; return nil },
		})
		if _, err := plugintest.Admit(ctx, h, pluginproto.AdmissionReviewRequest_OPERATION_DELETE, nil, newFoo("a", "old")); err != nil {
			t.Fatal(err)
		}
		if got.Action != resource.AdmissionActionDelete || got.Object != nil || got.OldObject.(*foo).Spec != "old" {
			t.Errorf("request = %+v", got)
		}
	})

	t.Run("an unknown kind is denied", func(t *testing.T) {
		h := NewKindAdmissionAdapter(KindAdmission{Kind: testKindV3()})
		other := newFoo("a", "x")
		other.Kind = "Bar"
		rsp, err := plugintest.Admit(ctx, h, pluginproto.AdmissionReviewRequest_OPERATION_CREATE, other, nil)
		if err != nil {
			t.Fatal(err)
		}
		if rsp.GetAllowed() || rsp.GetError().GetCode() != http.StatusServiceUnavailable {
			t.Errorf("allowed %v, error %v", rsp.GetAllowed(), rsp.GetError())
		}
	})
}

func TestAdmissionAdapterWarningsAndUser(t *testing.T) {
	var user resource.AdmissionUserInfo
	a := &admissionFakeApp{
		managedKinds: []resource.Kind{testKind()},
		validate: func(ctx context.Context, req *app.AdmissionRequest) error {
			user = req.UserInfo
			Warn(ctx, "checked")
			return nil
		},
	}
	rsp, err := NewAdmissionAdapter(a).AdmissionReview(withCaller(t.Context()),
		newAdmissionReviewRequest(pluginproto.AdmissionReviewRequest_OPERATION_CREATE, marshalFoo(t, "a", "x"), nil))
	if err != nil {
		t.Fatal(err)
	}
	if !rsp.GetAllowed() || !slices.Equal(rsp.GetWarnings(), []string{"checked"}) {
		t.Errorf("allowed %v, warnings %q", rsp.GetAllowed(), rsp.GetWarnings())
	}
	if user.Username != "ada" || user.UID != "user:ada" {
		t.Errorf("user = %+v", user)
	}
}

func TestWarnOutsideAdmission(_ *testing.T) {
	Warn(context.Background(), "ignored") // does nothing, and does not panic
}
