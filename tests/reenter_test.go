package tests

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ljhe/scream/core"
	"github.com/ljhe/scream/router/msg"
	"github.com/ljhe/scream/tests/mock"
	"github.com/stretchr/testify/assert"
)

func TestReenter(t *testing.T) {

	nod := newTestNode(t,
		core.NodeWithID("test-reenter-1"),
		core.NodeWithLoader(loader),
		core.NodeWithFactory(factory),
	)

	// build
	var err error
	_, err = nod.System().Loader("mocka").WithID("mocka").Register(context.TODO())
	assert.Equal(t, err, nil)
	_, err = nod.System().Loader("mockb").WithID("mockb").Register(context.TODO())
	assert.Equal(t, err, nil)

	nod.Init()

	t.Run("Normal Case", func(t *testing.T) {
		atomic.StoreInt32(&mock.RecenterCalcValue, 0)
		err := nod.System().Call("mocka", "mocka", "reenter",
			msg.NewBuilder(context.TODO()).Build())
		assert.Nil(t, err)
		assert.Eventually(t, func() bool {
			return atomic.LoadInt32(&mock.RecenterCalcValue) == 8
		}, 3*time.Second, 10*time.Millisecond)
	})

	t.Run("Timeout Case", func(t *testing.T) {

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		m := msg.NewBuilder(ctx).Build()

		nod.System().Call("mocka", "mocka", "timeout", m)
		time.Sleep(time.Second * 4)
		assert.NotNil(t, m.Err) // 应该返回actor不存在错误
	})

	t.Run("Timeout chain", func(t *testing.T) {
		atomic.StoreInt32(&mock.RecenterCalcValue, 0)

		err := nod.System().Call("mocka", "mocka", "chain", msg.NewBuilder(context.TODO()).Build())
		assert.NoError(t, err)
		// mockb can still be finishing the preceding timeout request
		assert.Eventually(t, func() bool {
			return atomic.LoadInt32(&mock.RecenterCalcValue) == 18
		}, 3*time.Second, 10*time.Millisecond)
	})
}
