package operator

import (
	"context"
	"errors"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/grafana/grafana-app-sdk/resource"
)

// PageFunc reads one page of a client-go LIST. Your function sets the kind, namespace, and selectors. The lister sets
// Limit and Continue in the ListOptions.
type PageFunc func(context.Context, metav1.ListOptions) (runtime.Object, error)

// NewPagedIdentityLister returns a ResourceLister that reads every page with read, and keeps only the namespace,
// name, resourceVersion, and creation time of each object, as objects of the kind. A pageSize of 0 or less uses
// DefaultListerPageSize. Use it with a typed or dynamic client-go client.
func NewPagedIdentityLister(kind resource.Kind, read PageFunc, pageSize int64) (ResourceLister, error) {
	if kind.Schema == nil || read == nil {
		return nil, errors.New("paged lister requires a kind and page function")
	}
	if pageSize <= 0 {
		pageSize = DefaultListerPageSize
	}
	return pagedIdentityLister{kind: kind, read: read, pageSize: pageSize}, nil
}

type pagedIdentityLister struct {
	kind     resource.Kind
	read     PageFunc
	pageSize int64
}

func (l pagedIdentityLister) List(ctx context.Context) ([]resource.Object, string, error) {
	return collectListPages(ctx, func(ctx context.Context, token string) (listPage, error) {
		page, err := l.read(ctx, metav1.ListOptions{Limit: l.pageSize, Continue: token})
		if err != nil {
			return listPage{}, err
		}
		accessor, err := meta.ListAccessor(page)
		if err != nil {
			return listPage{}, err
		}
		items, err := meta.ExtractList(page)
		if err != nil {
			return listPage{}, err
		}
		objects := make([]resource.Object, 0, len(items))
		for _, obj := range items {
			item, err := meta.Accessor(obj)
			if err != nil {
				return listPage{}, err
			}
			id := resource.Identifier{Namespace: item.GetNamespace(), Name: item.GetName()}
			projected := l.kind.NewIdentityObject(id, item.GetResourceVersion())
			projected.SetCreationTimestamp(item.GetCreationTimestamp())
			objects = append(objects, projected)
		}
		return listPage{objects: objects, version: accessor.GetResourceVersion(), next: accessor.GetContinue()}, nil
	})
}
