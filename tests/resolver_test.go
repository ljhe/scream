package tests

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ljhe/scream/core"
	"github.com/ljhe/scream/core/addressbook"
	"github.com/ljhe/scream/def"
	"github.com/ljhe/scream/internal/etcdtest"
	"github.com/ljhe/scream/router/msg"
	"github.com/ljhe/scream/tests/mock"
	"github.com/stretchr/testify/require"
)

func TestActorResolvers(t *testing.T) {
	endpoint := etcdtest.Start(t)
	ctx := t.Context()
	f := mock.BuildActorFactory()
	f.Get("mockc").Kind = core.ActorKindVirtual
	f.Get("mockb").Kind = core.ActorKindVirtual
	start := func(id string, port int) core.ISystem {
		n := newClusterNode(t, endpoint, core.NodeWithID(id),
			core.NodeWithServiceInfo("127.0.0.1", port),
			core.NodeWithLoader(mock.BuildDefaultActorLoader(f)), core.NodeWithFactory(f))
		return n.System()
	}
	a := start("a", freePort(t))
	port := freePort(t)
	b := start("b", port)
	const id = "player-42"
	_, err := b.Loader("mockc").WithID(id).Register(ctx)
	require.NoError(t, err)
	_, err = a.AddressBook().GetByID(ctx, id)
	require.ErrorIs(t, err, addressbook.ErrUnknownActor)
	count, err := a.AddressBook().GetActorTypeCount(ctx, "mockc")
	require.NoError(t, err)
	require.Zero(t, count)
	call := func(sys core.ISystem) error {
		m := msg.NewBuilder(ctx).Build()
		if err := sys.Call(id, "mockc", "ping", m); err != nil {
			return err
		}
		require.Equal(t, "pong", msg.GetResCustomField[string](m, "pong"))
		return nil
	}
	require.NoError(t, call(b))
	require.ErrorIs(t, call(a), addressbook.ErrUnknownActor)
	remote := func(_ context.Context, req core.RouteRequest) (core.AddressInfo, error) {
		require.Equal(t, "a", req.NodeID)
		return core.AddressInfo{Node: "b", Ip: "127.0.0.1", Port: port}, nil
	}
	require.NoError(t, a.SetVirtualResolver(remote))
	require.NoError(t, call(a))
	for _, symbol := range []string{def.SymbolWildcard, def.SymbolLocalFirst, def.SymbolAll, def.SymbolGroup} {
		require.Error(t, a.Send(symbol, "mockc", "ping", msg.NewBuilder(ctx).Build()))
	}
	_, err = b.Loader("mockb").WithID("inbox").Register(ctx)
	require.NoError(t, err)
	before := atomic.LoadInt64(&mock.BechmarkCallReceivedMessageCount)
	require.NoError(t, a.Send("inbox", "mockb", "call_benchmark", msg.NewBuilder(ctx).Build()))
	require.Eventually(t, func() bool {
		return atomic.LoadInt64(&mock.BechmarkCallReceivedMessageCount) == before+1
	}, time.Second, time.Millisecond)

	// Concurrent local registration must still reserve the ID exactly once.
	var wg sync.WaitGroup
	var created atomic.Int32
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := a.Loader("mockc").WithID(id).Register(ctx)
			if err == nil {
				created.Add(1)
			} else if !errors.Is(err, core.ErrActorRegisterRepeat) {
				t.Errorf("register: %v", err)
			}
		}()
	}
	wg.Wait()
	require.EqualValues(t, 1, created.Load())
	require.NoError(t, b.Unregister(id, "mockc"))
	require.Error(t, call(a)) // remote override still wins over the local mailbox
	blocked := errors.New("virtual routing disabled")
	require.NoError(t, a.SetVirtualResolver(func(context.Context, core.RouteRequest) (core.AddressInfo, error) {
		return core.AddressInfo{}, blocked
	}))
	require.ErrorIs(t, call(a), blocked)
	require.NoError(t, a.SetVirtualResolver(nil))
	require.NoError(t, call(a))
	require.NoError(t, a.Unregister(id, "mockc"))
	require.ErrorIs(t, call(a), addressbook.ErrUnknownActor)

	var stopped sync.WaitGroup
	a.Exit(&stopped)
	stopped.Wait()
	require.Error(t, a.SetVirtualResolver(remote))
}

func TestServiceRoutingIgnoresVirtualResolver(t *testing.T) {
	endpoint := etcdtest.Start(t)
	ctx := t.Context()
	a := startDiscoveryNode(t, endpoint, "a").System()
	b := startDiscoveryNode(t, endpoint, "b").System()
	blocked := errors.New("virtual routing disabled")
	require.NoError(t, a.SetVirtualResolver(func(context.Context, core.RouteRequest) (core.AddressInfo, error) {
		return core.AddressInfo{}, blocked
	}))
	_, err := b.Loader("mockc").WithID("remote").Register(ctx)
	require.NoError(t, err)
	waitForService(t, a.AddressBook(), "remote", "b")
	check := func(target, want string) {
		t.Helper()
		m := msg.NewBuilder(ctx).Build()
		require.NoError(t, a.Call(target, "mockc", "ping", m))
		require.Equal(t, want, m.Req.Header.TargetActorID)
		require.Equal(t, "pong", msg.GetResCustomField[string](m, "pong"))
	}
	check("remote", "remote")
	check(def.SymbolWildcard, "remote")
	check(def.SymbolLocalFirst, "remote")
	require.NoError(t, a.Send("remote", "mockc", "ping", msg.NewBuilder(ctx).Build()))

	_, err = a.Loader("mockc").WithID("local").Register(ctx)
	require.NoError(t, err)
	check("local", "local")
	check(def.SymbolLocalFirst, "local")
	check(def.SymbolWildcard, "local")
	require.ErrorIs(t, a.Send("missing", "mockc", "ping", msg.NewBuilder(ctx).Build()), addressbook.ErrUnknownActor)
}
