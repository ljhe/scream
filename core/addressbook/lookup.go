package addressbook

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"

	"github.com/ljhe/scream/core"
	"go.etcd.io/etcd/api/v3/mvccpb"
	clientv3 "go.etcd.io/etcd/client/v3"
)

func (ab *AddressBook) GetByID(ctx context.Context, id string) (core.AddressInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	resp, err := ab.sd.KV.Get(ctx, ab.actorKey(id))
	if err != nil {
		return core.AddressInfo{}, fmt.Errorf("addressbook: get actor %q: %w", id, err)
	}
	if len(resp.Kvs) == 0 {
		return core.AddressInfo{}, ErrUnknownActor
	}
	var info core.AddressInfo
	err = json.Unmarshal(resp.Kvs[0].Value, &info)
	return info, err
}

func decodeActors(kvs []*mvccpb.KeyValue) ([]core.AddressInfo, error) {
	actors := make([]core.AddressInfo, len(kvs))
	for i, kv := range kvs {
		if err := json.Unmarshal(kv.Value, &actors[i]); err != nil {
			return nil, fmt.Errorf("addressbook: decode %q: %w", kv.Key, err)
		}
	}
	return actors, nil
}

func (ab *AddressBook) GetByType(ctx context.Context, ty string) ([]core.AddressInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	resp, err := ab.sd.KV.Get(ctx, ab.typePrefix(ty), clientv3.WithPrefix())
	if err != nil {
		return nil, err
	}
	return decodeActors(resp.Kvs)
}

func (ab *AddressBook) GetActorTypeCount(ctx context.Context, ty string) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	resp, err := ab.sd.KV.Get(ctx, ab.typePrefix(ty), clientv3.WithPrefix(), clientv3.WithCountOnly())
	if err != nil {
		return 0, err
	}
	return resp.Count, nil
}

func decodeNodes(kvs []*mvccpb.KeyValue) (map[string]nodeRecord, error) {
	nodes := make(map[string]nodeRecord, len(kvs))
	for _, kv := range kvs {
		var n nodeRecord
		if err := json.Unmarshal(kv.Value, &n); err != nil {
			return nil, fmt.Errorf("addressbook: decode %q: %w", kv.Key, err)
		}
		nodes[n.Node] = n
	}
	return nodes, nil
}

// GetWildcardActor reads the type index and node weights at the same revision
func (ab *AddressBook) GetWildcardActor(ctx context.Context, nodeID, ty string) (core.AddressInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	resp, err := ab.sd.KV.Txn(ctx).Then(
		clientv3.OpGet(ab.typePrefix(ty), clientv3.WithPrefix()),
		clientv3.OpGet(ab.prefix+"nodes/", clientv3.WithPrefix()),
	).Commit()
	if err != nil {
		return core.AddressInfo{}, err
	}
	actors, err := decodeActors(resp.Responses[0].GetResponseRange().Kvs)
	if err != nil {
		return core.AddressInfo{}, err
	}
	nodes, err := decodeNodes(resp.Responses[1].GetResponseRange().Kvs)
	if err != nil {
		return core.AddressInfo{}, err
	}
	// Shuffle to distribute requests among equally eligible actors
	rand.Shuffle(len(actors), func(i, j int) { actors[i], actors[j] = actors[j], actors[i] })
	var best core.AddressInfo
	for _, actor := range actors {
		node, ok := nodes[actor.Node]
		if !ok {
			continue
		}
		if actor.Node == nodeID {
			return actor, nil
		}
		if best.ActorId == "" || node.Weight < nodes[best.Node].Weight {
			best = actor
		}
	}
	if best.ActorId == "" {
		return core.AddressInfo{}, fmt.Errorf("%w: type %q", ErrUnknownActor, ty)
	}
	return best, nil
}

// GetLowWeightNodeForActor prefers lighter nodes then fewer actors of this type
func (ab *AddressBook) GetLowWeightNodeForActor(ctx context.Context, ty string) (core.AddressInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	resp, err := ab.sd.KV.Get(ctx, ab.prefix+"nodes/", clientv3.WithPrefix())
	if err != nil {
		return core.AddressInfo{}, err
	}
	nodes, err := decodeNodes(resp.Kvs)
	if err != nil {
		return core.AddressInfo{}, err
	}
	return pickNode(nodes, ty)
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
