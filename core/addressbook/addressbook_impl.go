package addressbook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/ljhe/scream/3rd/etcd"
	"github.com/ljhe/scream/core"
	"github.com/ljhe/scream/def"
	clientv3 "go.etcd.io/etcd/client/v3"
)

const (
	DefaultEndpoint  = "127.0.0.1:2379"
	DefaultClusterID = "default"
	operationTimeout = 5 * time.Second
)

var (
	ErrUnknownActor = errors.New("unknown actor")
	ErrNotOwner     = errors.New("addressbook: actor belongs to another node")
	ErrLeaseLost    = errors.New("addressbook: node lease lost")
	ErrTypeLimit    = errors.New("addressbook: actor type limit reached")
)

type Config struct {
	Endpoints []string
	ClusterID string
	Weight    int
}

type AddressBook struct {
	NodeID string
	Ip     string
	Port   uint16

	sd      *etcd.ServiceDiscovery
	lease   clientv3.LeaseID
	prefix  string
	nodeKey string

	cache     addressCache
	stopWatch context.CancelFunc
	watchDone chan struct{}
}

var _ core.IAddressBook = (*AddressBook)(nil)

type nodeRecord struct {
	core.AddressInfo
	Weight int            `json:"total_weight"`
	Counts map[string]int `json:"type_counts"`
}

type actorRecord struct {
	core.AddressInfo
	Weight int `json:"weight"`
}

// New keeps the original constructor for callers using the default etcd cluster
// Use Open to configure endpoints and handle startup errors
func New(info core.AddressInfo) *AddressBook {
	ab, err := Open(context.Background(), info, Config{Endpoints: []string{DefaultEndpoint}, ClusterID: DefaultClusterID})
	if err != nil {
		panic(err)
	}
	return ab
}

// Open registers the node before any of its actors are created
func Open(ctx context.Context, info core.AddressInfo, cfg Config) (*AddressBook, error) {
	if strings.TrimSpace(info.Node) == "" || strings.TrimSpace(cfg.ClusterID) == "" {
		return nil, errors.New("addressbook: node ID and cluster ID must not be empty")
	}
	sd, err := etcd.NewServiceDiscoveryWithEndpoints(cfg.Endpoints...)
	if err != nil {
		return nil, err
	}
	ab := &AddressBook{
		NodeID: info.Node, Ip: info.Ip, Port: info.Port,
		sd: sd, prefix: "/scream/" + url.PathEscape(cfg.ClusterID) + "/",
	}
	ab.nodeKey = ab.prefix + "nodes/" + url.PathEscape(info.Node)
	value, err := json.Marshal(nodeRecord{AddressInfo: info, Weight: cfg.Weight, Counts: make(map[string]int)})
	if err != nil {
		_ = sd.Close()
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	ab.lease, err = sd.RegisterWithLease(ctx, ab.nodeKey, string(value))
	if err != nil {
		_ = sd.Close()
		return nil, fmt.Errorf("addressbook: register node %q: %w", info.Node, err)
	}
	revision, err := ab.loadSnapshot(ctx)
	if err != nil {
		_ = sd.Close()
		return nil, fmt.Errorf("addressbook: load initial snapshot: %w", err)
	}
	ab.startWatch(revision + 1)
	return ab, nil
}

func (ab *AddressBook) actorKey(id string) string {
	return ab.prefix + "actors/" + url.PathEscape(id)
}

func (ab *AddressBook) typePrefix(ty string) string {
	return ab.prefix + "types/" + url.PathEscape(ty) + "/"
}

func (ab *AddressBook) Register(ctx context.Context, ty, id string, weight int) error {
	return ab.RegisterWithLimits(ctx, ty, id, weight, 0, false)
}

func (ab *AddressBook) RegisterWithLimits(ctx context.Context, ty, id string, weight, limit int, unique bool) error {
	if strings.TrimSpace(ty) == "" || !def.IsExactActorID(id) {
		return errors.New("addressbook: registration requires an exact actor ID and a nonempty type")
	}
	record := actorRecord{
		AddressInfo: core.AddressInfo{Node: ab.NodeID, Ip: ab.Ip, Port: ab.Port, ActorId: id, ActorTy: ty},
		Weight:      weight,
	}
	return ab.update(ctx, id, &record, limit, unique)
}

// Unregister uses the stored weight even if the actor factory has changed
func (ab *AddressBook) Unregister(ctx context.Context, id string, _ int) error {
	if strings.TrimSpace(id) == "" {
		return errors.New("addressbook: actor ID must not be empty")
	}
	return ab.update(ctx, id, nil, 0, false)
}

// update commits both indexes and node load at one revision. A nil record removes the actor
func (ab *AddressBook) update(ctx context.Context, id string, record *actorRecord, limit int, unique bool) error {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	key := ab.actorKey(id)
	read := []clientv3.Op{clientv3.OpGet(ab.nodeKey), clientv3.OpGet(key)}
	if limit > 0 {
		read = append(read, clientv3.OpGet(ab.typePrefix(record.ActorTy), clientv3.WithPrefix(), clientv3.WithCountOnly()))
	}
	for {
		snapshot, err := ab.sd.KV.Txn(ctx).Then(read...).Commit()
		if err != nil {
			return fmt.Errorf("addressbook: read registration %q: %w", id, err)
		}
		nodes := snapshot.Responses[0].GetResponseRange().Kvs
		if len(nodes) == 0 || nodes[0].Lease != int64(ab.lease) {
			return ErrLeaseLost
		}
		var node nodeRecord
		if err := json.Unmarshal(nodes[0].Value, &node); err != nil || node.Counts == nil {
			return fmt.Errorf("addressbook: invalid node record %q", ab.nodeKey)
		}
		guards := []clientv3.Cmp{clientv3.Compare(clientv3.ModRevision(ab.nodeKey), "=", nodes[0].ModRevision)}
		actors := snapshot.Responses[1].GetResponseRange().Kvs
		var writes []clientv3.Op
		if record != nil {
			if len(actors) != 0 {
				return fmt.Errorf("%w: %s", core.ErrActorRegisterRepeat, id)
			}
			ty := record.ActorTy
			if unique && node.Counts[ty] != 0 {
				return fmt.Errorf("%w: %s on node %s", ErrTypeLimit, ty, ab.NodeID)
			}
			if limit > 0 {
				if snapshot.Responses[2].GetResponseRange().Count >= int64(limit) {
					return fmt.Errorf("%w: %s in cluster", ErrTypeLimit, ty)
				}
				// A concurrent insert can invalidate the count. A delete can only free a slot
				guards = append(guards, clientv3.Compare(clientv3.ModRevision(ab.typePrefix(ty)), "<", snapshot.Header.Revision+1).WithPrefix())
			}
			guards = append(guards, clientv3.Compare(clientv3.Version(key), "=", 0))
			value, err := json.Marshal(record)
			if err != nil {
				return err
			}
			writes = append(writes,
				clientv3.OpPut(key, string(value), clientv3.WithLease(ab.lease)),
				clientv3.OpPut(ab.typePrefix(ty)+url.PathEscape(id), string(value), clientv3.WithLease(ab.lease)))
			node.Weight += record.Weight
			node.Counts[ty]++
		} else {
			if len(actors) == 0 {
				return ErrUnknownActor
			}
			if actors[0].Lease != int64(ab.lease) {
				return ErrNotOwner
			}
			var old actorRecord
			if err := json.Unmarshal(actors[0].Value, &old); err != nil {
				return fmt.Errorf("addressbook: decode actor %q: %w", id, err)
			}
			guards = append(guards, clientv3.Compare(clientv3.ModRevision(key), "=", actors[0].ModRevision))
			writes = append(writes, clientv3.OpDelete(key), clientv3.OpDelete(ab.typePrefix(old.ActorTy)+url.PathEscape(id)))
			node.Weight -= old.Weight
			node.Counts[old.ActorTy]--
			if node.Counts[old.ActorTy] == 0 {
				delete(node.Counts, old.ActorTy)
			}
		}
		value, err := json.Marshal(node)
		if err != nil {
			return err
		}
		writes = append(writes, clientv3.OpPut(ab.nodeKey, string(value), clientv3.WithLease(ab.lease)))
		result, err := ab.sd.KV.Txn(ctx).If(guards...).Then(writes...).Commit()
		if err != nil {
			return fmt.Errorf("addressbook: update actor %q: %w", id, err)
		}
		if result.Succeeded {
			ab.cache.commit(result.Header.Revision, node, id, record)
			return nil
		}
		// A concurrent change won the transaction. Read its result before retrying
	}
}

// Clear retires this node and its indexes without touching other sessions
func (ab *AddressBook) Clear(ctx context.Context) error {
	ab.stopWatch()
	<-ab.watchDone
	ab.cache.close()
	return ab.sd.CloseContext(ctx)
}
