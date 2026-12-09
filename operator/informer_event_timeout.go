package operator

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/trace"
)

type eventTimeoutContextKey struct{}

type eventTimeout struct {
	parent   context.Context
	duration time.Duration
}

// restartEventDeadline gives the handlers a fresh deadline from the event's budget, the way a retry gets one. The
// controller calls it after evaluating Ignore predicates, so a slow predicate does not use up an accepted item's
// time. It reads the budget from ctx rather than the handler's type, so it works however an informer wraps the
// controller's callback. Without a budget, ctx is returned unchanged.
func restartEventDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	budget, ok := ctx.Value(eventTimeoutContextKey{}).(eventTimeout)
	if !ok {
		return ctx, func() {}
	}
	parent := trace.ContextWithSpan(budget.parent, trace.SpanFromContext(ctx))
	attempt, cancel := context.WithTimeout(parent, budget.duration)
	return context.WithValue(attempt, eventTimeoutContextKey{}, budget), cancel
}

func withInformerEventTimeout(ctx context.Context, timeout time.Duration, handler ResourceWatcher, fn func(context.Context) error) error {
	if timeout <= 0 {
		return fn(ctx)
	}
	budget := eventTimeout{parent: ctx, duration: timeout}
	if _, queued := handler.(*concurrentWatcher); queued {
		// The queue carries the budget. The worker starts its deadline.
		return fn(context.WithValue(ctx, eventTimeoutContextKey{}, budget))
	}
	attempt, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return fn(context.WithValue(attempt, eventTimeoutContextKey{}, budget))
}

func retryInformerEvent(ctx context.Context, fn func(context.Context) (*time.Duration, error)) func() (*time.Duration, error) {
	return func() (*time.Duration, error) {
		retryCtx := ctx
		// The first attempt's deadline is over. Use the informer run context
		// so shutdown still cancels the retry and delivery values survive.
		if budget, ok := ctx.Value(eventTimeoutContextKey{}).(eventTimeout); ok {
			if err := budget.parent.Err(); err != nil {
				return nil, err
			}
			parent := trace.ContextWithSpan(budget.parent, trace.SpanFromContext(ctx))
			attempt, cancel := context.WithTimeout(parent, budget.duration)
			defer cancel()
			retryCtx = attempt
		}
		retryCtx, span := GetTracer().Start(retryCtx, "controller-retry")
		defer span.End()
		return fn(retryCtx)
	}
}
