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
	"sync"
	"time"

	natsclient "github.com/nats-io/nats.go"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/grafana/grafana-app-sdk/resourcebus"
)

const subscriptionFlushTimeout = 30 * time.Second

// NewSubscriber adapts a caller-owned connection to the resource bus. A nil
// connection returns a nil subscriber so informers can fall back to API watches.
// The caller supplies the subject for each resource and namespace (an empty
// namespace means all namespaces) and the decoder for published notifications.
// Decode runs on the delivery path. A decode error drops that message.
// Queue names are derived from the resource, namespace, and group name.
//
// The caller manages the connection, including authentication and shutdown.
// It must enable nats.PermissionErrOnSubscribe(true) so WaitReady can report
// a subscription's permission error. NATS reports server subscription limits
// through the connection's asynchronous error handler. Closing a subscription
// only removes that subscription.
func NewSubscriber(
	conn *natsclient.Conn,
	subjectFor func(schema.GroupVersionResource, string) string,
	decode func(subject string, payload []byte) (resourcebus.Event, error),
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
	return &subscriber{conn: conn, subjectFor: subjectFor, decode: decode}, nil
}

type subscriber struct {
	conn       *natsclient.Conn
	subjectFor func(schema.GroupVersionResource, string) string
	decode     func(string, []byte) (resourcebus.Event, error)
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
	// Listen before sending SUB so a reconnect during setup is observed. Status
	// listeners leave any reconnect callback owned by the caller in place.
	statuses := []natsclient.Status{natsclient.CLOSED}
	if cfg.OnReconnect != nil {
		statuses = append(statuses, natsclient.CONNECTED)
	}
	changes := s.conn.StatusChanged(statuses...)
	var raw *natsclient.Subscription
	var err error
	if cfg.Group.Name == "" {
		raw, err = s.conn.SubscribeSync(subject)
	} else {
		raw, err = s.conn.QueueSubscribeSync(subject, queueName(cfg.Group.Name, gvr, namespace))
	}
	if err != nil {
		s.conn.RemoveStatusListener(changes)
		return nil, subscribeError(subject, err)
	}

	subCtx, cancel := context.WithCancel(ctx)
	sub := &subscription{conn: s.conn, raw: raw, ctx: subCtx, cancel: cancel, changes: changes, ready: make(chan struct{})}
	go sub.watchConnection(cfg.OnReconnect)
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
	conn      *natsclient.Conn
	raw       *natsclient.Subscription
	ctx       context.Context
	cancel    context.CancelFunc
	changes   chan natsclient.Status
	ready     chan struct{}
	readyErr  error
	closeOnce sync.Once
	closeErr  error
}

var _ resourcebus.Subscription = (*subscription)(nil)

func (s *subscription) WaitReady(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-s.ready:
		if s.readyErr != nil {
			return s.readyErr
		}
		return s.ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *subscription) Close() error {
	s.closeOnce.Do(func() {
		s.cancel()
		s.conn.RemoveStatusListener(s.changes)
		if err := s.raw.Unsubscribe(); !errors.Is(err, natsclient.ErrConnectionClosed) && !errors.Is(err, natsclient.ErrBadSubscription) {
			s.closeErr = err
		}
	})
	return s.closeErr
}

func (s *subscription) deliver(handler func(*natsclient.Msg)) {
	defer func() { _ = s.Close() }()

	first, err := s.firstMessage()
	s.readyErr = err
	close(s.ready)
	if err != nil {
		return
	}
	if first != nil {
		handler(first)
	}

	for s.ctx.Err() == nil {
		for msg, err := range s.raw.Msgs() {
			if errors.Is(err, natsclient.ErrSlowConsumer) {
				break // The client dropped messages and can continue reading.
			}
			if err != nil {
				return
			}
			handler(msg)
		}
	}
}

func (s *subscription) firstMessage() (*natsclient.Msg, error) {
	if err := s.flush(); err != nil {
		return nil, err
	}
	// After PONG, nats.go has recorded any permission error for this SUB.
	// A nonblocking read surfaces that error or returns an already queued
	// message. The delivery loop handles that message before reading another.
	msg, err := s.raw.NextMsg(0)
	// A full client buffer can drop early messages while the subscription starts.
	if errors.Is(err, natsclient.ErrTimeout) || errors.Is(err, natsclient.ErrSlowConsumer) {
		return nil, nil
	}
	if err != nil {
		return nil, subscribeError(s.raw.Subject, err)
	}
	return msg, nil
}

func (s *subscription) watchConnection(onReconnect func()) {
	defer func() { _ = s.Close() }()
	for {
		select {
		case <-s.ctx.Done():
			return
		case status, ok := <-s.changes:
			if !ok || status == natsclient.CLOSED {
				return
			}
			if status == natsclient.CONNECTED && s.flush() == nil && s.ctx.Err() == nil {
				onReconnect()
			}
		}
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
