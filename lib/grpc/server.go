package grpc

import (
	"errors"
	"fmt"
	"net"

	"github.com/ljhe/scream/3rd/log"

	grpc_middleware "github.com/grpc-ecosystem/go-grpc-middleware"
	"google.golang.org/grpc"
)

var (
	// ErrServiceUnavailiable 没有可用的服务
	ErrServiceUnavailiable = errors.New("service not registered")
)

// Server RPC 服务端
type Server struct {
	rpc *grpc.Server

	listen net.Listener
	parm   ServerParm
}

func BuildServerWithOption(opts ...ServerOption) *Server {

	p := ServerParm{
		ListenAddr: ":14222",
	}

	for _, opt := range opts {
		opt(&p)
	}

	var rpcserver *grpc.Server

	if len(p.UnaryInterceptors) != 0 {
		rpcserver = grpc.NewServer(grpc.UnaryInterceptor(grpc_middleware.ChainUnaryServer(p.UnaryInterceptors...)))
	} else {
		rpcserver = grpc.NewServer()
	}

	if p.Handler == nil {
		panic(fmt.Errorf("grpc server handler not set"))
	}

	if rpcserver == nil {
		panic(fmt.Errorf("grpc server not set"))
	}

	return &Server{
		parm: p,
		rpc:  rpcserver,
	}

}

func (s *Server) Init() error {
	rpcListen, err := net.Listen("tcp", s.parm.ListenAddr)
	if err != nil {
		return fmt.Errorf("grpc: listen on %s: %w", s.parm.ListenAddr, err)
	}

	s.listen = rpcListen
	return nil
}

// Server 获取rpc服务器
func (s *Server) Server() interface{} {
	return s.rpc
}

// Run 运行
func (s *Server) Run() {

	// register rpc handler
	s.parm.Handler(s.rpc)

	go func() {
		log.InfoF("grpc server serving ...")

		if err := s.rpc.Serve(s.listen); err != nil {
			log.InfoF("grpc exit %v", err.Error())
		}
	}()

}

// Close 退出处理
func (s *Server) Close() {
	log.InfoF("grpc %v closed", s.parm.ListenAddr)

	if s.parm.GracefulStop {
		s.rpc.GracefulStop()
	} else {
		s.rpc.Stop()
	}
	// Serve may not have taken ownership of the listener if startup failed after Init
	if s.listen != nil {
		_ = s.listen.Close()
	}

	log.InfoF("grpc %v close succ", s.parm.ListenAddr)
}
