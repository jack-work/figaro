package angelus

import (
	"encoding/json"

	"github.com/jack-work/figaro/api/models"

	"github.com/jack-work/figaro/api/rpc"
)

var purgeParams, _ = json.Marshal(rpc.KillRequest{Recursive: true, Now: true})

var ariaRowActions = []rpc.ViewAction{
	{Action: "activate", Label: "attend", Local: rpc.ViewAttend},
	{Action: "delete", Label: "kill", Method: rpc.MethodKill, Confirm: true},
}

var formViews = map[string]rpc.FormView{
	rpc.ReapedFormID: {
		Rows:  []string{"items.*"},
		Open:  []string{"items"},
		Sort:  "purge_at",
		Label: "mantra",
		Actions: []rpc.ViewAction{
			{Action: "restore", Label: "restore", Method: rpc.MethodReapedRestore},
			{Action: "delete-now", Label: "purge now", Method: rpc.MethodKill, Params: purgeParams, Confirm: true},
		},
	},
	rpc.TroupeFormID: {
		Rows:  []string{"*"},
		Mount: "form",
		Mark:  &rpc.ViewMark{Key: "self", Equals: "true"},
	},
	rpc.AriasFormID: {
		Rows:    []string{"arias.*", "**.forks.*"},
		Open:    []string{"arias", "**.forks"},
		RowAria: "id",
		Mount:   "id",
		Through: "forks",
		Label:   "mantra",
		Badge:   "role",
		Sort:    "-recency",
		Mark:    &rpc.ViewMark{Key: "id", KeySubject: "aria_id"},
		Overlay: &rpc.ViewOverlay{Form: rpc.TopologyFormID, Key: "parent"},
		Actions: ariaRowActions,
	},
	rpc.RecentFormID: {
		Rows:    []string{"*"},
		RowAria: "id",
		Mount:   "id",
		Label:   "title",
		Aside:   "active_at",
		Sort:    "-active_at",
		Mark:    &rpc.ViewMark{Key: "id", KeySubject: "aria_id"},
		Actions: ariaRowActions,
	},
	models.FormID: {
		Rows:  []string{"*.models.*", "*.upstreams.**.models.*"},
		Via:   models.BranchesKey,
		Open:  []string{"*", "**.models", "**.upstreams", "**.upstreams.*"},
		Skip:  "hidden",
		Label: "name",
		Mark:  &rpc.ViewMark{GroupSubject: models.ProviderKey, RowSubject: models.ModelKey},
		Actions: []rpc.ViewAction{
			{Action: "activate", Label: "use this model", Method: rpc.MethodModelsPick, Target: rpc.TargetSubject,
				Args: map[string]rpc.ViewArg{"provider": rpc.ArgGroup, "model": rpc.ArgRow}},
		},
	},
}

func init() {
	formViews[rpc.GlobalAriasFormID] = formViews[rpc.AriasFormID]
}

var navView = rpc.FormView{
	Rows:    []string{"entries.*"},
	Open:    []string{"entries"},
	RowAria: "id",
	Label:   "name",
	Aside:   "mantra",
	Sort:    "n",
	Mark:    &rpc.ViewMark{Key: "here", Equals: "true"},
	Actions: []rpc.ViewAction{{Action: "activate", Label: "attend", Local: rpc.ViewAttend}},
}

func formViewOf(id string) *rpc.FormView {
	if isNavFormID(id) {
		v := navView
		return &v
	}
	v, ok := formViews[id]
	if !ok {
		return nil
	}
	return &v
}
