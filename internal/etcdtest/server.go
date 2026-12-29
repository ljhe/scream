// Package etcdtest starts an isolated etcd server for tests and benchmarks
package etcdtest

import (
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"go.etcd.io/etcd/server/v3/embed"
)

func Start(t testing.TB) string {
	t.Helper()
	clientURL := url.URL{Scheme: "http", Host: "127.0.0.1:0"}
	peerURL := clientURL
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
