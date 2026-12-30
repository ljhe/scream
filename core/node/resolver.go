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

func (sys *NormalSystem) SetVirtualResolver(resolver core.Resolver) error {
	sys.Lock()
	defer sys.Unlock()
	if sys.closed {
		return errors.New("system: node closed")
	}
	sys.virtualResolver = resolver
	return nil
}

func (sys *NormalSystem) resolve(ctx context.Context, id, ty string) (core.IActor, core.AddressInfo, error) {
	virtual := sys.kinds[ty] == core.ActorKindVirtual
	if virtual && !exactID(id) {
		return nil, core.AddressInfo{}, errors.New("system: virtual actor requires an exact ID")
	}
	sys.RLock()
	if sys.closed {
		sys.RUnlock()
		return nil, core.AddressInfo{}, errors.New("system: node closed")
	}
	var local core.IActor
	var resolver core.Resolver
	switch {
	case virtual:
		resolver = sys.virtualResolver
		if resolver == nil {
			local = sys.actoridmap[id]
		}
	case id == def.SymbolLocalFirst:
		for _, a := range sys.services {
			if a.Type() == ty {
				local = a
				break
			}
		}
	case id != def.SymbolWildcard:
		local = sys.services[id]
	}
	sys.RUnlock()
	if local != nil && local.Type() == ty {
		return local, core.AddressInfo{}, nil
	}

	// Run the callback or address book query outside the system lock
	var info core.AddressInfo
	var err error
	switch {
	case virtual:
		if resolver == nil {
			return nil, core.AddressInfo{}, addressbook.ErrUnknownActor
		}
		info, err = resolver(ctx, core.RouteRequest{NodeID: sys.nodeID, ActorID: id, ActorType: ty})
	case id == def.SymbolWildcard || id == def.SymbolLocalFirst:
		info, err = sys.addressbook.GetWildcardActor(ctx, sys.nodeID, ty)
	default:
		info, err = sys.addressbook.GetByID(ctx, id)
	}
	if err != nil {
		return nil, core.AddressInfo{}, err
	}
	if exactID(id) {
		if info.ActorId != "" && info.ActorId != id {
			return nil, core.AddressInfo{}, fmt.Errorf("system: route changed actor ID %q", id)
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
