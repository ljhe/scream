package addressbook

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ljhe/scream/3rd/etcd"
	"github.com/ljhe/scream/core"
	"github.com/ljhe/scream/internal/etcdtest"
	"github.com/stretchr/testify/require"
	clientv3 "go.etcd.io/etcd/client/v3"
)

func openBook(t *testing.T, endpoint, cluster, id string) *AddressBook {
	t.Helper()
	ab, err := Open(t.Context(), core.AddressInfo{Node: id, Ip: "127.0.0.1", Port: 8888}, Config{
		ClusterID: cluster, Endpoints: []string{endpoint},
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, ab.Clear(context.Background())) })
	return ab
}

func waitForActor(t *testing.T, ab *AddressBook, id, node string) {
	t.Helper()
	ctx := t.Context()
	require.Eventually(t, func() bool {
		info, err := ab.GetByID(ctx, id)
		if node == "" {
			return errors.Is(err, ErrUnknownActor)
		}
		return err == nil && info.Node == node
	}, 5*time.Second, 10*time.Millisecond, "actor %q on node %q", id, node)
}

func TestAddressBookLifecycle(t *testing.T) {
	endpoint := etcdtest.Start(t)
	ctx := t.Context()
	a := openBook(t, endpoint, "game/a", "a")
	b := openBook(t, endpoint, "game/a", "b")
	separate := openBook(t, endpoint, "game", "a")
	_, err := Open(ctx, core.AddressInfo{Node: "a"}, Config{ClusterID: "game/a", Endpoints: []string{endpoint}})
	require.ErrorIs(t, err, etcd.ErrAlreadyRegistered)

	const id = "user/101"
	require.NoError(t, a.Register(ctx, "user/v1", id, 7))
	require.ErrorIs(t, b.Register(ctx, "another", id, 1), core.ErrActorRegisterRepeat)
	require.NoError(t, separate.Register(ctx, "another", id, 1))
	require.ErrorIs(t, b.Unregister(ctx, id, 7), ErrNotOwner)
	waitForActor(t, b, id, "a")
	addr, err := b.GetByID(ctx, id)
	require.NoError(t, err)
	require.Equal(t, core.AddressInfo{ActorId: id, ActorTy: "user/v1", Node: "a", Ip: "127.0.0.1", Port: 8888}, addr)
	actors, err := b.GetByType(ctx, "user/v1")
	require.NoError(t, err)
	require.Equal(t, []core.AddressInfo{addr}, actors)
	count, err := b.GetActorTypeCount(ctx, "user")
	require.NoError(t, err)
	require.Zero(t, count)

	require.Eventually(t, func() bool {
		light, err := a.GetLowWeightNodeForActor(ctx, "user/v1")
		return err == nil && light.Node == "b"
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, b.Register(ctx, "user/v1", "user/102", 3))
	waitForActor(t, a, "user/102", "b")
	local, err := a.GetWildcardActor(ctx, "a", "user/v1")
	require.NoError(t, err)
	require.Equal(t, "a", local.Node)
	remote, err := a.GetWildcardActor(ctx, "other", "user/v1")
	require.NoError(t, err)
	require.Equal(t, "b", remote.Node)
	require.NoError(t, a.Unregister(ctx, id, 0))
	require.ErrorIs(t, a.Unregister(ctx, id, 7), ErrUnknownActor)
	waitForActor(t, b, id, "")
	light, err := b.GetLowWeightNodeForActor(ctx, "user/v1")
	require.NoError(t, err)
	require.Equal(t, "a", light.Node)

	require.NoError(t, b.Clear(ctx))
	waitForActor(t, a, "user/102", "")
	_, err = a.GetWildcardActor(ctx, "a", "user/v1")
	require.ErrorIs(t, err, ErrUnknownActor)
	other, err := separate.GetByID(ctx, id)
	require.NoError(t, err)
	require.Equal(t, "another", other.ActorTy)
}

func TestConcurrentRegistrationLimits(t *testing.T) {
	endpoint := etcdtest.Start(t)
	ctx := t.Context()
	a := openBook(t, endpoint, "cluster", "a")
	b := openBook(t, endpoint, "cluster", "b")
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, book := range []*AddressBook{a, b} {
		go func() {
			<-start
			results <- book.RegisterWithLimits(ctx, "singleton", book.NodeID, 1, 1, false)
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	require.NoError(t, first)
	require.ErrorIs(t, second, ErrTypeLimit)
	require.Eventually(t, func() bool {
		count, err := b.GetActorTypeCount(ctx, "singleton")
		return err == nil && count == 1
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, a.RegisterWithLimits(ctx, "unique", "one", 2, 0, true))
	require.ErrorIs(t, a.RegisterWithLimits(ctx, "unique", "two", 2, 0, true), ErrTypeLimit)
	require.NoError(t, b.RegisterWithLimits(ctx, "unique", "two", 2, 0, true))
}

func TestLostLeaseAndNodeReplacement(t *testing.T) {
	endpoint := etcdtest.Start(t)
	ctx := t.Context()
	old := openBook(t, endpoint, "cluster", "old")
	observer := openBook(t, endpoint, "cluster", "observer")
	require.NoError(t, old.Register(ctx, "kind", "id", 1))
	waitForActor(t, observer, "id", "old")

	// Revoke from an independent client to simulate the server expiring an abandoned lease
	_, err := observer.sd.Cli.Revoke(ctx, old.lease)
	require.NoError(t, err)
	for _, key := range []string{old.nodeKey, old.actorKey("id"), old.typePrefix("kind") + "id"} {
		resp, err := observer.sd.KV.Get(ctx, key)
		require.NoError(t, err)
		require.Zero(t, resp.Count)
	}
	waitForActor(t, observer, "id", "")
	replacement := openBook(t, endpoint, "cluster", "old")
	require.NoError(t, replacement.Register(ctx, "kind", "id", 1))
	require.ErrorIs(t, old.Unregister(ctx, "id", 1), ErrLeaseLost)
	require.ErrorIs(t, old.Register(ctx, "kind", "stale", 1), ErrLeaseLost)
	require.NoError(t, old.Clear(ctx))
	resp, err := observer.sd.KV.Get(ctx, replacement.prefix, clientv3.WithPrefix())
	require.NoError(t, err)
	require.Equal(t, int64(4), resp.Count)
	waitForActor(t, observer, "id", "old")
}

func TestPickNode(t *testing.T) {
	_, err := pickNode(nil, "player")
	require.Error(t, err)
	nodes := map[string]nodeRecord{
		"a": {AddressInfo: core.AddressInfo{Node: "a"}, Weight: 10, Counts: map[string]int{"player": 2}},
		"b": {AddressInfo: core.AddressInfo{Node: "b"}, Weight: 10, Counts: map[string]int{"other": 4}},
		"c": {AddressInfo: core.AddressInfo{Node: "c"}, Weight: 20},
	}
	best, err := pickNode(nodes, "player")
	require.NoError(t, err)
	require.Equal(t, "b", best.Node)
	best, err = pickNode(nodes, "other")
	require.NoError(t, err)
	require.Equal(t, "a", best.Node)
}

func TestAddressBookLeaseExpiry(t *testing.T) {
	endpoint := etcdtest.Start(t)
	ctx := t.Context()
	observer := openBook(t, endpoint, "expiry", "observer")
	owner, err := Open(ctx, core.AddressInfo{Node: "worker"}, Config{
		ClusterID: "expiry", Endpoints: []string{endpoint},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Clear(context.Background()) })
	require.NoError(t, owner.Register(ctx, "kind", "actor", 5))
	waitForActor(t, observer, "actor", "worker")
	lease, err := observer.sd.Cli.TimeToLive(ctx, owner.lease)
	require.NoError(t, err)
	require.Equal(t, int64(5), lease.GrantedTTL)
	// Break the connection without revoking the lease to exercise actual TTL expiry
	require.NoError(t, owner.sd.Cli.Close())
	_, err = observer.GetByID(ctx, "actor")
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		resp, err := observer.sd.KV.Get(ctx, observer.prefix, clientv3.WithPrefix())
		return err == nil && len(resp.Kvs) == 1 && string(resp.Kvs[0].Key) == observer.nodeKey
	}, 20*time.Second, 200*time.Millisecond)
	waitForActor(t, observer, "actor", "")
	count, err := observer.GetActorTypeCount(ctx, "kind")
	require.NoError(t, err)
	require.Zero(t, count)
}

func TestAddressBookValidation(t *testing.T) {
	_, err := Open(t.Context(), core.AddressInfo{Node: "n"}, Config{ClusterID: " "})
	require.Error(t, err)
	_, err = Open(t.Context(), core.AddressInfo{Node: "n"}, Config{ClusterID: "cluster", Endpoints: []string{" "}})
	require.Error(t, err)

	a := openBook(t, etcdtest.Start(t), "cluster", "a")
	require.Error(t, a.Register(t.Context(), "", "id", 1))
	for _, id := range []string{"", " ", "?", "~", "#", "*"} {
		require.Error(t, a.Register(t.Context(), "chat", id, 1))
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	cancel()
	err = a.Register(ctx, "kind", "id", 1)
	require.ErrorIs(t, err, context.Canceled)
}
