// Package nats provides a resourcebus subscriber over Core NATS.
//
// Experimental: this package follows the experimental resourcebus contract.
package nats

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	natsclient "github.com/nats-io/nats.go"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/grafana/grafana-app-sdk/resourcebus"
)

const (
	subscriptionFlushTimeout = 30 * time.Second
	reconnectCheckInterval   = 100 * time.Millisecond
	capacityErrorWait        = 100 * time.Millisecond
)

// SubscriberOption configures a NATS resource bus subscriber.
type SubscriberOption func(*subscriber)

// WithSubscriptionErrorHandler reports a terminal subscription error after
// startup readiness. The handler must be safe to call concurrently and must
// not block. By default these errors are logged.
func WithSubscriptionErrorHandler(handler func(error)) SubscriberOption {
	return func(s *subscriber) { s.onError = handler }
}

// NewSubscriber adapts a caller-owned connection to the resource bus. A nil
// connection returns a nil subscriber so informers can fall back to API watches.
// The caller supplies the subject for each resource and namespace (an empty
// namespace means all namespaces) and the decoder for published notifications.
// Decode runs on the delivery path. A decode error drops that message.
// With a nonempty resourcebus.Group.Name, both default and round-robin delivery
// join a Core NATS queue group. NATS delivers each matching notification to
// one member of that group. The adapter derives the queue name from the group
// name, resource, and namespace. An empty group name selects broadcast delivery.
// SubscribeConfig.OnOverflow, set with resourcebus.WithOnOverflow, runs when
// the NATS client drops queued messages. OnReconnect reports a verified replay.
//
// The caller manages the connection, including authentication and shutdown.
// The connection must enable nats.PermissionErrOnSubscribe(true). Configure any
// connection error handler before constructing the adapter, which chains that
// handler to observe broker capacity rejections. Keep connection callbacks
// nonblocking so nats.go can dispatch rejections promptly.
// Reserve subscription creation on this connection for this adapter so it can
// attribute a connection-wide capacity error to a single startup attempt.
func NewSubscriber(
	conn *natsclient.Conn,
	subjectFor func(schema.GroupVersionResource, string) string,
	decode func(subject string, payload []byte) (resourcebus.Event, error),
	opts ...SubscriberOption,
) (resourcebus.Subscriber, error) {
	if conn == nil {
		return nil, nil
	}
	if subjectFor == nil || decode == nil {
		return nil, errors.New("NATS resource bus requires a subject builder and decoder")
	}
	if !conn.Opts.PermissionErrOnSubscribe {
		return nil, errors.New("NATS resource bus requires nats.PermissionErrOnSubscribe(true)")
	}
	s := &subscriber{conn: conn, subjectFor: subjectFor, decode: decode}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	s.capacityErrors = trackCapacityErrors(conn)
	return s, nil
}

type subscriber struct {
	conn           *natsclient.Conn
	subjectFor     func(schema.GroupVersionResource, string) string
	decode         func(string, []byte) (resourcebus.Event, error)
	onError        func(error)
	capacityErrors *capacityErrors
}

var _ resourcebus.Subscriber = (*subscriber)(nil)

func (s *subscriber) Subscribe(
	ctx context.Context,
	gvr schema.GroupVersionResource,
	namespace string,
	handler func(context.Context, resourcebus.Event),
	opts ...resourcebus.SubscribeOption,
) (resourcebus.Subscription, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if handler == nil {
		return nil, fmt.Errorf("%w: NATS resource bus requires a handler", resourcebus.ErrSubscriptionRejected)
	}
	cfg := resourcebus.NewSubscribeConfig(opts...)
	if err := validateGroup(cfg.Group); err != nil {
		return nil, err
	}

	subject := s.subjectFor(gvr, namespace)
	if !validSubject(subject) {
		return nil, subscribeError(subject, natsclient.ErrBadSubject)
	}
	select {
	case s.capacityErrors.setup <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	handedOff := false
	defer func() {
		if !handedOff {
			s.capacityErrors.finishSetup()
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	generation := s.conn.Stats().Reconnects
	if err := s.beforeSubscribe(ctx, generation); err != nil {
		return nil, startupError(s.conn, subject, err)
	}
	// Listen before sending SUB so a reconnect during setup is observed. Status
	// listeners leave any reconnect callback owned by the caller in place.
	changes := s.conn.StatusChanged(natsclient.CONNECTED, natsclient.CLOSED)
	capacityRejected := s.capacityErrors.startSetup(generation)
	beforeSubscribe := s.conn.LastError()
	var raw *natsclient.Subscription
	var err error
	if cfg.Group.Name == "" {
		raw, err = s.conn.SubscribeSync(subject)
	} else {
		raw, err = s.conn.QueueSubscribeSync(subject, queueName(cfg.Group.Name, gvr, namespace))
	}
	if err != nil {
		s.conn.RemoveStatusListener(changes)
		return nil, startupError(s.conn, subject, err)
	}

	subCtx, cancel := context.WithCancel(ctx)
	sub := &subscription{
		conn: s.conn, raw: raw, ctx: subCtx, cancel: cancel, changes: changes,
		ready: make(chan struct{}), beforeSubscribe: beforeSubscribe, openedOn: generation,
		capacityErrors: s.capacityErrors, capacityRejected: capacityRejected,
		onReconnect: cfg.OnReconnect, onOverflow: cfg.OnOverflow,
		onTerminalError: cfg.OnTerminalError, onError: s.onError,
	}
	handedOff = true
	go sub.deliver(func(msg *natsclient.Msg) {
		if subCtx.Err() != nil {
			return
		}
		event, err := s.decode(msg.Subject, msg.Data)
		if err != nil {
			slog.WarnContext(subCtx, "dropping NATS resource notification", "subject", msg.Subject, "error", err)
			return
		}
		if subCtx.Err() == nil {
			handler(subCtx, event)
		}
	})
	return sub, nil
}

func (s *subscriber) beforeSubscribe(ctx context.Context, generation uint64) error {
	if s.conn.IsClosed() {
		return natsclient.ErrConnectionClosed
	}
	if s.conn.IsReconnecting() {
		return natsclient.ErrConnectionReconnecting
	}
	if s.capacityErrors.replayChecked(generation) {
		return nil
	}
	// Account for replay errors before sending a new SUB on this connection.
	if err := flush(ctx, s.conn); err != nil {
		return err
	}
	err := s.capacityErrors.checkReplay(ctx, generation, s.conn.LastError())
	if s.conn.IsClosed() {
		return natsclient.ErrConnectionClosed
	}
	if s.conn.IsReconnecting() || s.conn.Stats().Reconnects != generation {
		return natsclient.ErrConnectionReconnecting
	}
	if errors.Is(err, natsclient.ErrMaxSubscriptionsExceeded) {
		return nil // Existing replay checks handle this failure.
	}
	return err
}

type subscription struct {
	conn             *natsclient.Conn
	raw              *natsclient.Subscription
	ctx              context.Context
	cancel           context.CancelFunc
	changes          chan natsclient.Status
	ready            chan struct{}
	readyErr         error
	beforeSubscribe  error
	openedOn         uint64
	capacityErrors   *capacityErrors
	capacityRejected <-chan struct{}
	onReconnect      func()
	onOverflow       func()
	onTerminalError  func(error)
	onError          func(error)
	closeOnce        sync.Once
	closeErr         error
}

var _ resourcebus.Subscription = (*subscription)(nil)

// WaitReady waits for the broker to process the SUB and checks for rejection.
// PermissionErrOnSubscribe exposes per-subscription denials on the sync read.
// Capacity rejections arrive on the connection. When LastError already reports
// a capacity rejection, readiness waits briefly for a fresh error callback.
// Delivery of that callback is asynchronous and can lag behind the PONG.
func (s *subscription) WaitReady(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-s.ready:
		if s.readyErr != nil {
			return s.readyErr
		}
		if s.conn.IsClosed() {
			return startupError(s.conn, s.raw.Subject, natsclient.ErrConnectionClosed)
		}
		return s.ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close removes this subscription from the caller-owned connection.
func (s *subscription) Close() error {
	s.closeOnce.Do(func() {
		s.cancel()
		s.conn.RemoveStatusListener(s.changes)
		err := s.raw.Unsubscribe()
		if errors.Is(err, natsclient.ErrConnectionDraining) {
			// In nats.go, zero sends an immediate UNSUB and removes the
			// local subscription, including its queue, during a drain.
			err = s.raw.AutoUnsubscribe(0)
		}
		if !errors.Is(err, natsclient.ErrConnectionClosed) && !errors.Is(err, natsclient.ErrBadSubscription) {
			s.closeErr = err
		}
	})
	return s.closeErr
}

func (s *subscription) deliver(handler func(*natsclient.Msg)) {
	defer func() { _ = s.Close() }()
	// Release the NATS subscription on cancellation even during a handler call.
	stopClose := context.AfterFunc(s.ctx, func() { _ = s.Close() })
	defer stopClose()

	first, err := s.firstMessage()
	if err != nil {
		s.readyErr = startupError(s.conn, s.raw.Subject, err)
		// Send UNSUB before the next startup can send SUB.
		_ = s.Close()
	}
	s.capacityErrors.finishSetup()
	close(s.ready)
	if err != nil {
		return
	}
	var dropped int
	s.notifyDrops(&dropped)
	if first != nil {
		handler(first)
	}

	var verifiedReconnect uint64
	for s.ctx.Err() == nil {
		var msg *natsclient.Msg
		var reconnected bool
		var err error
		select {
		case status, ok := <-s.changes:
			if !ok || status == natsclient.CLOSED {
				s.reportFailure(natsclient.ErrConnectionClosed)
				return
			}
			msg, reconnected, err = s.verifyReconnect(&verifiedReconnect, s.flush)
		default:
			// Bound the wait so idle subscriptions can check reconnects.
			msg, err = s.nextMessage(reconnectCheckInterval)
		}
		if err != nil && !retryableRead(err) {
			s.reportFailure(err)
			return
		}
		s.notifyDrops(&dropped)
		if reconnected && s.ctx.Err() == nil && s.onReconnect != nil {
			s.onReconnect()
		}
		if msg != nil {
			handler(msg)
		}
	}
}

func (s *subscription) firstMessage() (*natsclient.Msg, error) {
	if err := s.flush(); err != nil {
		return nil, err
	}
	if s.conn.IsReconnecting() || s.conn.Stats().Reconnects != s.openedOn {
		return nil, natsclient.ErrConnectionReconnecting
	}
	rejection := s.startupRejection()
	// After PONG, this read surfaces any permission error for the SUB.
	msg, err := s.nextMessage(0)
	if s.conn.IsClosed() {
		return nil, natsclient.ErrConnectionClosed
	}
	if s.conn.IsReconnecting() || s.conn.Stats().Reconnects != s.openedOn {
		return nil, natsclient.ErrConnectionReconnecting
	}
	if err != nil && !retryableRead(err) {
		return nil, err
	}
	if rejection != nil {
		return nil, rejection
	}
	return msg, nil
}

func (s *subscription) startupRejection() error {
	lastErr := s.conn.LastError()
	if err := s.tokenLimitRejection(lastErr, s.beforeSubscribe); err != nil {
		return err
	}
	var rejection error
	if errors.Is(lastErr, natsclient.ErrMaxSubscriptionsExceeded) && !errors.Is(s.beforeSubscribe, natsclient.ErrMaxSubscriptionsExceeded) {
		rejection = lastErr
	}
	select {
	case <-s.capacityRejected:
		return natsclient.ErrMaxSubscriptionsExceeded
	default:
	}
	if rejection == nil && !errors.Is(s.beforeSubscribe, natsclient.ErrMaxSubscriptionsExceeded) {
		return nil
	}

	// The error callback runs on a separate dispatcher from PONG. Give it
	// time to report a new rejection when LastError alone is ambiguous.
	timer := time.NewTimer(capacityErrorWait)
	defer timer.Stop()
	select {
	case <-s.capacityRejected:
		return natsclient.ErrMaxSubscriptionsExceeded
	case <-s.ctx.Done():
		return s.ctx.Err()
	case <-timer.C:
		return rejection
	}
}

func (s *subscription) verifyReconnect(verified *uint64, flush func() error) (*natsclient.Msg, bool, error) {
	reconnect := s.conn.Stats().Reconnects
	if reconnect == *verified || !s.conn.IsConnected() {
		return nil, false, nil
	}
	backoff := reconnectCheckInterval
	for {
		err := flush()
		if err == nil {
			break
		}
		if s.ctx.Err() != nil || s.conn.IsClosed() {
			return nil, false, err
		}
		// A disconnect clears pending PONG waits. A newer connection will
		// trigger its own check through the next CONNECTED event.
		if !s.conn.IsConnected() || s.conn.Stats().Reconnects != reconnect {
			return nil, false, nil
		}
		if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, natsclient.ErrConnectionClosed) {
			return nil, false, fmt.Errorf("verify subscription after reconnect: %w", err)
		}
		timer := time.NewTimer(backoff)
		select {
		case <-s.ctx.Done():
			timer.Stop()
			return nil, false, s.ctx.Err()
		case <-timer.C:
		}
		if !s.conn.IsConnected() || s.conn.Stats().Reconnects != reconnect {
			return nil, false, nil
		}
		backoff = min(backoff*2, 5*time.Second)
	}
	if !s.conn.IsConnected() || s.conn.Stats().Reconnects != reconnect {
		return nil, false, nil
	}
	lastErr := s.conn.LastError()
	rejection := s.capacityErrors.checkReplay(s.ctx, reconnect, lastErr)
	if rejection == nil {
		rejection = s.tokenLimitRejection(lastErr, nil)
	}
	// PONG orders the permission result before this read. Only the delivery
	// goroutine reads the subscription, so a queued message stays in order.
	msg, err := s.nextMessage(0)
	// A newer reconnect can clear the permission result from this PONG.
	if !s.conn.IsConnected() || s.conn.Stats().Reconnects != reconnect {
		return msg, false, nil
	}
	if err != nil && !retryableRead(err) {
		return nil, false, err
	}
	if rejection != nil {
		return nil, false, rejection
	}
	*verified = reconnect
	return msg, true, nil
}

func (s *subscription) tokenLimitRejection(err, before error) error {
	// The broker omits the queue name on a token limit violation, so the
	// pinned client does not associate the error with a queue subscription.
	if errors.Is(err, natsclient.ErrPermissionViolation) && err != before &&
		strings.HasSuffix(err.Error(), fmt.Sprintf("Permissions Violation for Subscription to %q, too many tokens", s.raw.Subject)) {
		return err
	}
	return nil
}

func (s *subscription) nextMessage(timeout time.Duration) (*natsclient.Msg, error) {
	msg, err := s.raw.NextMsg(timeout)
	if !errors.Is(err, natsclient.ErrPermissionViolation) {
		return msg, err
	}

	// Replaying a SUB clears nats.go's permission state but can leave a
	// denial in the error queue that wakes NextMsg. NextMsgWithContext
	// checks the subscription state without reading that queue.
	reconnect := s.conn.Stats().Reconnects
	ctx, cancel := context.WithTimeout(s.ctx, reconnectCheckInterval)
	defer cancel()
	msg, err = s.raw.NextMsgWithContext(ctx)
	if errors.Is(err, context.DeadlineExceeded) ||
		(errors.Is(err, natsclient.ErrPermissionViolation) &&
			(s.conn.IsReconnecting() || s.conn.Stats().Reconnects != reconnect)) {
		return nil, natsclient.ErrTimeout
	}
	return msg, err
}

func retryableRead(err error) bool {
	return errors.Is(err, natsclient.ErrTimeout) || errors.Is(err, natsclient.ErrSlowConsumer)
}

func (s *subscription) notifyDrops(seen *int) {
	if s.ctx.Err() != nil || s.onOverflow == nil {
		return
	}
	// A successful enqueue can clear the slow-consumer flag before a read.
	dropped, err := s.raw.Dropped()
	if err != nil || dropped <= *seen {
		return
	}
	*seen = dropped
	s.onOverflow()
}

type capacityErrors struct {
	setup chan struct{}

	mu             sync.Mutex
	rejected       chan struct{}
	opening        bool
	openingOn      uint64
	checkedReplay  uint64
	rejectedReplay uint64
}

func trackCapacityErrors(conn *natsclient.Conn) *capacityErrors {
	tracker := &capacityErrors{setup: make(chan struct{}, 1), rejected: make(chan struct{})}
	handler := conn.ErrorHandler()
	conn.SetErrorHandler(func(conn *natsclient.Conn, sub *natsclient.Subscription, err error) {
		if errors.Is(err, natsclient.ErrMaxSubscriptionsExceeded) {
			generation := conn.Stats().Reconnects
			tracker.mu.Lock()
			if !tracker.opening || tracker.openingOn != generation {
				tracker.rejectedReplay = max(tracker.rejectedReplay, generation)
			}
			close(tracker.rejected)
			tracker.rejected = make(chan struct{})
			tracker.mu.Unlock()
		}
		if handler != nil {
			handler(conn, sub, err)
		}
	})
	return tracker
}

func (e *capacityErrors) startSetup(generation uint64) <-chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.opening, e.openingOn = true, generation
	return e.rejected
}

func (e *capacityErrors) finishSetup() {
	e.mu.Lock()
	e.opening = false
	e.mu.Unlock()
	<-e.setup
}

func (e *capacityErrors) replayChecked(generation uint64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return generation <= e.checkedReplay
}

func (e *capacityErrors) checkReplay(ctx context.Context, generation uint64, lastErr error) error {
	e.mu.Lock()
	// Snapshot a visible replay error before another connection error can
	// overwrite it. Once checked, new setup errors belong to new SUBs.
	if generation > e.checkedReplay && errors.Is(lastErr, natsclient.ErrMaxSubscriptionsExceeded) {
		e.rejectedReplay = max(e.rejectedReplay, generation)
	}
	if e.rejectedReplay == generation {
		e.checkedReplay = max(e.checkedReplay, generation)
		e.mu.Unlock()
		return natsclient.ErrMaxSubscriptionsExceeded
	}
	if generation <= e.checkedReplay {
		e.mu.Unlock()
		return nil
	}
	rejected := e.rejected
	e.mu.Unlock()

	// A PONG can arrive before nats.go dispatches the broker error callback.
	timer := time.NewTimer(capacityErrorWait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-rejected:
	case <-timer.C:
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	e.checkedReplay = max(e.checkedReplay, generation)
	if e.rejectedReplay == generation {
		return natsclient.ErrMaxSubscriptionsExceeded
	}
	return nil
}

func (s *subscription) reportFailure(err error) {
	if s.ctx.Err() != nil {
		return
	}
	err = subscribeError(s.raw.Subject, err)
	if s.onTerminalError != nil {
		s.onTerminalError(err)
	}
	if s.onError != nil {
		s.onError(err)
	} else {
		slog.ErrorContext(s.ctx, "NATS resource subscription stopped", "error", err)
	}
}

func (s *subscription) flush() error {
	return flush(s.ctx, s.conn)
}

func flush(ctx context.Context, conn *natsclient.Conn) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, subscriptionFlushTimeout)
	defer cancel()
	return conn.FlushWithContext(ctx)
}

func validSubject(subject string) bool {
	if strings.ContainsAny(subject, " \t\r\n\f") {
		return false
	}
	for {
		token, rest, more := strings.Cut(subject, ".")
		if !more {
			return token != ""
		}
		if token == "" || token == ">" {
			return false
		}
		subject = rest
	}
}

func validateGroup(group resourcebus.Group) error {
	switch {
	case group.Delivery == resourcebus.GroupDeliveryDefault:
		return nil
	case group.Name == "":
		return fmt.Errorf("%w: a NATS delivery policy requires a queue group name", resourcebus.ErrSubscriptionRejected)
	case group.Delivery == resourcebus.GroupDeliveryRoundRobin:
		return nil
	default:
		return fmt.Errorf("%w: NATS cannot provide group delivery policy %q", resourcebus.ErrSubscriptionRejected, group.Delivery)
	}
}

func queueName(group string, gvr schema.GroupVersionResource, namespace string) string {
	// NATS balances across matching subscriptions with the same queue name,
	// including overlapping wildcard subjects. Include the subscription scope
	// so an all-namespaces subscriber and a namespaced one each get a copy.
	scope := fmt.Appendf(nil, "%q/%q/%q/%q/%q", group, gvr.Group, gvr.Version, gvr.Resource, namespace)
	return fmt.Sprintf("resourcebus.%x", sha256.Sum256(scope))
}

func subscribeError(subject string, err error) error {
	if errors.Is(err, natsclient.ErrBadSubject) || errors.Is(err, natsclient.ErrPermissionViolation) {
		return fmt.Errorf("%w: subscribe to NATS subject %q: %w", resourcebus.ErrSubscriptionRejected, subject, err)
	}
	return fmt.Errorf("subscribe to NATS subject %q: %w", subject, err)
}

func startupError(conn *natsclient.Conn, subject string, err error) error {
	wrapped := subscribeError(subject, err)
	if errors.Is(err, natsclient.ErrConnectionClosed) && conn.IsClosed() {
		return fmt.Errorf("%w: %w", resourcebus.ErrSubscriptionRejected, wrapped)
	}
	return wrapped
}
