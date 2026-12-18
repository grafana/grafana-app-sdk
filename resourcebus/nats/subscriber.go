// Package nats implements resourcebus.Subscriber with Core NATS.
//
// Experimental: this package follows the experimental resourcebus contract.
package nats

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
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
)

// SubscriberOption configures NewSubscriber.
type SubscriberOption func(*subscriber)

// WithSubscriptionErrorHandler sets handler to receive the error when a ready subscription stops and cannot recover.
// SubscribeConfig.OnTerminalError is also called. handler can be called concurrently and must not block. Without
// this option, the error is logged.
func WithSubscriptionErrorHandler(handler func(error)) SubscriberOption {
	return func(s *subscriber) { s.onError = handler }
}

// WithQueueGroupName sets how the NATS queue name is built for a named group. Use it to share notifications with
// existing subscribers, for example during a migration. name must return a non-empty queue name that needs no
// escaping when quoted. Return different names for overlapping scopes that should each get a copy of every
// notification.
func WithQueueGroupName(name func(group string, gvr schema.GroupVersionResource, namespace string) string) SubscriberOption {
	return func(s *subscriber) {
		if name != nil {
			s.queueGroupName = name
		}
	}
}

// NewSubscriber returns a resourcebus.Subscriber that uses conn. If conn is nil, it returns nil, so the bus
// mechanisms are skipped and kinds fall back to the API watch.
//
// subjectFor returns the NATS subject for a resource and namespace. An empty namespace means every namespace. decode
// turns a published message into a resourcebus.Event. It runs on the delivery path. If it returns an error, the
// message is dropped.
//
// Delivery:
//
//   - With an empty resourcebus.Group.Name, every subscriber gets every notification.
//   - With a group name, both GroupDeliveryDefault and GroupDeliveryRoundRobin join a NATS queue group, so NATS
//     sends each notification to one member. By default, the queue name is built from the group name, the resource,
//     and the namespace. Use WithQueueGroupName to change it.
//   - SubscribeConfig.OnOverflow is called when the NATS client drops queued messages.
//   - SubscribeConfig.OnReconnect is called after NATS reconnects and the subscription is checked for errors. Use it
//     to catch up on changes missed while disconnected.
//
// You own conn, including authentication and shutdown. conn must be created with
// nats.PermissionErrOnSubscribe(true). Some rejections are reported only to the connection's error handler:
// nats.ErrMaxSubscriptionsExceeded when the broker has too many subscriptions, and nats.ErrPermissionViolation for
// queue subscriptions over a token limit. In those cases WaitReady can succeed, and OnReconnect can be called, even
// though the broker rejected the subscription.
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
	s := &subscriber{conn: conn, subjectFor: subjectFor, decode: decode, queueGroupName: queueName}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s, nil
}

type subscriber struct {
	queueGroupName func(string, schema.GroupVersionResource, string) string
	conn           *natsclient.Conn
	subjectFor     func(schema.GroupVersionResource, string) string
	decode         func(string, []byte) (resourcebus.Event, error)
	onError        func(error)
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

	var queue string
	if cfg.Group.Name != "" {
		queue = s.queueGroupName(cfg.Group.Name, gvr, namespace)
		if queue == "" {
			return nil, fmt.Errorf("%w: NATS queue group name is empty", resourcebus.ErrSubscriptionRejected)
		}
		// The broker quotes denied queue names with %q, and the client compares them without unescaping. So a name
		// that needs escaping would never match its permission error.
		if quoted := strconv.Quote(queue); quoted[1:len(quoted)-1] != queue {
			return nil, fmt.Errorf("%w: NATS queue group name %q requires escaping in permission errors", resourcebus.ErrSubscriptionRejected, queue)
		}
	}
	subject := s.subjectFor(gvr, namespace)
	if !validSubject(subject) {
		return nil, subscribeError(subject, natsclient.ErrBadSubject)
	}
	generation := s.conn.Stats().Reconnects
	if s.conn.IsReconnecting() {
		return nil, subscribeError(subject, natsclient.ErrConnectionReconnecting)
	}
	// Listen before sending SUB, so a reconnect during setup is seen. A status listener does not replace the
	// caller's own reconnect callback.
	changes := s.conn.StatusChanged(natsclient.CONNECTED, natsclient.CLOSED)
	var raw *natsclient.Subscription
	var err error
	if queue == "" {
		raw, err = s.conn.SubscribeSync(subject)
	} else {
		raw, err = s.conn.QueueSubscribeSync(subject, queue)
		if errors.Is(err, natsclient.ErrBadQueueName) {
			err = fmt.Errorf("%w: %w", resourcebus.ErrSubscriptionRejected, err)
		}
	}
	if err != nil {
		s.conn.RemoveStatusListener(changes)
		return nil, startupError(s.conn, subject, err)
	}

	subCtx, cancel := context.WithCancel(ctx)
	sub := &subscription{
		conn: s.conn, raw: raw, ctx: subCtx, cancel: cancel, changes: changes,
		ready: make(chan struct{}), openedOn: generation,
		onReconnect: cfg.OnReconnect, onOverflow: cfg.OnOverflow,
		onTerminalError: cfg.OnTerminalError, onError: s.onError,
	}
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

type subscription struct {
	conn            *natsclient.Conn
	raw             *natsclient.Subscription
	ctx             context.Context
	cancel          context.CancelFunc
	changes         chan natsclient.Status
	ready           chan struct{}
	readyErr        error
	openedOn        uint64
	onReconnect     func()
	onOverflow      func()
	onTerminalError func(error)
	onError         func(error)
	closeOnce       sync.Once
	closeErr        error
}

var _ resourcebus.Subscription = (*subscription)(nil)

// WaitReady waits until the broker has processed the subscription, and returns an error if the broker rejected it.
// Because the connection uses PermissionErrOnSubscribe, a permission error for this subscription is returned here.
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

// Close removes this subscription from the connection. It does not close the connection.
func (s *subscription) Close() error {
	s.closeOnce.Do(func() {
		s.cancel()
		s.conn.RemoveStatusListener(s.changes)
		err := s.raw.Unsubscribe()
		if errors.Is(err, natsclient.ErrConnectionDraining) {
			// Unsubscribe fails while the connection drains. Nothing reads this subscription after Close, so remove it
			// and its pending messages now, so the drain can finish.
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
	// Close the NATS subscription when ctx is canceled, even during a handler call.
	stopClose := context.AfterFunc(s.ctx, func() { _ = s.Close() })
	defer stopClose()

	first, err := s.firstMessage()
	if err != nil {
		s.readyErr = startupError(s.conn, s.raw.Subject, err)
	}
	close(s.ready)
	if err != nil {
		return
	}
	var dropped int
	s.notifyDrops(&dropped)
	if first != nil {
		handler(first)
	}

	var handledReconnect uint64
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
			msg, reconnected, err = s.verifyReconnect(&handledReconnect, s.flush)
		default:
			// Limit the wait, so an idle subscription still checks for reconnects.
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
	// After the PONG, this read returns any permission error for this subscription.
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
	return msg, nil
}

func (s *subscription) verifyReconnect(handled *uint64, flush func() error) (*natsclient.Msg, bool, error) {
	reconnect := s.conn.Stats().Reconnects
	if reconnect == *handled {
		return nil, false, nil
	}
	for backoff := reconnectCheckInterval; s.connectedOn(reconnect); backoff = min(backoff*2, 5*time.Second) {
		err := flush()
		if err == nil {
			break
		}
		if s.ctx.Err() != nil || s.conn.IsClosed() {
			return nil, false, err
		}
		// A disconnect cancels the PONG wait. The next CONNECTED event starts a new check.
		if !s.connectedOn(reconnect) {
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
	}
	if !s.connectedOn(reconnect) {
		return nil, false, nil
	}
	// The PONG guarantees that any permission error arrives before this read. Only the delivery goroutine reads the
	// subscription, so queued messages stay in order.
	msg, err := s.nextMessage(0)
	// A later reconnect can clear the permission result of this PONG.
	if !s.connectedOn(reconnect) {
		return msg, false, nil
	}
	if err != nil && !retryableRead(err) {
		return nil, false, err
	}
	*handled = reconnect
	return msg, true, nil
}

func (s *subscription) connectedOn(reconnect uint64) bool {
	return s.conn.IsConnected() && s.conn.Stats().Reconnects == reconnect
}

func (s *subscription) nextMessage(timeout time.Duration) (*natsclient.Msg, error) {
	msg, err := s.raw.NextMsg(timeout)
	if !errors.Is(err, natsclient.ErrPermissionViolation) {
		return msg, err
	}

	// Sending the SUB again clears nats.go's permission state, but can leave a denial in the error queue that wakes
	// NextMsg. NextMsgWithContext checks the subscription state without reading that queue.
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
	// A later successful enqueue can clear the slow-consumer flag, so compare drop counts instead.
	dropped, err := s.raw.Dropped()
	if err != nil || dropped <= *seen {
		return
	}
	*seen = dropped
	s.onOverflow()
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
	if err := s.ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(s.ctx, subscriptionFlushTimeout)
	defer cancel()
	return s.conn.FlushWithContext(ctx)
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
	// NATS shares notifications across all matching subscriptions with the same queue name, including overlapping
	// wildcard subjects. Include the scope in the name, so a subscriber for all namespaces and one for a single
	// namespace each get a copy.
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
