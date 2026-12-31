package addressbook

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/cespare/xxhash/v2"
	"github.com/ljhe/scream/3rd/etcd"
	"github.com/ljhe/scream/core"
	"github.com/ljhe/scream/def"
	"github.com/ljhe/scream/internal/etcdtest"
	"github.com/stretchr/testify/require"
	"go.etcd.io/etcd/api/v3/mvccpb"
)

func TestResolveHash(t *testing.T) {
	ab := &AddressBook{}
	ctx := t.Context()
	req := core.RouteRequest{ActorID: "player-42", ActorType: "player"}
	idx := newAddressIndex()
	put := func(id, ip string, port uint16) {
		n := nodeRecord{AddressInfo: core.AddressInfo{Node: id, Ip: ip, Port: port}}
		idx.apply(cacheChange{key: cacheKey{"nodes", id}, node: &n})
	}
	put("local", "127.0.0.1", 0)
	put("missing-ip", "", 8000)
	ab.cache.replace(idx, 1)
	_, err := ab.ResolveHash(ctx, req)
	require.ErrorIs(t, err, ErrNoRoutableNode)

	idx = newAddressIndex()
	put("c", "127.0.0.1", 8003)
	put("a", "127.0.0.1", 8001)
	put("b", "127.0.0.1", 8002)
	put("b", "127.0.0.1", 8004)
	require.Equal(t, []string{"a", "b", "c"}, idx.routable)
	ab.cache.replace(idx, 2)
	info, err := ab.ResolveHash(ctx, req)
	require.NoError(t, err)
	require.Equal(t, idx.routable[xxhash.Sum64String(req.ActorID)%3], info.Node)
	require.Equal(t, req.ActorID, info.ActorId)
	require.Equal(t, req.ActorType, info.ActorTy)
	for _, id := range []string{"", "  ", def.SymbolWildcard, def.SymbolLocalFirst, def.SymbolGroup, def.SymbolAll} {
		_, err := ab.ResolveHash(ctx, core.RouteRequest{ActorID: id, ActorType: "player"})
		require.Error(t, err, "invalid ID %q", id)
	}
	ab.cache.applyBatch([]cacheChange{
		{key: cacheKey{"nodes", "a"}, revision: 3},
		{key: cacheKey{"nodes", "c"}, revision: 3, node: &nodeRecord{}},
	})
	info, err = ab.ResolveHash(ctx, req)
	require.NoError(t, err)
	require.Equal(t, "b", info.Node)
	require.Equal(t, uint16(8004), info.Port)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = ab.ResolveHash(canceled, req)
	require.ErrorIs(t, err, context.Canceled)
	ab.cache.close()
	_, err = ab.ResolveHash(ctx, req)
	require.ErrorIs(t, err, etcd.ErrClosed)
}

func TestHashNodePortUpdates(t *testing.T) {
	ab := &AddressBook{prefix: "/scream/test/"}
	ab.cache.replace(newAddressIndex(), 1)
	req := core.RouteRequest{ActorID: "player-1", ActorType: "player"}
	for i, port := range []int{65535, 65536, 8080, -1, 8081, 0} {
		value, err := json.Marshal(map[string]any{"node": "a", "ip": "127.0.0.1", "port": port})
		require.NoError(t, err)
		change, ok := ab.decodeChange(&mvccpb.KeyValue{
			Key: []byte(ab.prefix + "nodes/a"), Value: value, ModRevision: int64(i + 2),
		}, false)
		require.True(t, ok)
		ab.cache.applyBatch([]cacheChange{change})
		got, err := ab.ResolveHash(t.Context(), req)
		if port <= 0 || port > 65535 {
			require.ErrorIs(t, err, ErrNoRoutableNode)
			continue
		}
		require.NoError(t, err)
		require.Equal(t, port, int(got.Port))
	}
}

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
	target, err := ab.ResolveHash(ctx, core.RouteRequest{ActorID: "player-1", ActorType: "player"})
	require.NoError(t, err)
	require.Equal(t, owner.NodeID, target.Node)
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
