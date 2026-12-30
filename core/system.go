package core

import (
	"context"
	"errors"
	"sync"

	"github.com/ljhe/scream/lib/pubsub"
	"github.com/ljhe/scream/router/msg"
)

type CreateFunc func(IActorBuilder) IActor

var ErrActorRegisterRepeat = errors.New("[system] register actor repeat")

type RouteRequest struct {
	NodeID    string // sending node
	ActorID   string // exact ID or service routing symbol
	ActorType string
}

// Resolver selects a destination for Call and Send. It must be safe for concurrent use.
// For exact requests the runtime fills in ActorId. Wildcards require a concrete ActorId.
type Resolver func(context.Context, RouteRequest) (AddressInfo, error)

type ISystem interface {
	// SetResolver replaces one kind's resolver on this node. Nil restores its default.
	SetResolver(ActorKind, Resolver) error

	Register(context.Context, IActorBuilder) (IActor, error)
	Unregister(id, ty string) error

	Actors() []IActor

	FindActor(ctx context.Context, id string) (IActor, error)

	// Call sends an event to another actor
	// Synchronous call semantics (actual implementation is asynchronous, each call is in a separate goroutine)
	Call(idOrSymbol, actorType, event string, mw *msg.Wrapper) error

	// Send sends an event to another actor
	// Asynchronous call semantics, does not block the current goroutine, used for long-running RPC calls
	Send(idOrSymbol, actorType, event string, mw *msg.Wrapper) error

	// Pub semantics for pubsub, used to publish messages to an actor's message cache queue
	Pub(topic string, event string, body []byte) error

	// Sub listens to messages in a channel within a specific topic
	//  opts can be used to set initial values on first listen, such as setting the TTL for messages in this topic
	Sub(topic string, channel string, opts ...pubsub.TopicOption) (*pubsub.Channel, error)

	// Loader returns the actor loader
	Loader(string) IActorBuilder

	AddressBook() IAddressBook

	Exit(*sync.WaitGroup)
}

// chlidren ...
