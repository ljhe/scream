package node

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ljhe/scream/core"
	"github.com/ljhe/scream/core/addressbook"
	"github.com/ljhe/scream/def"
)

func exactID(id string) bool {
	switch id {
	case def.SymbolWildcard, def.SymbolLocalFirst, def.SymbolGroup, def.SymbolAll:
		return false
	}
	return strings.TrimSpace(id) != ""
}

func (sys *NormalSystem) SetResolver(kind core.ActorKind, resolver core.Resolver) error {
	if kind != core.ActorKindService && kind != core.ActorKindVirtual {
		return fmt.Errorf("system: unknown actor kind %d", kind)
	}
	sys.Lock()
	defer sys.Unlock()
	if sys.closed {
		return errors.New("system: node closed")
	}
	sys.resolvers[kind] = resolver
	return nil
}

func (sys *NormalSystem) resolve(ctx context.Context, id, ty string) (core.IActor, core.AddressInfo, error) {
	kind := sys.kinds[ty]
	if kind == core.ActorKindVirtual && !exactID(id) {
		return nil, core.AddressInfo{}, errors.New("system: virtual actor requires an exact ID")
	}
	sys.RLock()
	if sys.closed {
		sys.RUnlock()
		return nil, core.AddressInfo{}, errors.New("system: node closed")
	}
	resolver := sys.resolvers[kind]
	if resolver == nil {
		// Keep the default local fast path under one read lock.
		var local core.IActor
		switch id {
		case def.SymbolLocalFirst:
			for _, a := range sys.services {
				if a.Type() == ty {
					local = a
					break
				}
			}
		case def.SymbolWildcard:
		default:
			local = sys.actoridmap[id]
		}
		sys.RUnlock()
		if local != nil && local.Type() == ty {
			return local, core.AddressInfo{}, nil
		}
		if kind == core.ActorKindVirtual {
			return nil, core.AddressInfo{}, addressbook.ErrUnknownActor
		}
		resolver = sys.resolveService
	} else {
		sys.RUnlock()
	}

	// A custom resolver owns even local hits. Never invoke user code under the system lock.
	info, err := resolver(ctx, core.RouteRequest{NodeID: sys.nodeID, ActorID: id, ActorType: ty})
	if err != nil {
		return nil, core.AddressInfo{}, err
	}
	if exactID(id) {
		if info.ActorId != "" && info.ActorId != id {
			return nil, core.AddressInfo{}, fmt.Errorf("system: resolver changed actor ID %q", id)
		}
		info.ActorId = id
	}
	if info.Node == "" || !exactID(info.ActorId) || (info.ActorTy != "" && info.ActorTy != ty) {
		return nil, core.AddressInfo{}, fmt.Errorf("system: invalid route for %q type %q", id, ty)
	}
	if info.Node == sys.nodeID {
		local, err := sys.FindActor(ctx, info.ActorId)
		if err != nil || local.Type() != ty {
			return nil, core.AddressInfo{}, addressbook.ErrUnknownActor
		}
		return local, info, nil
	}
	if info.Ip == "" || info.Port < 0 || info.Port > 65535 {
		return nil, core.AddressInfo{}, fmt.Errorf("system: invalid remote address for %q", info.Node)
	}
	return nil, info, nil
}

func (sys *NormalSystem) resolveService(ctx context.Context, req core.RouteRequest) (core.AddressInfo, error) {
	if req.ActorID == def.SymbolWildcard || req.ActorID == def.SymbolLocalFirst {
		return sys.addressbook.GetWildcardActor(ctx, req.NodeID, req.ActorType)
	}
	return sys.addressbook.GetByID(ctx, req.ActorID)
}
