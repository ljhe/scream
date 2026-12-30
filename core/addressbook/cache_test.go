package addressbook

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/ljhe/scream/3rd/etcd"
	"github.com/ljhe/scream/core"
	"github.com/ljhe/scream/internal/etcdtest"
	"github.com/stretchr/testify/require"
)

func TestAddressBookCachedLookups(t *testing.T) {
	endpoint := etcdtest.Start(t)
	ctx := t.Context()
	owner := openBook(t, endpoint, "cache", "node/a")
	require.NoError(t, owner.Register(ctx, "chat/v1", "room/%", 10))

	// A late joiner must see existing services as soon as Open returns
	startup, cancel := context.WithCancel(ctx)
	ab, err := Open(startup, core.AddressInfo{Node: "reader"}, Config{
		ClusterID: "cache", Endpoints: []string{endpoint},
	})
	cancel()
	require.NoError(t, err)
	t.Cleanup(func() { _ = ab.Clear(context.Background()) })
	want, err := ab.GetByID(ctx, "room/%")
	require.NoError(t, err)
	require.Equal(t, "node/a", want.Node)
	require.NoError(t, owner.Register(ctx, "other", "new", 1))
	waitForActor(t, ab, "new", "node/a")

	// Make both Get and Txn unavailable including for cache misses
	require.NoError(t, ab.sd.Cli.Close())
	<-ab.watchDone
	info, err := ab.GetByID(ctx, "room/%")
	require.NoError(t, err)
	require.Equal(t, want, info)
	items, err := ab.GetByType(ctx, "chat/v1")
	require.NoError(t, err)
	require.Equal(t, []core.AddressInfo{want}, items)
	items[0].Node = "modified"
	count, err := ab.GetActorTypeCount(ctx, "chat/v1")
	require.NoError(t, err)
	require.Equal(t, int64(1), count)
	picked, err := ab.GetWildcardActor(ctx, "reader", "chat/v1")
	require.NoError(t, err)
	require.Equal(t, want, picked)
	light, err := ab.GetLowWeightNodeForActor(ctx, "chat/v1")
	require.NoError(t, err)
	require.Equal(t, "reader", light.Node)
	_, err = ab.GetByID(ctx, "missing")
	require.ErrorIs(t, err, ErrUnknownActor)
	_, err = ab.GetWildcardActor(ctx, "reader", "missing")
	require.ErrorIs(t, err, ErrUnknownActor)
	_, err = ab.GetByID(startup, "room/%")
	require.ErrorIs(t, err, context.Canceled)
}

func TestAddressBookWatchRecovery(t *testing.T) {
	endpoint := etcdtest.Start(t)
	ctx := t.Context()
	owner := openBook(t, endpoint, "recovery", "owner")
	reader := openBook(t, endpoint, "recovery", "reader")

	// Write in the gap between the snapshot and the start of the stream
	reader.stopWatch()
	<-reader.watchDone
	next := reader.cache.revision + 1
	require.NoError(t, owner.Register(ctx, "original", "id", 10))
	reader.startWatch(next)
	waitForActor(t, reader, "id", "owner")

	// Discard the missed history so only a full snapshot can remove the old entry
	reader.stopWatch()
	<-reader.watchDone
	next = reader.cache.revision + 1
	require.NoError(t, owner.Unregister(ctx, "id", 10))
	require.NoError(t, owner.Register(ctx, "new", "replacement", 2))
	resp, err := owner.sd.KV.Get(ctx, owner.nodeKey)
	require.NoError(t, err)
	require.Greater(t, resp.Header.Revision, next)
	_, err = owner.sd.Cli.Compact(ctx, resp.Header.Revision)
	require.NoError(t, err)
	reader.startWatch(next)
	waitForActor(t, reader, "replacement", "owner")
	_, err = reader.GetByID(ctx, "id")
	require.ErrorIs(t, err, ErrUnknownActor)
	count, err := reader.GetActorTypeCount(ctx, "original")
	require.NoError(t, err)
	require.Zero(t, count)

	// Keep receiving new updates after the rebuild
	require.NoError(t, owner.Unregister(ctx, "replacement", 2))
	waitForActor(t, reader, "replacement", "")
	require.NoError(t, reader.Clear(ctx))
	_, err = reader.GetByType(ctx, "new")
	require.ErrorIs(t, err, etcd.ErrClosed)
}

func TestAddressCacheRevisionOrdering(t *testing.T) {
	ctx := t.Context()
	ab := &AddressBook{}
	c := &ab.cache
	c.replace(newAddressIndex(), 1)
	local := nodeRecord{AddressInfo: core.AddressInfo{Node: "a"}}
	first := actorRecord{AddressInfo: core.AddressInfo{Node: "a", ActorTy: "old", ActorId: "id"}}
	c.commit(3, local, "id", &first)
	info, err := ab.GetByID(ctx, "id")
	require.NoError(t, err)
	require.Equal(t, first.AddressInfo, info)
	c.commit(5, local, "id", nil)
	_, err = ab.GetByID(ctx, "id")
	require.ErrorIs(t, err, ErrUnknownActor)

	// Late commit responses and replayed puts cannot undo a newer deletion
	c.commit(3, local, "id", &first)
	put := cacheChange{key: cacheKey{"actors", "id"}, actor: &first.AddressInfo, revision: 3}
	c.applyBatch([]cacheChange{put})
	_, err = ab.GetByID(ctx, "id")
	require.ErrorIs(t, err, ErrUnknownActor)

	// An in-flight snapshot also needs to retain the newer local write
	stale := newAddressIndex()
	stale.apply(put)
	c.replace(stale, 3)
	_, err = ab.GetByID(ctx, "id")
	require.ErrorIs(t, err, ErrUnknownActor)

	// Earlier changes on unrelated keys must still be delivered
	peer := core.AddressInfo{Node: "b", ActorTy: "other", ActorId: "peer"}
	c.applyBatch([]cacheChange{
		{key: cacheKey{"nodes", "b"}, node: &nodeRecord{AddressInfo: core.AddressInfo{Node: "b"}}, revision: 4},
		{key: cacheKey{"actors", "peer"}, actor: &peer, revision: 4},
		{key: cacheKey{"actors", "id"}, revision: 5},
		{key: cacheKey{"nodes", "a"}, node: &local, revision: 5},
	})
	require.Empty(t, c.pending)
	got, err := ab.GetWildcardActor(ctx, "a", "other")
	require.NoError(t, err)
	require.Equal(t, peer, got)
	c.applyBatch([]cacheChange{put})
	require.Empty(t, c.byType["old"])

	// Reuse the ID on another node and replace its type without leaving a stale index
	newInfo := core.AddressInfo{Node: "b", ActorTy: "new", ActorId: "id"}
	c.applyBatch([]cacheChange{
		{key: put.key, actor: &first.AddressInfo, revision: 6},
		{key: put.key, actor: &newInfo, revision: 7},
	})
	require.NotContains(t, c.byType, "old")
	got, err = ab.GetByID(ctx, "id")
	require.NoError(t, err)
	require.Equal(t, newInfo, got)
}

func BenchmarkAddressBookGetByID(b *testing.B) {
	ctx := b.Context()
	ab, err := Open(ctx, core.AddressInfo{Node: "owner"}, Config{
		ClusterID: "bench", Endpoints: []string{etcdtest.Start(b)},
	})
	require.NoError(b, err)
	b.Cleanup(func() { require.NoError(b, ab.Clear(context.Background())) })
	const id = "chat-1"
	require.NoError(b, ab.Register(ctx, "chat", id, 1))

	b.Run("Cache", func(b *testing.B) {
		for b.Loop() {
			if info, err := ab.GetByID(ctx, id); err != nil || info.ActorId != id {
				b.Fatalf("cache lookup: info=%v err=%v", info, err)
			}
		}
	})
	b.Run("DirectEtcd", func(b *testing.B) {
		for b.Loop() {
			resp, err := ab.sd.KV.Get(ctx, ab.actorKey(id))
			if err != nil || len(resp.Kvs) != 1 {
				b.Fatalf("etcd lookup: response=%v err=%v", resp, err)
			}
			var info core.AddressInfo
			if err := json.Unmarshal(resp.Kvs[0].Value, &info); err != nil || info.ActorId != id {
				b.Fatalf("decode: info=%v err=%v", info, err)
			}
		}
	})
}
