package angelus

import (
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/store"
)

func (h *handlers) formRows() []rpc.FigaroInfoResponse {
	if h.angelus.Backend == nil {
		return nil
	}
	buried, _ := h.angelus.Backend.(buriedAsker)
	all := h.angelus.Backend.Forms()
	nodes := make(map[string]store.NodeView, len(all))
	for _, n := range all {
		if buried == nil || !buried.Buried(n.ID) {
			nodes[n.ID] = n
		}
	}
	listed := map[string]bool{}
	var out []rpc.FigaroInfoResponse
	var climb func(up string)
	climb = func(up string) {
		if up == "" || listed[up] {
			return
		}
		n, ok := nodes[up]
		if !ok || n.Kind != string(store.KindForm) {
			return
		}
		listed[up] = true
		l, ok := h.formListing(n.ID)
		if !ok || (l.Name == "" && l.Target == "") {
			return
		}
		row := rpc.FigaroInfoResponse{ID: n.ID, State: "form", Kind: n.Kind, Parent: n.Parent, Present: n.Present, Name: l.Name, TargetAria: l.Target, LastActive: h.angelus.Backend.LastTS(n.ID)}
		out = append(out, row)
		climb(drawnUnder(&row))
	}
	for _, n := range all {
		climb(n.ID)
	}
	return out
}
