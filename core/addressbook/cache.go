package addressbook

import (
	"context"
	"slices"
	"sync"

	"github.com/ljhe/scream/3rd/etcd"
	"github.com/ljhe/scream/core"
)

// The type index is derived from actor records so a deletion only needs the ID
type addressIndex struct {
	nodes    map[string]nodeRecord
	routable []string // node IDs in lexical order independent of Watch arrival order
	actors   map[string]core.AddressInfo
	byType   map[string]map[string]struct{}
}

func newAddressIndex() addressIndex {
	return addressIndex{
		nodes:  make(map[string]nodeRecord),
		actors: make(map[string]core.AddressInfo),
		byType: make(map[string]map[string]struct{}),
	}
}

type cacheKey struct {
	kind string
	id   string
}

// A nil record represents a deletion
type cacheChange struct {
	key      cacheKey
	revision int64
	node     *nodeRecord
	actor    *core.AddressInfo
}

func (idx *addressIndex) apply(change cacheChange) {
	id := change.key.id
	if change.key.kind == "nodes" {
		old, exists := idx.nodes[id]
		wasRoutable := exists && old.Ip != "" && old.Port != 0
		routable := change.node != nil && change.node.Ip != "" && change.node.Port != 0
		if wasRoutable != routable {
			i, _ := slices.BinarySearch(idx.routable, id)
			if routable {
				idx.routable = slices.Insert(idx.routable, i, id)
			} else {
				idx.routable = slices.Delete(idx.routable, i, i+1)
			}
		}
		if change.node == nil {
			delete(idx.nodes, id)
		} else {
			idx.nodes[id] = *change.node
		}
		return
	}

	if old, ok := idx.actors[id]; ok {
		delete(idx.actors, id)
		group := idx.byType[old.ActorTy]
		delete(group, id)
		if len(group) == 0 {
			delete(idx.byType, old.ActorTy)
		}
	}
	if change.actor != nil {
		ty := change.actor.ActorTy
		idx.actors[id] = *change.actor
		if idx.byType[ty] == nil {
			idx.byType[ty] = make(map[string]struct{})
		}
		idx.byType[ty][id] = struct{}{}
	}
}

type addressCache struct {
	mu sync.RWMutex
	addressIndex
	closed bool

	// Only a snapshot or an ordered Watch batch advances the shared revision
	// Local writes may arrive ahead of unrelated events or out of commit order
	revision int64
	pending  map[cacheKey]cacheChange
}

// commit makes a successful registration or removal visible before returning
func (c *addressCache) commit(revision int64, node nodeRecord, id string, record *actorRecord) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || revision <= c.revision {
		return
	}
	actor := cacheChange{key: cacheKey{"actors", id}, revision: revision}
	if record != nil {
		actor.actor = &record.AddressInfo
	}
	for _, change := range [...]cacheChange{
		{key: cacheKey{"nodes", node.Node}, revision: revision, node: &node},
		actor,
	} {
		if c.pending[change.key].revision < revision {
			c.apply(change)
			c.pending[change.key] = change
		}
	}
}

// Publish a whole Watch response under one lock including changes at the same revision
func (c *addressCache) applyBatch(changes []cacheChange) {
	c.mu.Lock()
	defer c.mu.Unlock()
	revision := c.revision
	for _, change := range changes {
		if change.revision <= c.revision {
			continue
		}
		revision = max(revision, change.revision)
		if local, ok := c.pending[change.key]; ok {
			if change.revision >= local.revision {
				delete(c.pending, change.key)
			}
			if change.revision <= local.revision {
				continue
			}
		}
		c.apply(change)
	}
	c.revision = revision
}

func (c *addressCache) replace(idx addressIndex, revision int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// A local transaction may have committed while the snapshot was in flight
	if c.pending == nil {
		c.pending = make(map[cacheKey]cacheChange)
	}
	for key, change := range c.pending {
		if change.revision > revision {
			idx.apply(change)
		} else {
			delete(c.pending, key)
		}
	}
	c.addressIndex = idx
	c.revision = revision
}

// check is called with the read lock held
func (c *addressCache) check(ctx context.Context) error {
	if c.closed {
		return etcd.ErrClosed
	}
	return ctx.Err()
}

func (c *addressCache) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.addressIndex = addressIndex{}
	c.pending = nil
}
