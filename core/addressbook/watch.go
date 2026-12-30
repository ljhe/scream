package addressbook

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"github.com/ljhe/scream/3rd/log"
	"github.com/ljhe/scream/core"
	"go.etcd.io/etcd/api/v3/mvccpb"
	clientv3 "go.etcd.io/etcd/client/v3"
)

// Ignore the duplicate types/ keys used by registration transactions
func (ab *AddressBook) decodeChange(kv *mvccpb.KeyValue, deleted bool) (cacheChange, bool) {
	path, ok := strings.CutPrefix(string(kv.Key), ab.prefix)
	kind, encoded, found := strings.Cut(path, "/")
	if !ok || !found || (kind != "actors" && kind != "nodes") || strings.Contains(encoded, "/") {
		return cacheChange{}, false
	}
	id, err := url.PathUnescape(encoded)
	if err != nil || id == "" {
		return cacheChange{}, false
	}
	change := cacheChange{key: cacheKey{kind, id}, revision: kv.ModRevision}
	if deleted {
		return change, true
	}
	if kind == "nodes" {
		var node nodeRecord
		if json.Unmarshal(kv.Value, &node) == nil && node.Node == id {
			change.node = &node
			return change, true
		}
	} else {
		var actor core.AddressInfo
		if json.Unmarshal(kv.Value, &actor) == nil && actor.ActorId == id && actor.ActorTy != "" && actor.Node != "" {
			change.actor = &actor
			return change, true
		}
	}
	// Evict an invalid route without blocking updates to other services
	log.WarnF("addressbook: ignoring invalid record %q at revision %d", kv.Key, kv.ModRevision)
	return change, true
}

// Read both prefixes at one revision and build the replacement outside the read path
func (ab *AddressBook) loadSnapshot(ctx context.Context) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	resp, err := ab.sd.KV.Txn(ctx).Then(
		clientv3.OpGet(ab.prefix+"nodes/", clientv3.WithPrefix()),
		clientv3.OpGet(ab.prefix+"actors/", clientv3.WithPrefix()),
	).Commit()
	if err != nil {
		return 0, err
	}
	idx := newAddressIndex()
	for _, result := range resp.Responses {
		for _, kv := range result.GetResponseRange().Kvs {
			if change, ok := ab.decodeChange(kv, false); ok {
				idx.apply(change)
			}
		}
	}
	ab.cache.replace(idx, resp.Header.Revision)
	return resp.Header.Revision, nil
}

// The watcher must outlive the caller's startup deadline
func (ab *AddressBook) startWatch(next int64) {
	ctx, stop := context.WithCancel(ab.sd.Cli.Ctx())
	ab.stopWatch = stop
	ab.watchDone = make(chan struct{})
	go ab.watch(ctx, next)
}

// A single prefix watch keeps actor and node changes from the same transaction together
func (ab *AddressBook) watch(ctx context.Context, next int64) {
	defer close(ab.watchDone)
	const minDelay = 100 * time.Millisecond
	delay := minDelay
	for ctx.Err() == nil {
		stream := ab.sd.Cli.Watch(clientv3.WithRequireLeader(ctx), ab.prefix, clientv3.WithPrefix(), clientv3.WithRev(next))
		for resp := range stream {
			if err := resp.Err(); err != nil {
				if ctx.Err() == nil {
					log.WarnF("addressbook: watch %q interrupted: %v", ab.prefix, err)
				}
				break
			}
			changes := make([]cacheChange, 0, len(resp.Events))
			for _, event := range resp.Events {
				if change, ok := ab.decodeChange(event.Kv, event.Type == clientv3.EventTypeDelete); ok {
					changes = append(changes, change)
				}
			}
			ab.cache.applyBatch(changes)
			delay = minDelay
		}

		// The client resumes transient disconnects itself. A closed or compacted
		// stream needs a new snapshot to recover deletions missed in the gap
		for ctx.Err() == nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			delay = min(delay*2, 3*time.Second)
			revision, err := ab.loadSnapshot(ctx)
			if err == nil {
				next = revision + 1
				break
			}
			if ctx.Err() == nil {
				log.WarnF("addressbook: reload %q failed: %v", ab.prefix, err)
			}
		}
	}
}
