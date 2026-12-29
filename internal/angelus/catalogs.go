package angelus

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/jack-work/figaro/api/models"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/figaro"
	"github.com/jack-work/figaro/internal/store"
)

var catalogIDs = []string{models.FormID, models.PlanUsageFormID, rpc.ReapedFormID, rpc.TroupeFormID, rpc.SuccessionsFormID}

func isCatalogID(id string) bool {
	for _, d := range catalogIDs {
		if id == d {
			return true
		}
	}
	return false
}

func (h *handlers) catalog(id string) *store.Form {
	switch id {
	case models.FormID:
		if h.angelus.Models != nil {
			return h.angelus.Models.Form()
		}
	case models.PlanUsageFormID:
		if h.angelus.Models != nil {
			return h.angelus.Models.PlanUsageForm()
		}
	case rpc.ReapedFormID:
		return h.reaped.form
	case rpc.TroupeFormID:
		return h.troupeForm
	case rpc.SuccessionsFormID:
		return h.successionsForm()
	}
	return nil
}

func (h *handlers) readCatalog(id, method string, params json.RawMessage) (any, bool, error) {
	if id == rpc.SuccessionsFormID && h.succ != nil {
		h.succ.load()
	}
	if id == rpc.ReapedFormID {
		h.settleReapedForm()
	}
	f := h.catalog(id)
	if f == nil {
		return nil, true, fmt.Errorf("%s: this daemon does not keep it", id)
	}
	if method != rpc.MethodForm {
		return nil, true, fmt.Errorf("%s is a catalog: %s does not apply, read it with %s", id, method, rpc.MethodForm)
	}
	var req rpc.FormRequest
	if len(params) > 0 {
		_ = json.Unmarshal(params, &req)
	}
	if req.Intrinsic != "" && req.Intrinsic != figaro.IntrinsicState {
		return nil, true, fmt.Errorf("%s has no intrinsic %q", id, req.Intrinsic)
	}
	return figaro.FormResponseOf(f.Since(req.Since), ""), true, nil
}

func (h *handlers) publishCatalogs() {
	for _, id := range catalogIDs {
		f := h.catalog(id)
		if f == nil {
			continue
		}
		f.OnCommit(func(c store.Commit) {
			hb := h.angelus.Hubs.get(id)
			if hb == nil {
				return
			}
			_ = hb.Notify(rpc.MethodFormDelta, rpc.FormDelta{
				Schema: rpc.FormDeltaSchema, AriaID: id, Version: c.Version,
				Patch: c.Patch, At: time.Now().UnixMilli(),
			})
		})
	}
}

func isLocalFormID(id string) bool { return isCatalogID(id) || isCallerFormID(id) || isNavFormID(id) }
