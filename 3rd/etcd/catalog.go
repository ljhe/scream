package etcd

import (
	"context"
	"fmt"
	"strings"

	"github.com/ljhe/scream/3rd/log"
	"go.etcd.io/etcd/client/v3"
)

// Discover loads every key under prefix into memory and keeps that view updated until Close.
// Calling Discover again for the same prefix refreshes the snapshot and reuses the existing watch.
func (sd *ServiceDiscovery) Discover(ctx context.Context, prefix string) error {
	if err := sd.validate(ctx, prefix); err != nil {
		return err
	}
	resp, err := sd.KV.Get(ctx, prefix, clientv3.WithPrefix())
	if err != nil {
		return fmt.Errorf("etcd: list %q: %w", prefix, err)
	}

	var revision int64
	if resp.Header != nil {
		revision = resp.Header.Revision + 1
	}

	sd.mu.Lock()
	if sd.services == nil {
		sd.services = make(map[string]string)
	}
	for _, kv := range resp.Kvs {
		if kv == nil {
			continue
		}
		sd.services[string(kv.Key)] = string(kv.Value)
	}
	if _, watching := sd.watches[prefix]; watching {
		sd.mu.Unlock()
		return nil
	}
	watchCtx, cancel := context.WithCancel(sd.ctx)
	if sd.watches == nil {
		sd.watches = make(map[string]context.CancelFunc)
	}
	sd.watches[prefix] = cancel
	sd.mu.Unlock()

	go sd.watchPrefix(watchCtx, prefix, revision)
	return nil
}

// Service returns the latest in-memory value for an exact key.
func (sd *ServiceDiscovery) Service(key string) (string, bool) {
	if sd == nil {
		return "", false
	}
	sd.mu.Lock()
	defer sd.mu.Unlock()
	value, ok := sd.services[key]
	return value, ok
}

// Services returns a copy of the in-memory service table.
func (sd *ServiceDiscovery) Services() map[string]string {
	if sd == nil {
		return map[string]string{}
	}
	sd.mu.Lock()
	defer sd.mu.Unlock()
	copied := make(map[string]string, len(sd.services))
	for key, value := range sd.services {
		copied[key] = value
	}
	return copied
}

// ServicesByPrefix returns a copy of the in-memory entries whose keys start with prefix.
func (sd *ServiceDiscovery) ServicesByPrefix(prefix string) map[string]string {
	matched := sd.Services()
	for key := range matched {
		if !strings.HasPrefix(key, prefix) {
			delete(matched, key)
		}
	}
	return matched
}

func (sd *ServiceDiscovery) watchPrefix(ctx context.Context, prefix string, revision int64) {
	defer sd.clearWatch(prefix)

	opts := []clientv3.OpOption{clientv3.WithPrefix()}
	if revision > 0 {
		opts = append(opts, clientv3.WithRev(revision))
	}
	watchCh := sd.Cli.Watch(ctx, prefix, opts...)
	for {
		select {
		case <-ctx.Done():
			return
		case response, ok := <-watchCh:
			if !ok {
				return
			}
			if err := response.Err(); err != nil {
				log.WarnF("etcd watch %q failed: %v", prefix, err)
				return
			}
			sd.applyWatchEvents(response.Events)
		}
	}
}

func (sd *ServiceDiscovery) applyWatchEvents(events []*clientv3.Event) {
	if len(events) == 0 {
		return
	}
	sd.mu.Lock()
	defer sd.mu.Unlock()
	if sd.services == nil {
		sd.services = make(map[string]string)
	}
	for _, event := range events {
		if event == nil || event.Kv == nil {
			continue
		}
		key := string(event.Kv.Key)
		if event.Type == clientv3.EventTypeDelete {
			delete(sd.services, key)
			continue
		}
		sd.services[key] = string(event.Kv.Value)
	}
}

func (sd *ServiceDiscovery) clearWatch(prefix string) {
	sd.mu.Lock()
	delete(sd.watches, prefix)
	sd.mu.Unlock()
}
