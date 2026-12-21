package appadapter

import (
	"bytes"
	"context"
	"fmt"

	pluginproto "github.com/grafana/grafana-plugin-sdk-go/v3/genproto/v3/plugin"
	resourcev3 "github.com/grafana/grafana-plugin-sdk-go/v3/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/grafana/grafana-app-sdk/resource"
)

var _ pluginproto.AdmissionServiceServer = (*KindAdmissionAdapter)(nil)

// Object is the part of app-sdk's [resource.Object] that the kinds the plugin SDK generates
// implement: the object metadata, the spec and runtime.Object.
type Object interface {
	runtime.Object
	metav1.Object
	GetSpec() any
	SetSpec(spec any) error
}

// AdmissionRequest is [app.AdmissionRequest] for the kinds that the plugin SDK generates:
// Object and OldObject hold the kind's Go type, such as *v1.Widget. A validator written for
// app-sdk keeps its body, including req.Object.GetName(), req.Object.GetSpec() and assertions
// such as req.Object.(*v1.Widget), with this type in its signature.
//
// [app.AdmissionRequest]: https://pkg.go.dev/github.com/grafana/grafana-app-sdk/app#AdmissionRequest
type AdmissionRequest struct {
	// Action is the operation: create, update or delete.
	Action resource.AdmissionAction
	// Kind, Group and Version are the object's.
	Kind    string
	Group   string
	Version string
	// UserInfo is the caller, from the plugin SDK's auth interceptor.
	UserInfo resource.AdmissionUserInfo
	// Object is the object to admit. It is nil on delete.
	Object Object
	// OldObject is the stored object, on update and delete.
	OldObject Object
}

// MutatingResponse is [app.MutatingResponse] for the kinds that the plugin SDK generates.
//
// [app.MutatingResponse]: https://pkg.go.dev/github.com/grafana/grafana-app-sdk/app#MutatingResponse
type MutatingResponse struct {
	// UpdatedObject is the object to store in place of the request's. ValidateFunc gets it as
	// the request's Object.
	UpdatedObject Object
}

// KindAdmission is the admission of one kind: functions written like the ValidateFunc and
// MutateFunc of app-sdk's simple.Validator and simple.Mutator. Either may be nil.
type KindAdmission struct {
	// Kind is the generated kind, such as v1.WidgetKind().
	Kind resourcev3.Kind
	// ValidateFunc denies the request by returning an error. A resource.AdmissionError or an
	// apierrors error keeps its code and reason.
	ValidateFunc func(ctx context.Context, req *AdmissionRequest) error
	// MutateFunc returns the object to store, or a nil response to keep the request's.
	MutateFunc func(ctx context.Context, req *AdmissionRequest) (*MutatingResponse, error)
}

// KindAdmissionAdapter serves the v3 admission service from the functions of each kind.
//
// Experimental: Plugin protocol v3 is a work in progress and may change or be
// removed without notice.
type KindAdmissionAdapter struct {
	pluginproto.UnimplementedAdmissionServiceServer

	kinds []KindAdmission
}

// NewKindAdmissionAdapter returns an admission service that runs the functions of the request's
// kind, for RunOpts.Handlers.Admission:
//
//	appadapter.NewKindAdmissionAdapter(appadapter.KindAdmission{
//		Kind:         v1.WidgetKind(),
//		ValidateFunc: validateWidget,
//	})
func NewKindAdmissionAdapter(kinds ...KindAdmission) *KindAdmissionAdapter {
	return &KindAdmissionAdapter{kinds: kinds}
}

// AdmissionReview mutates the object, then validates the mutated object, as app-sdk does for a
// kind with both. Warnings from [Warn] are returned, also with a denial.
func (a *KindAdmissionAdapter) AdmissionReview(ctx context.Context, req *pluginproto.AdmissionReviewRequest) (*pluginproto.AdmissionReviewResponse, error) {
	gvk := req.GetKind()
	var kind *KindAdmission
	for i, k := range a.kinds {
		if k.Kind.Group == gvk.GetGroup() && k.Kind.Version == gvk.GetVersion() && k.Kind.Kind == gvk.GetKind() {
			kind = &a.kinds[i]
			break
		}
	}
	if kind == nil {
		served := make([]string, len(a.kinds))
		for i, k := range a.kinds {
			served[i] = k.Kind.GroupVersionKind().String()
		}
		return noKindResponse(gvk, served), nil
	}

	ctx, warned := withWarnings(ctx)
	rsp, err := kind.review(ctx, req)
	if err != nil {
		rsp = admissionErrorResponse(err)
	}
	rsp.SetWarnings(warned())
	return rsp, nil
}

func (k *KindAdmission) review(ctx context.Context, req *pluginproto.AdmissionReviewRequest) (*pluginproto.AdmissionReviewResponse, error) {
	obj, err := k.decode(req.GetObjectBytes())
	if err != nil {
		return nil, err
	}
	oldObj, err := k.decode(req.GetOldObjectBytes())
	if err != nil {
		return nil, err
	}
	gvk := req.GetKind()
	admissionReq := &AdmissionRequest{
		Action:    admissionAction(req.GetOperation()),
		Kind:      gvk.GetKind(),
		Group:     gvk.GetGroup(),
		Version:   gvk.GetVersion(),
		UserInfo:  admissionUserInfo(ctx),
		Object:    obj,
		OldObject: oldObj,
	}

	rsp := &pluginproto.AdmissionReviewResponse{}
	rsp.SetAllowed(true)
	if k.MutateFunc != nil {
		mutated, err := k.MutateFunc(ctx, admissionReq)
		if err != nil {
			return nil, err
		}
		if mutated != nil && mutated.UpdatedObject != nil {
			var buf bytes.Buffer
			if err := resourcev3.WriteJSON(&buf, mutated.UpdatedObject); err != nil {
				return nil, err
			}
			admissionReq.Object = mutated.UpdatedObject
			rsp.SetObjectBytes(buf.Bytes())
		}
	}
	if k.ValidateFunc != nil {
		if err := k.ValidateFunc(ctx, admissionReq); err != nil {
			return nil, err
		}
	}
	return rsp, nil
}

// decode decodes raw into a new object of the kind. It returns nil if raw is empty.
func (k *KindAdmission) decode(raw []byte) (Object, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if k.Kind.NewObject == nil {
		return nil, fmt.Errorf("kind %s has no NewObject", k.Kind.Kind)
	}
	zero := k.Kind.NewObject()
	obj, ok := zero.(Object)
	if !ok {
		return nil, fmt.Errorf("kind %s: %T has no GetSpec and SetSpec methods", k.Kind.Kind, zero)
	}
	if err := resourcev3.ReadJSON(bytes.NewReader(raw), obj); err != nil {
		return nil, err
	}
	return obj, nil
}
