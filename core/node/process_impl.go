package node

import (
	"context"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ljhe/scream/3rd/log"
	"github.com/ljhe/scream/core"
	"github.com/ljhe/scream/core/addressbook"
)

type process struct {
	p   core.NodeParm
	sys core.ISystem
}

var pcs atomic.Pointer[process]

// BuildProcessWithOption retains the original panic-on-startup-error API
func BuildProcessWithOption(opts ...core.NodeOption) core.INode {
	n, err := NewProcess(opts...)
	if err != nil {
		panic(err)
	}
	return n
}

// NewProcess opens an independent address book and reports startup failures
func NewProcess(opts ...core.NodeOption) (core.INode, error) {
	p := core.NodeParm{
		Ip:            "127.0.0.1",
		EtcdEndpoints: []string{addressbook.DefaultEndpoint},
		ClusterID:     addressbook.DefaultClusterID,
	}
	for _, opt := range opts {
		opt(&p)
	}
	sys, err := buildSystemWithOption(p)
	if err != nil {
		return nil, err
	}
	n := &process{sys: sys, p: p}
	pcs.Store(n)
	return n, nil
}

// Get returns the last process created successfully
func Get() core.INode {
	if n := pcs.Load(); n != nil {
		return n
	}
	return nil
}

func (pn *process) ID() string {
	return pn.p.ID
}

func (pn *process) System() core.ISystem {
	return pn.sys
}

func (pn *process) Init(opts ...core.NodeOption) error {
	// register static node
	pn.p.Loader.AssignToNode(pn)
	return nil
}

func (pn *process) WaitClose() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT)
	s := <-ch
	log.InfoF("Received signal %v, initiating graceful shutdown...", s)

	// Create a WaitGroup and a context with timeout
	var wg sync.WaitGroup
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Call the system's shutdown method with the WaitGroup
	pn.sys.Exit(&wg)

	// Create a channel to signal when all actors have finished
	done := make(chan struct{})

	// Wait for all actors to finish their cleanup in a goroutine
	go func() {
		wg.Wait()
		close(done)
	}()

	// Wait for either all actors to finish or the timeout to occur
	select {
	case <-done:
		log.InfoF("All actors have shut down gracefully. Exiting process.")
	case <-ctx.Done():
		log.InfoF("Shutdown timed out after 30 seconds. Force exiting.")
	}

	// Perform any final cleanup if necessary
	// ...

	log.InfoF("Process exited.")
}
