package mock

import (
	"context"
	"maps"

	"github.com/ljhe/scream/3rd/log"
	"github.com/ljhe/scream/core"
	"github.com/ljhe/scream/core/actor"
)

type DefaultActorLoader struct {
	factory core.IActorFactory
}

func BuildDefaultActorLoader(factory core.IActorFactory) core.IActorLoader {
	return &DefaultActorLoader{factory: factory}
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
	for _, act := range al.factory.GetActors() {
		if act.Dynamic {
			continue
		}

		builder := al.Builder(act.Name, node.System())
		id := act.ID
		if id == "" {
			id = act.Name
		}
		builder.WithID(node.ID() + "_" + id)

		_, err := builder.Register(context.TODO())
		if err != nil {
			log.InfoF("assign to node build actor %s err %v", act.Name, err)
		}
	}
}
