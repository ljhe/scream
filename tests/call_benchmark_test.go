package tests

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ljhe/scream/core"
	"github.com/ljhe/scream/def"
	"github.com/ljhe/scream/internal/etcdtest"
	"github.com/ljhe/scream/router/msg"
	"github.com/ljhe/scream/tests/mock"
)

// go test -benchmem -run=^$ -bench ^BenchmarkCall$ github.com/ljhe/scream/tests -v -benchtime=10s
func BenchmarkCall(b *testing.B) {
	endpoint := etcdtest.Start(b)
	nod1 := newClusterNode(b, endpoint,
		core.NodeWithID("bench-call-1"),
		core.NodeWithPort(freePort(b)),
		core.NodeWithLoader(loader),
		core.NodeWithFactory(factory),
	)

	nod2 := newClusterNode(b, endpoint,
		core.NodeWithID("bench-call-2"),
		core.NodeWithPort(freePort(b)),
		core.NodeWithLoader(loader),
		core.NodeWithFactory(factory),
	)

	// build
	nod1.System().Loader("mocka").WithID("mocka").Register(context.TODO())
	nod2.System().Loader("mockb").WithID("mockb").Register(context.TODO())

	nod1.Init()
	nod2.Init()

	time.Sleep(time.Second)
	b.ResetTimer()

	atomic.StoreInt64(&mock.BechmarkCallReceivedMessageCount, 0)

	for i := 0; i < b.N; i++ {
		nod1.System().Call(def.SymbolLocalFirst,
			"mocka",
			"call_benchmark",
			msg.NewBuilder(context.TODO()).WithReqBody([]byte{}).Build())
	}

	time.Sleep(time.Second)
	b.Logf("Total messages received: %d", atomic.LoadInt64(&mock.BechmarkCallReceivedMessageCount))
}
