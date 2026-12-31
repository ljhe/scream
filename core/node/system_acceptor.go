package node

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strconv"

	"github.com/ljhe/scream/core"
	"github.com/ljhe/scream/core/addressbook"
	"github.com/ljhe/scream/lib/grpc"
	"github.com/ljhe/scream/lib/span"
	"github.com/ljhe/scream/lib/tracer"
	"github.com/ljhe/scream/router"
	"github.com/ljhe/scream/router/msg"
	"github.com/opentracing/opentracing-go"

	realgrpc "google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	grpc_recovery "github.com/grpc-ecosystem/go-grpc-middleware/recovery"
)

type Acceptor struct {
	server *grpc.Server
}

type listen struct {
	router.AcceptorServer
	sys core.ISystem
}

// Stack returns a formatted stack trace of the goroutine that calls it.
// It calls runtime.Stack with a large enough buffer to capture the entire trace.
// If all is true, Stack formats stack traces of all other goroutines
// into buf after the trace for the current goroutine.
func stack(all bool) []byte {
	buf := make([]byte, 1024)
	for {
		n := runtime.Stack(buf, all)
		if n < len(buf) {
			return buf[:n]
		}
		buf = make([]byte, 2*len(buf))
	}
}

func recoverHandler(r interface{}) error {
	err, ok := r.(error)
	if !ok {
		err = fmt.Errorf("%v", r)
	}
	buf := stack(false)
	fmt.Println(fmt.Errorf("PANIC: %v\n%s", err, buf).Error())
	return fmt.Errorf("[GRPC-SERVER RECOVER] err: %v stack: %s", err, buf)
}

func NewAcceptor(sys core.ISystem, port uint16, trac tracer.ITracer) (*Acceptor, error) {

	var unaryInterceptors []realgrpc.UnaryServerInterceptor

	unaryInterceptors = append(unaryInterceptors,
		grpc_recovery.UnaryServerInterceptor(grpc_recovery.WithRecoveryHandler(recoverHandler)))

	if trac != nil && trac.GetTracing() != nil {
		unaryInterceptors = append(unaryInterceptors,
			span.ServerInterceptor(trac.GetTracing().(opentracing.Tracer)))
	}

	a := &Acceptor{
		server: grpc.BuildServerWithOption(
			grpc.WithServerListen(":"+strconv.Itoa(int(port))),
			grpc.WithServerGracefulStop(),
			grpc.ServerRegisterHandler(func(s *realgrpc.Server) {
				router.RegisterAcceptorServer(s, &listen{sys: sys})
			}),
			grpc.ServerAppendUnaryInterceptors(unaryInterceptors...),
		),
	}

	err := a.server.Init()
	if err != nil {
		return nil, fmt.Errorf("failed to initialize acceptor server: %w", err)
	}

	return a, nil
}

func (acceptor *Acceptor) Exit() {
	acceptor.server.Close()
}

const sendMetadata = "scream-send"

var errRemoteActorNotFound = status.Error(codes.NotFound, "scream: target actor not found")

// Routing only accepts a concrete local target. A stale address must never cause another hop
func (s *listen) Routing(ctx context.Context, req *router.RouteReq) (*router.RouteRes, error) {
	if req == nil || req.Msg == nil || req.Msg.Header == nil {
		return nil, fmt.Errorf("system: missing routing header")
	}
	actor, err := s.sys.FindActor(ctx, req.Msg.Header.TargetActorID)
	if errors.Is(err, addressbook.ErrUnknownActor) {
		return nil, errRemoteActorNotFound
	}
	if err != nil {
		return nil, err
	}
	if actor.Type() != req.Msg.Header.TargetActorType {
		return nil, fmt.Errorf("system: target type mismatch for %q", actor.ID())
	}
	send := metadata.ValueFromIncomingContext(ctx, sendMetadata)
	async := len(send) != 0 && send[0] == "1"
	if async {
		// The message can outlive the RPC after it enters the actor queue
		ctx = context.WithoutCancel(ctx)
	}
	mw := msg.NewBuilder(ctx).Build()
	mw.Req = req.Msg
	mw.Req.Header.PrevActorType = "GrpcAcceptor"
	if async {
		return &router.RouteRes{}, actor.Received(mw)
	}
	if err := localCall(actor, mw); err != nil {
		return nil, err
	}
	return &router.RouteRes{Msg: mw.Res}, nil
}
