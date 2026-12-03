package nats_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsclient "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/grafana/grafana-app-sdk/resourcebus"
	natsbus "github.com/grafana/grafana-app-sdk/resourcebus/nats"
)

var testGVR = schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}

func TestSubscriberDelivery(t *testing.T) {
	tests := []struct {
		name  string
		group resourcebus.Group
		count int
	}{
		{name: "broadcast", count: 2},
		{name: "queue default", group: resourcebus.Group{Name: "workers"}, count: 1},
		{name: "queue round robin", group: resourcebus.Group{Name: "workers", Delivery: resourcebus.GroupDeliveryRoundRobin}, count: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			url := startServer(t)
			publisher := connect(t, url)
			first, second := connect(t, url), connect(t, url)
			events := make(chan resourcebus.Event, 8)
			for _, conn := range []*natsclient.Conn{first, second} {
				subscribe(t, t.Context(), newSubscriber(t, conn), events, resourcebus.WithGroup(tt.group))
			}

			// A mismatched subject and a decoder error must not reach handlers.
			require.NoError(t, publisher.Publish("changes.example.com.v1.widgets.other", []byte("other")))
			require.NoError(t, publisher.Publish("changes.example.com.v1.widgets.default", nil))
			require.NoError(t, publisher.Publish("changes.example.com.v1.widgets.default", []byte("one")))

			for range tt.count {
				require.Equal(t, resourcebus.Event{
					Verb: resourcebus.VerbAdded, Namespace: "default", Name: "one", ResourceVersion: "44",
				}, receiveEvent(t, events))
			}
			select {
			case extra := <-events:
				t.Fatalf("unexpected extra event: %+v", extra)
			case <-time.After(50 * time.Millisecond):
			}
		})
	}
}

func TestQueueGroupsAreScopedToTheNamespace(t *testing.T) {
	conn := connect(t, startServer(t))
	bus := newSubscriber(t, conn)
	delivered := make(chan string, 2)
	for _, namespace := range []string{"", "default"} {
		sub, err := bus.Subscribe(t.Context(), testGVR, namespace, func(_ context.Context, _ resourcebus.Event) {
			delivered <- namespace
		}, resourcebus.WithGroup(resourcebus.Group{Name: "workers"}))
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, sub.Close()) })
		readyCtx, cancel := context.WithTimeout(t.Context(), time.Second)
		require.NoError(t, sub.WaitReady(readyCtx))
		cancel()
	}
	require.NoError(t, conn.Publish("changes.example.com.v1.widgets.default", []byte("one")))
	require.ElementsMatch(t, []string{"", "default"}, []string{
		receiveEvent(t, delivered), receiveEvent(t, delivered),
	})
}

func TestSubscriptionCleanup(t *testing.T) {
	for _, byContext := range []bool{false, true} {
		t.Run(fmt.Sprintf("by context %t", byContext), func(t *testing.T) {
			conn := connect(t, startServer(t))
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			events := make(chan resourcebus.Event, 1)
			sub := subscribe(t, ctx, newSubscriber(t, conn), events)
			if byContext {
				cancel()
			} else {
				require.NoError(t, sub.Close())
			}
			require.Eventually(t, func() bool {
				return conn.NumSubscriptions() == 0
			}, time.Second, time.Millisecond)
			require.NoError(t, sub.Close())
			require.True(t, conn.IsConnected())

			readyCtx, cancelReady := context.WithTimeout(t.Context(), time.Second)
			defer cancelReady()
			require.Error(t, sub.WaitReady(readyCtx))
		})
	}
}

func TestSubscriptionReconnect(t *testing.T) {
	url := startServer(t)
	conn := connect(t, url)
	publisher := connect(t, url)
	bus := newSubscriber(t, conn)
	events := make(chan resourcebus.Event, 1)
	reconnects := make(chan struct{}, 2)
	sub := subscribe(t, t.Context(), bus, events, resourcebus.WithOnReconnect(func() { reconnects <- struct{}{} }))

	// ForceReconnect retains the connection and resubscribes on the same core server.
	require.NoError(t, conn.ForceReconnect())
	select {
	case <-reconnects:
	case <-time.After(5 * time.Second):
		t.Fatal("no reconnect notification")
	}
	require.NoError(t, publisher.Publish("changes.example.com.v1.widgets.default", []byte("one")))
	require.Equal(t, "one", receiveEvent(t, events).Name)

	require.NoError(t, sub.Close())
	reconnected := conn.StatusChanged(natsclient.CONNECTED)
	t.Cleanup(func() { conn.RemoveStatusListener(reconnected) })
	require.NoError(t, conn.ForceReconnect())
	select {
	case <-reconnected:
	case <-time.After(5 * time.Second):
		t.Fatal("connection did not reconnect")
	}
	select {
	case <-reconnects:
		t.Fatal("closed subscription received a reconnect notification")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestSubscriptionReportsPermissionDeniedAfterReconnect(t *testing.T) {
	allowed := startServer(t, &natsserver.User{Username: "watcher", Password: "test"})
	subject := subjectFor(testGVR, "default")
	denied := startServer(t, &natsserver.User{
		Username: "watcher",
		Password: "test",
		Permissions: &natsserver.Permissions{Subscribe: &natsserver.SubjectPermission{
			Deny: []string{subject},
		}},
	})
	conn := connect(t, allowed, natsclient.UserInfo("watcher", "test"), natsclient.ReconnectWait(10*time.Millisecond))
	failures := make(chan error, 2)
	bus, err := natsbus.NewSubscriber(conn, subjectFor, decode, natsbus.WithSubscriptionErrorHandler(func(err error) {
		failures <- err
	}))
	require.NoError(t, err)
	events := make(chan resourcebus.Event, 1)
	subscribe(t, t.Context(), bus, events)

	require.NoError(t, conn.Publish(subject, []byte("before reconnect")))
	require.Equal(t, "before reconnect", receiveEvent(t, events).Name)
	require.NoError(t, conn.SetServerPool([]string{denied}))
	require.NoError(t, conn.ForceReconnect())

	err = receiveEvent(t, failures)
	require.ErrorIs(t, err, natsclient.ErrPermissionViolation)
	require.ErrorIs(t, err, resourcebus.ErrSubscriptionRejected)
	require.Equal(t, denied, conn.ConnectedUrl())
	require.Eventually(t, func() bool {
		return conn.NumSubscriptions() == 0
	}, time.Second, time.Millisecond)
	require.Empty(t, failures)
}

func TestSlowConsumerSignalsRecovery(t *testing.T) {
	url := startServer(t)
	dropped := make(chan struct{}, 1)
	conn := connect(t, url, natsclient.SyncQueueLen(1), natsclient.ErrorHandler(func(_ *natsclient.Conn, _ *natsclient.Subscription, err error) {
		if errors.Is(err, natsclient.ErrSlowConsumer) {
			select {
			case dropped <- struct{}{}:
			default:
			}
		}
	}))
	publisher := connect(t, url)
	started, resume := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(resume) })
	defer unblock()
	bus, err := natsbus.NewSubscriber(conn, subjectFor, func(subject string, payload []byte) (resourcebus.Event, error) {
		if string(payload) == "hold" {
			close(started)
			<-resume
		}
		return decode(subject, payload)
	})
	require.NoError(t, err)
	events := make(chan resourcebus.Event, 5)
	recovery := make(chan struct{}, 1)
	subscribe(t, t.Context(), bus, events, resourcebus.WithOnReconnect(func() {
		select {
		case recovery <- struct{}{}:
		default:
		}
	}))

	subject := subjectFor(testGVR, "default")
	require.NoError(t, publisher.Publish(subject, []byte("hold")))
	receiveEvent(t, started)
	for range 3 {
		require.NoError(t, publisher.Publish(subject, []byte("queued")))
	}
	receiveEvent(t, dropped)
	unblock()

	receiveEvent(t, recovery)
	require.Equal(t, "hold", receiveEvent(t, events).Name)
	require.Equal(t, "queued", receiveEvent(t, events).Name)
	require.True(t, conn.IsConnected())
}

func TestWaitReadyRejectsDeniedSubscription(t *testing.T) {
	url := startServer(t, &natsserver.User{
		Username: "watcher",
		Password: "test",
		Permissions: &natsserver.Permissions{Subscribe: &natsserver.SubjectPermission{
			Deny: []string{"changes.example.com.v1.widgets.denied"},
		}},
	})
	conn := connect(t, url, natsclient.UserInfo("watcher", "test"))
	bus := newSubscriber(t, conn)
	for _, group := range []resourcebus.Group{{}, {Name: "workers"}} {
		sub, err := bus.Subscribe(t.Context(), testGVR, "denied", func(context.Context, resourcebus.Event) {},
			resourcebus.WithGroup(group))
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, sub.Close()) })
		readyCtx, cancel := context.WithTimeout(t.Context(), time.Second)
		err = sub.WaitReady(readyCtx)
		cancel()
		require.ErrorIs(t, err, resourcebus.ErrSubscriptionRejected)
		require.ErrorIs(t, err, natsclient.ErrPermissionViolation)
	}

	// A denial for another subscription must not poison this connection.
	events := make(chan resourcebus.Event, 1)
	subscribe(t, t.Context(), bus, events)
	require.NoError(t, conn.Publish("changes.example.com.v1.widgets.default", []byte("one")))
	require.Equal(t, "one", receiveEvent(t, events).Name)
}

func TestSubscriberRejectsInvalidConfiguration(t *testing.T) {
	bus, err := natsbus.NewSubscriber(nil, nil, nil)
	require.NoError(t, err)
	require.Nil(t, bus)

	url := startServer(t)
	_, err = natsbus.NewSubscriber(connect(t, url, natsclient.PermissionErrOnSubscribe(false)), subjectFor, decode)
	require.Error(t, err)

	conn := connect(t, url)
	_, err = natsbus.NewSubscriber(conn, nil, decode)
	require.Error(t, err)
	_, err = natsbus.NewSubscriber(conn, subjectFor, nil)
	require.Error(t, err)

	events := make(chan resourcebus.Event, 1)
	handler := func(_ context.Context, event resourcebus.Event) { events <- event }
	bus = newSubscriber(t, conn)
	_, err = bus.Subscribe(t.Context(), testGVR, "default", handler,
		resourcebus.WithGroup(resourcebus.Group{Name: "workers", Delivery: "sticky"}))
	require.ErrorIs(t, err, resourcebus.ErrSubscriptionRejected)
	_, err = bus.Subscribe(t.Context(), testGVR, "invalid namespace", handler)
	require.ErrorIs(t, err, resourcebus.ErrSubscriptionRejected)
	require.Zero(t, conn.NumSubscriptions())
}

func newSubscriber(t *testing.T, conn *natsclient.Conn) resourcebus.Subscriber {
	t.Helper()
	bus, err := natsbus.NewSubscriber(conn, subjectFor, decode)
	require.NoError(t, err)
	return bus
}

func subscribe(t *testing.T, ctx context.Context, bus resourcebus.Subscriber, events chan<- resourcebus.Event,
	opts ...resourcebus.SubscribeOption) resourcebus.Subscription {
	t.Helper()
	sub, err := bus.Subscribe(ctx, testGVR, "default", func(_ context.Context, event resourcebus.Event) {
		events <- event
	}, opts...)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sub.Close()) })
	readyCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	require.NoError(t, sub.WaitReady(readyCtx))
	return sub
}

func subjectFor(gvr schema.GroupVersionResource, namespace string) string {
	if namespace == "" {
		namespace = "*"
	}
	return fmt.Sprintf("changes.%s.%s.%s.%s", gvr.Group, gvr.Version, gvr.Resource, namespace)
}

func decode(subject string, payload []byte) (resourcebus.Event, error) {
	if len(payload) == 0 {
		return resourcebus.Event{}, errors.New("invalid change")
	}
	namespace := subject[strings.LastIndexByte(subject, '.')+1:]
	return resourcebus.Event{
		Verb: resourcebus.VerbAdded, Namespace: namespace, Name: string(payload), ResourceVersion: "44",
	}, nil
}

func startServer(t *testing.T, users ...*natsserver.User) string {
	t.Helper()
	srv, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: natsserver.RANDOM_PORT, Users: users})
	require.NoError(t, err)
	t.Cleanup(srv.WaitForShutdown)
	t.Cleanup(srv.Shutdown)
	go srv.Start()
	require.True(t, srv.ReadyForConnections(5*time.Second))
	return srv.ClientURL()
}

func connect(t *testing.T, url string, opts ...natsclient.Option) *natsclient.Conn {
	t.Helper()
	opts = append([]natsclient.Option{natsclient.PermissionErrOnSubscribe(true)}, opts...)
	conn, err := natsclient.Connect(url, opts...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

func receiveEvent[T any](t *testing.T, events <-chan T) T {
	t.Helper()
	select {
	case event := <-events:
		return event
	case <-time.After(time.Second):
		t.Fatal("subscription did not deliver an event")
		var zero T
		return zero
	}
}
