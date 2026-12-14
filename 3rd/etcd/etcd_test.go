package etcd

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/server/v3/embed"
)

func TestServiceDiscoveryRegisterWatchAndDelete(t *testing.T) {
	endpoint := startEmbeddedEtcd(t)
	sd, err := NewServiceDiscovery(endpoint)
	if err != nil {
		t.Fatalf("create service discovery: %v", err)
	}
	t.Cleanup(func() {
		if err := sd.Close(); err != nil {
			t.Errorf("close service discovery: %v", err)
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	key := fmt.Sprintf("services/%d/node", time.Now().UnixNano())
	value := []byte(`{"address":"127.0.0.1:9000"}`)
	events := make(chan watchedEvent, 4)
	watchCtx, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	go func() {
		_ = sd.Watch(watchCtx, key, func(key string, value []byte) {
			events <- watchedEvent{key: key, value: string(value)}
		})
	}()
	// Allow the watch request to reach the embedded server before writing the key.
	time.Sleep(200 * time.Millisecond)

	if err := sd.registerServiceContext(ctx, key, string(value), 1); err != nil {
		t.Fatalf("register service: %v", err)
	}
	assertWatchEvent(t, events, key, string(value))

	response, err := sd.KV.Get(ctx, key)
	if err != nil {
		t.Fatalf("get registered service: %v", err)
	}
	if response.Count != 1 || string(response.Kvs[0].Value) != string(value) {
		t.Fatalf("unexpected service record: count=%d kvs=%v", response.Count, response.Kvs)
	}
	if response.Kvs[0].Lease == 0 {
		t.Fatal("registered key has no lease")
	}
	time.Sleep(2200 * time.Millisecond)
	response, err = sd.KV.Get(ctx, key)
	if err != nil || response.Count != 1 {
		t.Fatalf("registered key did not survive lease renewal: response=%v err=%v", response, err)
	}
	if err := sd.RegisterServiceContext(ctx, key, "duplicate"); !errors.Is(err, ErrAlreadyRegistered) {
		t.Fatalf("duplicate registration error = %v, want ErrAlreadyRegistered", err)
	}

	if err := sd.DelServices(ctx, key); err != nil {
		t.Fatalf("delete service: %v", err)
	}
	assertWatchEvent(t, events, key, "")
	if err := sd.DelServices(ctx, key); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("delete missing service error = %v, want ErrKeyNotFound", err)
	}

	closeKey := key + "/close-check"
	if err := sd.RegisterServiceContext(ctx, closeKey, "close-check"); err != nil {
		t.Fatalf("register key for close test: %v", err)
	}
	if err := sd.Close(); err != nil {
		t.Fatalf("close service discovery: %v", err)
	}
	verifyClient, err := clientv3.New(clientv3.Config{Endpoints: []string{endpoint}, DialTimeout: defaultDialTimeout})
	if err != nil {
		t.Fatalf("create verification client: %v", err)
	}
	defer verifyClient.Close()
	verified, err := verifyClient.Get(ctx, closeKey)
	if err != nil || verified.Count != 0 {
		t.Fatalf("Close did not revoke registered key: response=%v err=%v", verified, err)
	}
}

func TestServiceDiscoveryValidationAndIndependentClients(t *testing.T) {
	if _, err := NewServiceDiscovery("  "); err == nil {
		t.Fatal("expected empty endpoint to fail")
	}
	var nilClient *ServiceDiscovery
	if err := nilClient.RegisterServiceContext(context.Background(), "key", "value"); !errors.Is(err, ErrClientUnavailable) {
		t.Fatalf("register without a client error = %v, want ErrClientUnavailable", err)
	}

	endpoint := startEmbeddedEtcd(t)
	first, err := NewServiceDiscovery(endpoint)
	if err != nil {
		t.Fatalf("create first service discovery client: %v", err)
	}
	second, err := NewServiceDiscovery(endpoint)
	if err != nil {
		_ = first.Close()
		t.Fatalf("create second service discovery client: %v", err)
	}
	t.Cleanup(func() {
		if err := first.Close(); err != nil {
			t.Errorf("close first client: %v", err)
		}
		if err := second.Close(); err != nil {
			t.Errorf("close second client: %v", err)
		}
	})
	if first == second {
		t.Fatal("constructors returned the same client instance")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	key := "services/independent-client"
	if err := first.RegisterServiceContext(ctx, key, "instance-value"); err != nil {
		t.Fatalf("register through first client: %v", err)
	}
	response, err := second.KV.Get(ctx, key)
	if err != nil || response.Count != 1 || string(response.Kvs[0].Value) != "instance-value" {
		t.Fatalf("second client could not read service: response=%v err=%v", response, err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close first client: %v", err)
	}
	if _, err := second.KV.Get(ctx, key); err != nil {
		t.Fatalf("closing first client affected second client: %v", err)
	}
}

func TestDiscoverKeepsServicesInMemory(t *testing.T) {
	endpoint := startEmbeddedEtcd(t)
	provider, err := NewServiceDiscovery(endpoint)
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	consumer, err := NewServiceDiscovery(endpoint)
	if err != nil {
		_ = provider.Close()
		t.Fatalf("create consumer: %v", err)
	}
	t.Cleanup(func() {
		_ = provider.Close()
		_ = consumer.Close()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	prefix := "services/game/"
	key := prefix + "node-1"
	if err := provider.RegisterServiceContext(ctx, key, "127.0.0.1:9000"); err != nil {
		t.Fatalf("register service: %v", err)
	}
	if got, ok := provider.Service(key); !ok || got != "127.0.0.1:9000" {
		t.Fatalf("provider memory = %q, %v", got, ok)
	}

	host := &discoveringHost{ServiceDiscovery: consumer}
	if err := host.Discover(ctx, prefix); err != nil {
		t.Fatalf("discover services: %v", err)
	}
	if got, ok := host.Service(key); !ok || got != "127.0.0.1:9000" {
		t.Fatalf("embedded discovery memory = %q, %v", got, ok)
	}
	if len(host.ServicesByPrefix(prefix)) != 1 {
		t.Fatalf("prefix snapshot = %v", host.ServicesByPrefix(prefix))
	}

	if err := provider.DelServices(ctx, key); err != nil {
		t.Fatalf("delete service: %v", err)
	}
	waitUntilAbsent(t, consumer, key)
}

type discoveringHost struct {
	*ServiceDiscovery
}

func waitUntilAbsent(t *testing.T, sd *ServiceDiscovery, key string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := sd.Service(key); !ok {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("service %q remained in memory", key)
}

func TestWatchReturnsOnCancellation(t *testing.T) {
	sd := &ServiceDiscovery{}
	if err := sd.Watch(context.Background(), "prefix", func(string, []byte) {}); !errors.Is(err, ErrClientUnavailable) {
		t.Fatalf("watch without client error = %v, want ErrClientUnavailable", err)
	}
}

type watchedEvent struct {
	key   string
	value string
}

func assertWatchEvent(t *testing.T, events <-chan watchedEvent, key, value string) {
	t.Helper()
	select {
	case event := <-events:
		if event.key != key || event.value != value {
			t.Fatalf("watch event = {%q, %q}, want {%q, %q}", event.key, event.value, key, value)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for watch event for %q", key)
	}
}

func startEmbeddedEtcd(t *testing.T) string {
	t.Helper()
	clientURL := mustURL(t, "http://127.0.0.1:0")
	peerURL := mustURL(t, "http://127.0.0.1:0")
	cfg := embed.NewConfig()
	cfg.Dir = t.TempDir()
	cfg.LogLevel = "error"
	cfg.LogOutputs = []string{os.DevNull}
	cfg.ListenClientUrls = []url.URL{clientURL}
	cfg.AdvertiseClientUrls = []url.URL{clientURL}
	cfg.ListenPeerUrls = []url.URL{peerURL}
	cfg.AdvertisePeerUrls = []url.URL{peerURL}
	cfg.InitialCluster = fmt.Sprintf("%s=%s", cfg.Name, peerURL.String())

	server, err := embed.StartEtcd(cfg)
	if err != nil {
		t.Fatalf("start embedded etcd: %v", err)
	}
	t.Cleanup(server.Close)
	select {
	case <-server.Server.ReadyNotify():
	case <-server.Server.StopNotify():
		t.Fatal("embedded etcd stopped before becoming ready")
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for embedded etcd")
	}
	if len(server.Clients) == 0 {
		t.Fatal("embedded etcd has no client listener")
	}
	return server.Clients[0].Addr().String()
}

func mustURL(t *testing.T, raw string) url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse URL %q: %v", raw, err)
	}
	return *u
}
