package appadapter

import (
	"context"
	"sync"

	"github.com/grafana/authlib/types"

	"github.com/grafana/grafana-app-sdk/resource"
)

type warningsKey struct{}

// warnings collects the warnings of one admission review.
type warnings struct {
	mu   sync.Mutex
	list []string
}

// Warn adds a warning to the admission review that ctx belongs to. The adapters return it in
// the response's warnings, which the API server passes to the client, as Kubernetes passes the
// warnings of an admission webhook. Keep a warning under 120 characters. Outside an admission
// review that an adapter of this package serves, Warn does nothing.
func Warn(ctx context.Context, message string) {
	w, ok := ctx.Value(warningsKey{}).(*warnings)
	if !ok || message == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.list = append(w.list, message)
}

// withWarnings returns a context that collects warnings, and a function that returns them.
func withWarnings(ctx context.Context) (context.Context, func() []string) {
	w := &warnings{}
	return context.WithValue(ctx, warningsKey{}, w), func() []string {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.list
	}
}

// admissionUserInfo returns the caller that the plugin SDK's auth interceptor put in ctx, as
// app-sdk's API server fills AdmissionRequest.UserInfo from the Kubernetes user.
func admissionUserInfo(ctx context.Context) resource.AdmissionUserInfo {
	info, ok := types.AuthInfoFrom(ctx)
	if !ok {
		return resource.AdmissionUserInfo{}
	}
	user := resource.AdmissionUserInfo{
		Username: info.GetName(),
		UID:      info.GetUID(),
		Groups:   info.GetGroups(),
	}
	if extra := info.GetExtra(); len(extra) > 0 {
		user.Extra = make(map[string]any, len(extra))
		for k, v := range extra {
			user.Extra[k] = v
		}
	}
	return user
}
