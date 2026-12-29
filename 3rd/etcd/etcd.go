package etcd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/ljhe/scream/3rd/log"
	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
	"go.etcd.io/etcd/client/v3"
)

const (
	defaultDialTimeout      = 3 * time.Second
	defaultOperationTimeout = 5 * time.Second
	defaultLeaseTTL         = 10
)

var (
	ErrClientUnavailable = errors.New("etcd: service discovery client is unavailable")
	ErrClosed            = errors.New("etcd: service discovery is closed")
	ErrAlreadyRegistered = errors.New("etcd: service key already exists")
	ErrKeyNotFound       = errors.New("etcd: service key not found")
)

// ServiceDiscovery owns an etcd client and the leases and watches created through it.
type ServiceDiscovery struct {
	Cli *clientv3.Client
	KV  clientv3.KV

	ctx       context.Context
	cancel    context.CancelFunc
	mu        sync.Mutex
	leases    map[clientv3.LeaseID]leaseInfo
	closeOnce sync.Once
	closeErr  error
}

type leaseInfo struct {
	key    string
	cancel context.CancelFunc
}

// NewServiceDiscovery creates an independent etcd client.
func NewServiceDiscovery(addr string) (*ServiceDiscovery, error) {
	return NewServiceDiscoveryWithEndpoints(addr)
}

// NewServiceDiscoveryWithEndpoints connects to members of the same etcd cluster
func NewServiceDiscoveryWithEndpoints(addrs ...string) (*ServiceDiscovery, error) {
	if len(addrs) == 0 {
		return nil, fmt.Errorf("etcd: missing endpoints")
	}
	endpoints := make([]string, len(addrs))
	for i, addr := range addrs {
		endpoints[i] = strings.TrimSpace(addr)
		if endpoints[i] == "" {
			return nil, fmt.Errorf("etcd: endpoint must not be empty")
		}
	}
	cli, err := clientv3.New(clientv3.Config{
		Endpoints:   endpoints,
		DialTimeout: defaultDialTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("etcd: create client: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	sd := &ServiceDiscovery{
		Cli:    cli,
		KV:     clientv3.NewKV(cli),
		ctx:    ctx,
		cancel: cancel,
		leases: make(map[clientv3.LeaseID]leaseInfo),
	}
	return sd, nil
}

// Close stops keepalives and watches, revokes registered leases, and closes the client.
func (sd *ServiceDiscovery) Close() error {
	return sd.CloseContext(context.Background())
}

// CloseContext bounds lease revocation with ctx and always closes the client
func (sd *ServiceDiscovery) CloseContext(ctx context.Context) error {
	if sd == nil {
		return nil
	}
	sd.closeOnce.Do(func() {
		sd.mu.Lock()
		leases := make([]clientv3.LeaseID, 0, len(sd.leases))
		for id := range sd.leases {
			leases = append(leases, id)
			delete(sd.leases, id)
		}
		if sd.cancel != nil {
			sd.cancel()
		}
		sd.mu.Unlock()

		if sd.Cli != nil {
			ctx, cancel := context.WithTimeout(ctx, defaultOperationTimeout)
			for _, id := range leases {
				_, err := sd.Cli.Revoke(ctx, id)
				if err != nil && !errors.Is(err, rpctypes.ErrLeaseNotFound) {
					sd.closeErr = errors.Join(sd.closeErr, fmt.Errorf("etcd: revoke lease %d: %w", id, err))
				}
			}
			cancel()
			if err := sd.Cli.Close(); err != nil {
				sd.closeErr = errors.Join(sd.closeErr, err)
			}
		}
	})
	return sd.closeErr
}

// RegisterService registers a key with a lease and keeps the lease alive until Close.
func (sd *ServiceDiscovery) RegisterService(key, val string) error {
	ctx, cancel := context.WithTimeout(context.Background(), defaultOperationTimeout)
	defer cancel()
	return sd.RegisterServiceContext(ctx, key, val)
}

// RegisterServiceContext registers a key using ctx for the etcd operations.
func (sd *ServiceDiscovery) RegisterServiceContext(ctx context.Context, key, val string) error {
	_, err := sd.RegisterWithLease(ctx, key, val)
	return err
}

// RegisterWithLease registers a service and returns its managed lease for related keys
// Closing the discovery client revokes the lease including all attached keys
func (sd *ServiceDiscovery) RegisterWithLease(ctx context.Context, key, val string) (clientv3.LeaseID, error) {
	return sd.registerWithLease(ctx, key, val, defaultLeaseTTL)
}

func (sd *ServiceDiscovery) registerWithLease(ctx context.Context, key, val string, ttl int64) (clientv3.LeaseID, error) {
	if err := sd.validate(ctx, key); err != nil {
		return 0, err
	}
	if ttl <= 0 {
		return 0, fmt.Errorf("etcd: lease ttl must be greater than zero")
	}
	lease, err := sd.Cli.Grant(ctx, ttl)
	if err != nil {
		return 0, fmt.Errorf("etcd: grant lease for %q: %w", key, err)
	}

	put, err := sd.Cli.Txn(ctx).
		If(clientv3.Compare(clientv3.Version(key), "=", 0)).
		Then(clientv3.OpPut(key, val, clientv3.WithLease(lease.ID))).
		Commit()
	if err != nil {
		sd.revokeLease(lease.ID)
		return 0, fmt.Errorf("etcd: register key %q: %w", key, err)
	}
	if !put.Succeeded {
		sd.revokeLease(lease.ID)
		return 0, fmt.Errorf("%w: %s", ErrAlreadyRegistered, key)
	}

	keepAliveCtx, keepAliveCancel := context.WithCancel(sd.ctx)
	ch, err := sd.Cli.KeepAlive(keepAliveCtx, lease.ID)
	if err != nil {
		keepAliveCancel()
		sd.revokeLease(lease.ID)
		return 0, fmt.Errorf("etcd: keep lease %d alive: %w", lease.ID, err)
	}
	sd.mu.Lock()
	select {
	case <-sd.ctx.Done():
		sd.mu.Unlock()
		keepAliveCancel()
		sd.revokeLease(lease.ID)
		return 0, ErrClosed
	default:
		sd.leases[lease.ID] = leaseInfo{key: key, cancel: keepAliveCancel}
	}
	sd.mu.Unlock()

	go sd.monitorKeepAlive(lease.ID, keepAliveCtx, ch)
	log.InfoF("etcd register ok. key=%s leaseid=%d", key, lease.ID)
	return lease.ID, nil
}

func (sd *ServiceDiscovery) monitorKeepAlive(id clientv3.LeaseID, ctx context.Context, ch <-chan *clientv3.LeaseKeepAliveResponse) {
	defer func() {
		sd.mu.Lock()
		delete(sd.leases, id)
		sd.mu.Unlock()
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case resp, ok := <-ch:
			if !ok || resp == nil {
				log.WarnF("etcd keepalive closed. leaseid=%d", id)
				return
			}
		}
	}
}

func (sd *ServiceDiscovery) revokeLease(id clientv3.LeaseID) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultOperationTimeout)
	defer cancel()
	if _, err := sd.Cli.Revoke(ctx, id); err != nil {
		log.WarnF("etcd revoke lease failed. leaseid=%d err=%v", id, err)
	}
}

func (sd *ServiceDiscovery) validate(ctx context.Context, key string) error {
	if sd == nil || sd.Cli == nil || sd.KV == nil {
		return ErrClientUnavailable
	}
	if ctx == nil {
		return fmt.Errorf("etcd: context must not be nil")
	}
	if strings.TrimSpace(key) == "" {
		return fmt.Errorf("etcd: key must not be empty")
	}
	select {
	case <-sd.ctx.Done():
		return ErrClosed
	default:
		return nil
	}
}

// Watch streams put and delete events until ctx is canceled or etcd returns an error.
func (sd *ServiceDiscovery) Watch(ctx context.Context, key string, callback func(string, []byte)) error {
	if err := sd.validate(ctx, key); err != nil {
		return err
	}
	if callback == nil {
		return fmt.Errorf("etcd: watch callback must not be nil")
	}
	watchCh := sd.Cli.Watch(ctx, key, clientv3.WithPrefix())
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case response, ok := <-watchCh:
			if !ok {
				if err := ctx.Err(); err != nil {
					return err
				}
				return nil
			}
			if err := response.Err(); err != nil {
				return fmt.Errorf("etcd: watch %q: %w", key, err)
			}
			for _, event := range response.Events {
				if event.Kv == nil {
					continue
				}
				callback(string(event.Kv.Key), event.Kv.Value)
			}
		}
	}
}

func (sd *ServiceDiscovery) DelServices(ctx context.Context, key string) error {
	if err := sd.validate(ctx, key); err != nil {
		return err
	}
	resp, err := sd.Cli.Delete(ctx, key)
	if err != nil {
		return fmt.Errorf("etcd: delete key %q: %w", key, err)
	}
	if resp == nil || resp.Deleted == 0 {
		return fmt.Errorf("%w: %s", ErrKeyNotFound, key)
	}
	sd.cancelKeyLeases(key)
	return nil
}

func (sd *ServiceDiscovery) cancelKeyLeases(key string) {
	sd.mu.Lock()
	var ids []clientv3.LeaseID
	for id, lease := range sd.leases {
		if lease.key == key {
			lease.cancel()
			delete(sd.leases, id)
			ids = append(ids, id)
		}
	}
	sd.mu.Unlock()
	for _, id := range ids {
		sd.revokeLease(id)
	}
}
