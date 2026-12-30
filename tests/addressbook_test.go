package tests

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ljhe/scream/3rd/etcd"
	"github.com/ljhe/scream/core"
	"github.com/ljhe/scream/core/addressbook"
	"github.com/ljhe/scream/core/node"
	"github.com/ljhe/scream/def"
	"github.com/ljhe/scream/internal/etcdtest"
	"github.com/ljhe/scream/router/msg"
	"github.com/ljhe/scream/tests/mock"
	"github.com/stretchr/testify/require"
)

func freePort(t testing.TB) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func startDiscoveryNode(t *testing.T, endpoint, id string) core.INode {
	t.Helper()
	n := newClusterNode(t, endpoint,
		core.NodeWithClusterID("test"), core.NodeWithID(id),
		core.NodeWithServiceInfo("127.0.0.1", freePort(t)),
		core.NodeWithLoader(loader), core.NodeWithFactory(factory))
	require.NoError(t, n.Init())
	return n
}

// Wait for peer discovery without replaying any business messages
func waitForService(t *testing.T, book core.IAddressBook, id, node string) {
	t.Helper()
	ctx := t.Context()
	require.Eventually(t, func() bool {
		info, err := book.GetByID(ctx, id)
		if node == "" {
			return errors.Is(err, addressbook.ErrUnknownActor)
		}
		return err == nil && info.Node == node
	}, 5*time.Second, 10*time.Millisecond, "service %q on node %q", id, node)
}

func TestEtcdRemoteRouting(t *testing.T) {
	endpoint := etcdtest.Start(t)
	a := startDiscoveryNode(t, endpoint, "sender")
	b := startDiscoveryNode(t, endpoint, "receiver")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	_, err := b.System().Loader("mockb").WithID("worker").Register(ctx)
	require.NoError(t, err)
	_, err = b.System().Loader("mockc").WithID("target").Register(ctx)
	require.NoError(t, err)
	_, err = a.System().Loader("mockc").WithID("target").Register(ctx)
	require.ErrorIs(t, err, core.ErrActorRegisterRepeat)
	require.ErrorIs(t, a.System().Unregister("target", "mockc"), addressbook.ErrUnknownActor)
	waitForService(t, a.System().AddressBook(), "target", b.ID())

	// Send must work even before the first Call opens a gRPC connection
	atomic.StoreInt64(&mock.BechmarkCallReceivedMessageCount, 0)
	err = a.System().Send(def.SymbolWildcard, "mockb", "call_benchmark", msg.NewBuilder(ctx).Build())
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return atomic.LoadInt64(&mock.BechmarkCallReceivedMessageCount) == 1
	}, 3*time.Second, 10*time.Millisecond)

	for _, target := range []string{"target", def.SymbolWildcard, def.SymbolLocalFirst} {
		m := msg.NewBuilder(ctx).Build()
		require.NoError(t, a.System().Call(target, "mockc", "ping", m))
		require.Equal(t, "target", m.Req.Header.TargetActorID)
		require.Equal(t, "pong", msg.GetResCustomField[string](m, "pong"))
	}
	require.NoError(t, b.System().Unregister("target", "mockc"))
	waitForService(t, a.System().AddressBook(), "target", "")
	err = a.System().Call("target", "mockc", "ping", msg.NewBuilder(ctx).Build())
	require.ErrorIs(t, err, addressbook.ErrUnknownActor)
	stopNode(b)
	waitForService(t, a.System().AddressBook(), "worker", "")
	_, err = a.System().AddressBook().GetByID(ctx, "sender_MockDynamicPicker")
	require.NoError(t, err)
}

func TestDynamicPicker(t *testing.T) {
	endpoint := etcdtest.Start(t)
	a := startDiscoveryNode(t, endpoint, "heavy")
	b := startDiscoveryNode(t, endpoint, "light")
	ctx := t.Context()
	waitForService(t, a.System().AddressBook(), "light_MockDynamicPicker", b.ID())
	_, err := a.System().Loader("mockb").WithID("existing").Register(ctx)
	require.NoError(t, err)
	require.NoError(t, a.System().Loader("mockc").WithID("requested").Picker(ctx))
	require.Eventually(t, func() bool {
		actors, err := a.System().AddressBook().GetByType(ctx, "mockc")
		if err != nil || len(actors) != 1 || actors[0].Node != b.ID() {
			return false
		}
		_, err = b.System().FindActor(ctx, actors[0].ActorId)
		return err == nil
	}, 5*time.Second, 20*time.Millisecond)
}

func TestDiscoveryStartup(t *testing.T) {
	endpoint := etcdtest.Start(t)
	opts := []core.NodeOption{core.NodeWithEtcdEndpoints(endpoint), core.NodeWithID("one"),
		core.NodeWithLoader(loader), core.NodeWithFactory(factory)}
	listener, err := net.Listen("tcp", ":0")
	require.NoError(t, err)
	defer listener.Close()
	// A failed bind must release the node ID immediately
	_, err = node.NewProcess(append(opts, core.NodeWithPort(listener.Addr().(*net.TCPAddr).Port))...)
	require.Error(t, err)
	n, err := node.NewProcess(opts...)
	require.NoError(t, err)
	t.Cleanup(func() { stopNode(n) })
	_, err = node.NewProcess(opts...)
	require.ErrorIs(t, err, etcd.ErrAlreadyRegistered)
	require.Same(t, n, node.Get())
	_, err = node.NewProcess(append(opts, core.NodeWithEtcdEndpoints(""))...)
	require.Error(t, err)
}
