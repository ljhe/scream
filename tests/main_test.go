package tests

import (
	"fmt"
	"sync"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/ljhe/scream/3rd/log"
	"github.com/ljhe/scream/3rd/redis"
	"github.com/ljhe/scream/core"
	"github.com/ljhe/scream/core/node"
	"github.com/ljhe/scream/internal/etcdtest"
	"github.com/ljhe/scream/tests/mock"
)

var factory *mock.MockActorFactory
var loader core.IActorLoader

// TestMain test hook for some setup.
func TestMain(m *testing.M) {
	logger, err := log.NewDefaultLogger()
	if err != nil {
		panic(err)
	}
	defer logger.Sync()

	factory = mock.BuildActorFactory()
	loader = mock.BuildDefaultActorLoader(factory)

	mr, err := miniredis.Run()
	if err != nil {
		panic(err)
	}
	defer mr.Close()
	redis.BuildClientWithOption(redis.WithAddr(fmt.Sprintf("redis://%s", mr.Addr())))

	m.Run()
}

func newTestNode(t testing.TB, opts ...core.NodeOption) core.INode {
	t.Helper()
	return newClusterNode(t, etcdtest.Start(t), opts...)
}

func newClusterNode(t testing.TB, endpoint string, opts ...core.NodeOption) core.INode {
	t.Helper()
	n, err := node.NewProcess(append(opts, core.NodeWithEtcdEndpoints(endpoint))...)
	if err != nil {
		t.Fatalf("create node: %v", err)
	}
	t.Cleanup(func() { stopNode(n) })
	return n
}

func stopNode(n core.INode) {
	var wg sync.WaitGroup
	n.System().Exit(&wg)
	wg.Wait()
}
