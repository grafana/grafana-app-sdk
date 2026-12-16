package operator

import (
	"context"
	"errors"
	"fmt"

	"github.com/grafana/grafana-app-sdk/resource"
)

// DefaultListerPageSize is the page size that the SDK's listers use when none is set.
const DefaultListerPageSize = 500

// ResourceLister reads every object of one kind. A successful result must be a complete snapshot.
//
// listResourceVersion is the resourceVersion of the snapshot. NewBusRecovery uses it to order the LIST against bus
// notifications. The periodic LIST does not use it.
//
// Experimental: this API may change in a minor release.
type ResourceLister interface {
	List(ctx context.Context) (objs []resource.Object, listResourceVersion string, err error)
}

// ClientListerOptions configures NewClientLister.
//
// Experimental: this API may change in a minor release.
type ClientListerOptions struct {
	// ListWatchOptions holds the namespace and the selectors for the LIST request.
	ListWatchOptions ListWatchOptions
	// PageSize is the number of objects per page. Zero uses DefaultListerPageSize.
	PageSize int64
}

// NewClientLister returns a ResourceLister that reads full objects with client. It reads every page. If any page
// fails, the whole List fails, because a partial snapshot would look like deleted objects.
//
// Experimental: this API may change in a minor release.
func NewClientLister(client ListWatchClient, kind resource.Kind, opts ClientListerOptions) (ResourceLister, error) {
	lister, err := newClientLister(client, kind, opts)
	if err != nil {
		return nil, err
	}
	return lister, nil
}

func newClientLister(client ListWatchClient, kind resource.Kind, opts ClientListerOptions) (*clientLister, error) {
	if client == nil {
		return nil, errors.New("client cannot be nil")
	}
	if kind.Schema == nil {
		return nil, errors.New("kind cannot be empty")
	}
	if opts.PageSize <= 0 {
		opts.PageSize = DefaultListerPageSize
	}
	return &clientLister{client: client, kind: kind, opts: opts}, nil
}

func clientListerFor(kind resource.Kind, clients resource.ClientGenerator, opts ClientListerOptions) (*clientLister, error) {
	client, err := clientForList(kind, clients)
	if err != nil {
		return nil, err
	}
	return newClientLister(client, kind, opts)
}

func clientForList(kind resource.Kind, clients resource.ClientGenerator) (resource.Client, error) {
	if clients == nil {
		return nil, errors.New("a client generator is required to list the kind")
	}
	return clients.ClientFor(kind)
}

func listOptionsFor(opts InformerOptions, defaultPageSize int64) ClientListerOptions {
	pageSize := opts.WatchListPageSize
	if resync := opts.ResyncOptions(); resync != nil {
		pageSize = resync.ListPageSize
	}
	if pageSize <= 0 {
		pageSize = defaultPageSize
	}
	return ClientListerOptions{ListWatchOptions: opts.ListWatchOptions, PageSize: pageSize}
}

type clientLister struct {
	client ListWatchClient
	kind   resource.Kind
	opts   ClientListerOptions
}

var _ ResourceLister = (*clientLister)(nil)

func (l *clientLister) List(ctx context.Context) ([]resource.Object, string, error) {
	return collectListPages(ctx, l.readPage)
}

func (l *clientLister) stream(ctx context.Context, deliver func([]resource.Object) error) error {
	_, err := walkListPages(ctx, l.readPage, func(page listPage) error {
		return deliver(page.objects)
	})
	return err
}

func (l *clientLister) readPage(ctx context.Context, token string) (listPage, error) {
	page := l.kind.ZeroListValue()
	err := l.client.ListInto(ctx, l.opts.ListWatchOptions.Namespace, resource.ListOptions{
		LabelFilters:   l.opts.ListWatchOptions.LabelFilters,
		FieldSelectors: l.opts.ListWatchOptions.FieldSelectors,
		Limit:          int(l.opts.PageSize),
		Continue:       token,
	}, page)
	if err != nil {
		return listPage{}, fmt.Errorf("failed to list %s: %w", l.kind.GroupVersionKind().String(), err)
	}
	return listPage{objects: page.GetItems(), version: page.GetResourceVersion(), next: page.GetContinue()}, nil
}

type listPage struct {
	objects []resource.Object
	version string
	next    string
}

func collectListPages(ctx context.Context, read func(context.Context, string) (listPage, error)) ([]resource.Object, string, error) {
	var out []resource.Object
	version, err := walkListPages(ctx, read, func(page listPage) error {
		out = append(out, page.objects...)
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	return out, version, nil
}

func walkListPages(ctx context.Context, read func(context.Context, string) (listPage, error), visit func(listPage) error) (string, error) {
	var version, token string
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		page, err := read(ctx, token)
		if err != nil {
			return "", err
		}
		if token == "" {
			version = page.version
		}
		if err := visit(page); err != nil {
			return "", err
		}
		if page.next == "" {
			return version, nil
		}
		token = page.next
	}
}
