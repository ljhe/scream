package addressbook

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/cespare/xxhash/v2"
	"github.com/ljhe/scream/core"
	"github.com/ljhe/scream/def"
)

var ErrNoRoutableNode = errors.New("addressbook: no node with a gRPC address")

// ResolveHash maps an exact Virtual Actor ID to a node in the current snapshot
func (ab *AddressBook) ResolveHash(ctx context.Context, req core.RouteRequest) (core.AddressInfo, error) {
	if !def.IsExactActorID(req.ActorID) {
		return core.AddressInfo{}, errors.New("addressbook: hash routing requires an exact actor ID")
	}
	hash := xxhash.Sum64String(req.ActorID)
	c := &ab.cache
	c.mu.RLock()
	defer c.mu.RUnlock()
	if err := c.check(ctx); err != nil {
		return core.AddressInfo{}, err
	}
	if len(c.routable) == 0 {
		return core.AddressInfo{}, ErrNoRoutableNode
	}
	id := c.routable[hash%uint64(len(c.routable))]
	info := c.nodes[id].AddressInfo
	info.ActorId, info.ActorTy = req.ActorID, req.ActorType
	return info, nil
}

func (ab *AddressBook) GetByID(ctx context.Context, id string) (core.AddressInfo, error) {
	c := &ab.cache
	c.mu.RLock()
	defer c.mu.RUnlock()
	if err := c.check(ctx); err != nil {
		return core.AddressInfo{}, err
	}
	info, ok := c.actors[id]
	if !ok {
		return core.AddressInfo{}, ErrUnknownActor
	}
	return info, nil
}

func (ab *AddressBook) GetByType(ctx context.Context, ty string) ([]core.AddressInfo, error) {
	c := &ab.cache
	c.mu.RLock()
	if err := c.check(ctx); err != nil {
		c.mu.RUnlock()
		return nil, err
	}
	actors := make([]core.AddressInfo, 0, len(c.byType[ty]))
	for id := range c.byType[ty] {
		actors = append(actors, c.actors[id])
	}
	c.mu.RUnlock()
	slices.SortFunc(actors, func(a, b core.AddressInfo) int {
		return strings.Compare(a.ActorId, b.ActorId)
	})
	return actors, nil
}

func (ab *AddressBook) GetActorTypeCount(ctx context.Context, ty string) (int64, error) {
	c := &ab.cache
	c.mu.RLock()
	defer c.mu.RUnlock()
	if err := c.check(ctx); err != nil {
		return 0, err
	}
	return int64(len(c.byType[ty])), nil
}

// GetWildcardActor prefers local actors then actors on the lightest nodes
func (ab *AddressBook) GetWildcardActor(ctx context.Context, nodeID, ty string) (core.AddressInfo, error) {
	c := &ab.cache
	c.mu.RLock()
	defer c.mu.RUnlock()
	if err := c.check(ctx); err != nil {
		return core.AddressInfo{}, err
	}
	var best core.AddressInfo
	var weight, ties int
	for id := range c.byType[ty] {
		actor := c.actors[id]
		node, ok := c.nodes[actor.Node]
		if !ok {
			continue
		}
		local, bestLocal := actor.Node == nodeID, best.Node == nodeID
		switch {
		case ties == 0 || (local && !bestLocal) || (local == bestLocal && node.Weight < weight):
			best, weight, ties = actor, node.Weight, 1
		case local == bestLocal && node.Weight == weight:
			// Sample tied candidates uniformly without copying and shuffling the group
			ties++
			if rand.IntN(ties) == 0 {
				best = actor
			}
		}
	}
	if ties == 0 {
		return core.AddressInfo{}, fmt.Errorf("%w: type %q", ErrUnknownActor, ty)
	}
	return best, nil
}

// GetLowWeightNodeForActor prefers lighter nodes then fewer actors of this type
func (ab *AddressBook) GetLowWeightNodeForActor(ctx context.Context, ty string) (core.AddressInfo, error) {
	c := &ab.cache
	c.mu.RLock()
	defer c.mu.RUnlock()
	if err := c.check(ctx); err != nil {
		return core.AddressInfo{}, err
	}
	return pickNode(c.nodes, ty)
}

func pickNode(nodes map[string]nodeRecord, ty string) (core.AddressInfo, error) {
	var best nodeRecord
	for _, n := range nodes {
		if best.Node == "" || n.Weight < best.Weight || (n.Weight == best.Weight && n.Counts[ty] < best.Counts[ty]) {
			best = n
		}
	}
	if best.Node == "" {
		return core.AddressInfo{}, fmt.Errorf("addressbook: no available nodes")
	}
	return best.AddressInfo, nil
}
