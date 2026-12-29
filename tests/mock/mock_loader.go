package mock

import (
	"context"
	"maps"

	"github.com/ljhe/scream/3rd/log"
	"github.com/ljhe/scream/core"
	"github.com/ljhe/scream/core/actor"
	"github.com/ljhe/scream/def"
	"github.com/ljhe/scream/router/msg"
)

type DefaultActorLoader struct {
	factory core.IActorFactory
}

func BuildDefaultActorLoader(factory core.IActorFactory) core.IActorLoader {
	return &DefaultActorLoader{factory: factory}
}

func (al *DefaultActorLoader) Pick(ctx context.Context, builder core.IActorBuilder) error {

	msgbuild := msg.NewBuilder(context.TODO())

	for key, value := range builder.GetOptions() {
		msgbuild.WithReqCustomFields(msg.Attr{Key: key, Value: value})
	}

	msgbuild.WithReqCustomFields(def.ActorID(builder.GetID()))
	msgbuild.WithReqCustomFields(def.ActorTy(builder.GetType()))

	go func() {
		err := builder.GetSystem().Call(def.SymbolWildcard, "MockDynamicPicker", "MockDynamicPick",
			msgbuild.Build(),
		)
		if err != nil {
			log.WarnF("[actorLoader] call dynamic picker err %v", err.Error())
		}
	}()

	return nil
}

// Builder selects an actor from the factory and provides a builder
func (al *DefaultActorLoader) Builder(ty string, sys core.ISystem) core.IActorBuilder {
	ac := al.factory.Get(ty)
	if ac == nil {
		return nil
	}

	builder := &actor.ActorLoaderBuilder{
		ISystem:          sys,
		ActorConstructor: *ac,
		IActorLoader:     al,
	}

	builder.Options = maps.Clone(ac.Options)
	return builder
}

func (al *DefaultActorLoader) AssignToNode(node core.INode) {
	actors := al.factory.GetActors()

	for _, act := range actors {

		if act.Dynamic {
			continue
		}

		builder := al.Builder(act.Name, node.System())
		if act.ID == "" {
			act.ID = act.Name
		}

		builder.WithID(node.ID() + "_" + act.ID)

		_, err := builder.Register(context.TODO())
		if err != nil {
			log.InfoF("assign to node build actor %s err %v", act.Name, err)
		}
	}
}
