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
	// deferred reports that no deadline has started yet: the controller starts it after evaluating predicates.
	deferred bool
}

// controllerEventHandler is the handler an InformerController registers on each informer. It starts the event
// deadline itself, after it evaluates each recipient's Ignore predicate, so a slow predicate cannot use up an
// accepted item's time.
type controllerEventHandler struct {
	SimpleWatcher
}

// startEventDeadline starts the deadline an informer deferred to the controller, keeping the budget so retries get a
// fresh one.
func startEventDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	budget, ok := ctx.Value(eventTimeoutContextKey{}).(eventTimeout)
	if !ok || !budget.deferred {
		return ctx, func() {}
	}
	budget.deferred = false
	attempt, cancel := context.WithTimeout(ctx, budget.duration)
	return context.WithValue(attempt, eventTimeoutContextKey{}, budget), cancel
}

func withInformerEventTimeout(ctx context.Context, timeout time.Duration, handler ResourceWatcher, fn func(context.Context) error) error {
	if timeout <= 0 {
		return fn(ctx)
	}
	budget := eventTimeout{parent: ctx, duration: timeout}
	switch handler.(type) {
	case *concurrentWatcher:
		// The queue carries the budget. The worker starts its deadline.
		return fn(context.WithValue(ctx, eventTimeoutContextKey{}, budget))
	case *controllerEventHandler:
		// The controller starts the deadline after evaluating its predicates.
		budget.deferred = true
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
