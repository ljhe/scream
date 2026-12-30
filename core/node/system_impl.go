package node

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/ljhe/scream/3rd/log"
	"github.com/ljhe/scream/core"
	"github.com/ljhe/scream/core/addressbook"
	"github.com/ljhe/scream/lib/grpc"
	"github.com/ljhe/scream/lib/pubsub"
	"github.com/ljhe/scream/lib/span"
	"github.com/ljhe/scream/lib/tracer"
	"github.com/ljhe/scream/router"
	"github.com/ljhe/scream/router/msg"
	"github.com/opentracing/opentracing-go"
	realgrpc "google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

type NormalSystem struct {
	addressbook  *addressbook.AddressBook
	actoridmap   map[string]core.IActor
	services     map[string]core.IActor // keep local-first scans independent of virtual actor count
	registering  map[string]bool
	kinds        map[string]core.ActorKind
	resolvers    map[core.ActorKind]core.Resolver
	client       *grpc.Client
	ps           *pubsub.Pubsub
	acceptor     *Acceptor
	loader       core.IActorLoader
	nodeID       string
	closed       bool
	unregisterMu sync.Mutex
	trac         tracer.ITracer

	sync.RWMutex
}

var ErrSelfCall = errors.New("cannot call self node through RPC")

func buildSystemWithOption(p core.NodeParm) (*NormalSystem, error) {
	if p.Loader == nil || p.Factory == nil {
		return nil, errors.New("system: loader and factory are required")
	}
	if p.Ip == "" || p.Port < 0 || p.Port > 65535 {
		return nil, fmt.Errorf("system: invalid service address %q port %d", p.Ip, p.Port)
	}
	kinds := make(map[string]core.ActorKind)
	for _, c := range p.Factory.GetActors() {
		if c.Kind != core.ActorKindService && c.Kind != core.ActorKindVirtual {
			return nil, fmt.Errorf("system: invalid actor kind %d for %q", c.Kind, c.Name)
		}
		kinds[c.Name] = c.Kind
	}
	ab, err := addressbook.Open(context.Background(),
		core.AddressInfo{Node: p.ID, Ip: p.Ip, Port: p.Port},
		addressbook.Config{Endpoints: p.EtcdEndpoints, ClusterID: p.ClusterID, Weight: p.Weight})
	if err != nil {
		return nil, err
	}
	var interceptors []realgrpc.UnaryClientInterceptor
	if p.Tracer != nil && p.Tracer.GetTracing() != nil {
		interceptors = append(interceptors, span.ClientInterceptor(p.Tracer.GetTracing().(opentracing.Tracer)))
	}
	sys := &NormalSystem{
		kinds:       kinds,
		registering: make(map[string]bool),
		resolvers:   make(map[core.ActorKind]core.Resolver),
		services:    make(map[string]core.IActor),
		actoridmap:  make(map[string]core.IActor),
		nodeID:      p.ID, trac: p.Tracer,
		client: grpc.BuildClientWithOption(grpc.ClientAppendUnaryInterceptors(interceptors...)),
		loader: p.Loader, ps: pubsub.BuildWithOption(), addressbook: ab,
	}
	if p.Port != 0 {
		sys.acceptor, err = NewAcceptor(sys, p.Port, p.Tracer)
		if err != nil {
			return nil, errors.Join(err, ab.Clear(context.Background()))
		}
		sys.acceptor.server.Run()
	}
	return sys, nil
}

func (sys *NormalSystem) Loader(ty string) core.IActorBuilder {
	return sys.loader.Builder(ty, sys)
}

func (sys *NormalSystem) AddressBook() core.IAddressBook {
	return sys.addressbook
}

func (sys *NormalSystem) Register(ctx context.Context, builder core.IActorBuilder) (core.IActor, error) {
	id, ty := builder.GetID(), builder.GetType()
	constructor := builder.GetConstructor()
	if constructor == nil {
		return nil, fmt.Errorf("system: actor %q has no constructor", ty)
	}
	service := sys.kinds[ty] == core.ActorKindService
	if !service {
		if !exactID(id) {
			return nil, errors.New("system: virtual actor requires an exact ID")
		}
		if builder.GetGlobalQuantityLimit() > 0 || builder.GetNodeUnique() {
			return nil, errors.New("system: virtual actors do not support service registration limits")
		}
	}
	// Reserve IDs locally even when no etcd transaction is involved.
	sys.Lock()
	if sys.closed {
		sys.Unlock()
		return nil, errors.New("system: node closed")
	}
	if sys.actoridmap[id] != nil || sys.registering[id] {
		sys.Unlock()
		return nil, core.ErrActorRegisterRepeat
	}
	sys.registering[id] = true
	sys.Unlock()
	defer func() {
		sys.Lock()
		delete(sys.registering, id)
		sys.Unlock()
	}()
	if service {
		err := sys.addressbook.RegisterWithLimits(ctx, ty, id, builder.GetWeight(), builder.GetGlobalQuantityLimit(), builder.GetNodeUnique())
		if err != nil {
			return nil, err
		}
	}

	// Roll back the reservation if the user constructor or Init panics
	installed := false
	defer func() {
		if service && !installed {
			if err := sys.addressbook.Unregister(context.Background(), id, 0); err != nil {
				log.WarnF("system: rollback actor %s: %v", id, err)
			}
		}
	}()
	actor := constructor(builder)
	actor.Init(ctx)
	sys.Lock()
	if sys.closed {
		sys.Unlock()
		actor.Exit()
		return nil, errors.New("system: node closed")
	}
	sys.actoridmap[id] = actor
	if service {
		sys.services[id] = actor
	}
	installed = true
	sys.Unlock()
	return actor, nil
}

func (sys *NormalSystem) Unregister(id, ty string) error {
	if sys.kinds[ty] == core.ActorKindVirtual {
		sys.Lock()
		actor := sys.actoridmap[id]
		if actor == nil || actor.Type() != ty {
			sys.Unlock()
			return fmt.Errorf("%w: %s on node %s", addressbook.ErrUnknownActor, id, sys.nodeID)
		}
		delete(sys.actoridmap, id)
		sys.Unlock()
		actor.Exit()
		return nil
	}
	// Serialize removals without blocking local dispatch while waiting for etcd
	sys.unregisterMu.Lock()
	sys.RLock()
	actor, ok := sys.actoridmap[id]
	sys.RUnlock()
	if !ok || actor.Type() != ty {
		sys.unregisterMu.Unlock()
		return fmt.Errorf("%w: %s on node %s", addressbook.ErrUnknownActor, id, sys.nodeID)
	}
	if err := sys.addressbook.Unregister(context.Background(), id, 0); err != nil {
		sys.unregisterMu.Unlock()
		return err
	}
	sys.Lock()
	closed := sys.closed
	delete(sys.actoridmap, id)
	delete(sys.services, id)
	sys.Unlock()
	sys.unregisterMu.Unlock()
	if !closed {
		actor.Exit()
	}
	return nil
}

func (sys *NormalSystem) Actors() []core.IActor {
	sys.RLock()
	defer sys.RUnlock()
	actors := make([]core.IActor, 0, len(sys.actoridmap))
	for _, v := range sys.actoridmap {
		actors = append(actors, v)
	}
	return actors
}

func (sys *NormalSystem) Call(id, ty, event string, mw *msg.Wrapper) error {
	return sys.dispatch(id, ty, event, mw, true)
}

func (sys *NormalSystem) Send(id, ty, event string, mw *msg.Wrapper) error {
	return sys.dispatch(id, ty, event, mw, false)
}

func (sys *NormalSystem) dispatch(id, ty, event string, mw *msg.Wrapper, wait bool) error {
	if id == "" {
		return errors.New("system: empty target ID")
	}
	mw.Req.Header.Event = event
	mw.Req.Header.TargetActorType = ty
	if sys.trac != nil {
		if s, err := sys.trac.GetSpan(span.SystemCall); err == nil {
			mw.Ctx = s.Begin(mw.Ctx)
			defer s.End(mw.Ctx)
			s.SetTag("orgActor", mw.Req.Header.OrgActorType)
			s.SetTag("tarActor", ty)
			s.SetTag("event", event)
			s.SetTag("id", id)
			if wait {
				s.SetTag("method", "call")
			} else {
				s.SetTag("method", "send")
			}
		}
	}

	actor, info, err := sys.resolve(mw.Ctx, id, ty)
	if err != nil {
		return fmt.Errorf("system: resolve %q type %q: %w", id, ty, err)
	}
	if actor != nil {
		mw.Req.Header.TargetActorID = actor.ID()
		if wait {
			return localCall(actor, mw)
		}
		return actor.Received(mw)
	}
	if info.Node == sys.nodeID {
		return ErrSelfCall
	}
	if info.Port == 0 {
		return fmt.Errorf("system: node %q has no gRPC listener", info.Node)
	}

	// Resolve a wildcard only once. The receiver must deliver to this exact local actor
	mw.Req.Header.TargetActorID = info.ActorId
	ctx := mw.Ctx
	if !wait {
		ctx = metadata.AppendToOutgoingContext(ctx, sendMetadata, "1")
	}
	res := &router.RouteRes{}
	addr := net.JoinHostPort(info.Ip, strconv.Itoa(info.Port))
	if err := sys.client.CallWait(ctx, addr, "/router.Acceptor/routing", &router.RouteReq{Msg: mw.Req}, res); err != nil {
		return err
	}
	if wait {
		mw.Res = res.Msg
	}
	return nil
}

func localCall(actorp core.IActor, mw *msg.Wrapper) error {

	root := mw.GetWg().Count() == 0
	if root {
		log.DebugF("system local call root event %v id %v", mw.Req.Header.Event, mw.Req.Header.TargetActorID)
		mw.Done = make(chan struct{})
		ready := make(chan struct{})
		go func() {
			<-ready // Wait for Received to complete

			waitCh := make(chan struct{})
			go func() {
				mw.GetWg().Wait()
				close(waitCh)
			}()

			select {
			case <-waitCh:
				// 正常完成
			case <-time.After(5 * time.Second):
				log.WarnF("system wait timeout for event %v id %v, remaining tasks: %d",
					mw.Req.Header.Event, mw.Req.Header.TargetActorID, mw.GetWg().Count())
				if mw.Err == nil {
					mw.Err = fmt.Errorf("system wait timeout, some tasks did not complete")
				}
			}

			close(mw.Done)
		}()

		if err := actorp.Received(mw); err != nil {
			close(ready) // Ensure the ready channel is closed even in case of an error
			return err
		}
		close(ready) // Notify the goroutine that Received has completed

		select {
		case <-mw.Done:
			return nil
		case <-mw.Ctx.Done():
			timeoutErr := fmt.Errorf("braid actor %v message %v processing timed out",
				mw.Req.Header.TargetActorID, mw.Req.Header.Event)
			if mw.Err != nil {
				timeoutErr = fmt.Errorf("%w: %v", mw.Err, timeoutErr)
			}
			mw.Err = timeoutErr
			return timeoutErr
		}
	} else {
		log.DebugF("system local call received event %v id %v", mw.Req.Header.Event, mw.Req.Header.TargetActorID)
		return actorp.Received(mw)
	}
}

func (sys *NormalSystem) Pub(topic string, event string, body []byte) error {
	return sys.ps.GetTopic(topic).Pub(context.TODO(), event, body)
}

func (sys *NormalSystem) Sub(topic string, channel string, opts ...pubsub.TopicOption) (*pubsub.Channel, error) {
	return sys.ps.GetOrCreateTopic(topic).Sub(context.TODO(), channel)
}

func (sys *NormalSystem) FindActor(ctx context.Context, id string) (core.IActor, error) {
	sys.RLock()
	defer sys.RUnlock()

	if _, ok := sys.actoridmap[id]; ok {
		actorp := sys.actoridmap[id]
		return actorp, nil
	}

	return nil, fmt.Errorf("system find actor %v err", id)
}

func (sys *NormalSystem) Exit(wait *sync.WaitGroup) {
	sys.Lock()
	if sys.closed {
		sys.Unlock()
		return
	}
	sys.closed = true
	actors := sys.actoridmap
	sys.actoridmap = nil
	sys.services = nil
	sys.Unlock()

	if err := sys.addressbook.Clear(context.Background()); err != nil {
		log.WarnF("addressbook: close node %s: %v", sys.nodeID, err)
	}
	if sys.acceptor != nil {
		sys.acceptor.Exit()
	}
	if err := sys.client.Close(); err != nil {
		log.WarnF("system: close gRPC client: %v", err)
	}
	for _, actor := range actors {
		wait.Add(1)
		go func(a core.IActor) {
			defer wait.Done()
			a.Exit()
		}(actor)
	}
}
