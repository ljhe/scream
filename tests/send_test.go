package tests

import (
	"context"
	"testing"
	"time"

	"github.com/ljhe/scream/core"
	"github.com/ljhe/scream/router/msg"
	"github.com/stretchr/testify/assert"
)

func TestSend(t *testing.T) {
	nod := newTestNode(t,
		core.NodeWithID("test-send-1"),
		core.NodeWithLoader(loader),
		core.NodeWithFactory(factory),
	)

	var err error
	_, err = nod.System().Loader("mockb").WithID("mockb").Register(context.TODO())
	assert.Equal(t, err, nil)

	_ = nod.Init()

	t.Run("normal", func(t *testing.T) {
		m := msg.NewBuilder(context.TODO()).Build()
		timenow := time.Now()
		err := nod.System().Send("mockb", "mockb", "timeout", m)

		assert.Equal(t, true, time.Since(timenow) < time.Second) // 添加时间差检查
		assert.Equal(t, err, nil)
	})
}
