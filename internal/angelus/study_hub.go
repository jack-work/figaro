package angelus

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jack-work/figaro/internal/arialog"
	"github.com/jack-work/figaro/internal/authz"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/store"
)

func (h *handlers) studyForHub(ariaID, formID string, keys []string, drop bool) ([]string, error) {
	b := h.angelus.Backend
	if b == nil {
		return nil, fmt.Errorf("study: no backend")
	}
	if !drop {
		if err := store.RequireStudyTarget(b, ariaID, formID); err != nil {
			return nil, err
		}
	}
	decl, err := studyThroughStore(b, ariaID, formID, keys, drop)
	if err != nil {
		return nil, err
	}
	if decl.Changed {
		b.SetObservedForms(ariaID, decl.Studies)
		if formID != "" {
			h.markStudyForHub(ariaID, formID, !drop)
		}
	}
	return decl.Studies, nil
}

func studyThroughStore(b store.Backend, ariaID, formID string, keys []string, drop bool) (store.StudyDecl, error) {
	sb, ok := b.(studyBackend)
	if !ok || formID == "" {
		return store.StudyDecl{}, fmt.Errorf("study: this backend cannot study")
	}
	if drop {
		return sb.DropForm(ariaID, formID)
	}
	return sb.StudyForm(ariaID, formID, keys)
}

type studyBackend interface {
	StudyForm(observerID, sourceFormID string, keys []string) (store.StudyDecl, error)
	DropForm(observerID, sourceFormID string) (store.StudyDecl, error)
}

func (h *handlers) markStudyForHub(ariaID, formID string, began bool) {
	log, err := h.angelus.Backend.OpenFigIR(ariaID)
	if err != nil {
		return
	}
	_, _ = log.Append(arialog.Entry[message.Message]{Payload: message.Message{
		Role:      message.RoleInput,
		Study:     &message.StudyMark{FormID: formID, Began: began},
		Timestamp: time.Now().UnixMilli(),
	}})
}

func (h *handlers) castForHub(ctx context.Context, ariaID string, req rpc.CastRequest) (rpc.CastResponse, error) {
	b := h.angelus.Backend
	if b == nil {
		return rpc.CastResponse{}, fmt.Errorf("cast: no backend")
	}
	done, err := h.angelus.enterLiving(ariaID)
	if err != nil {
		return rpc.CastResponse{}, fmt.Errorf("cast: %w", err)
	}
	defer done()
	res := rpc.CastResponse{RoleID: req.FormID}

	if req.RolePatch != nil && !req.RolePatch.IsIdentity() {
		if req.RolePatch.Object == nil {
			return res, fmt.Errorf("cast: a role patch must be an object patch")
		}
		raw, err := json.Marshal(ariaID)
		if err != nil {
			return res, err
		}
		id, _, err := b.CreateForm("", req.RolePatch.With("target-aria", raw), mintedBy(ctx), store.AtRoot())
		if err != nil {
			return res, fmt.Errorf("cast: mint role: %w", err)
		}
		res.RoleID, res.Patched = id, true
	} else {
		if err := store.RequireCastTarget(b, res.RoleID); err != nil {
			return res, err
		}
	}

	held, err := b.FormState(ariaID)
	if err != nil {
		return res, err
	}
	if err := store.RefuseKeyedCastStudy(held, res.RoleID); err != nil {
		return res, fmt.Errorf("cast: study %s: %w", res.RoleID, err)
	}
	if why, withheld := authz.CastStudyWithheld(ctx); withheld {
		res.Withheld = why
	} else {
		studies, err := h.studyForHub(ariaID, res.RoleID, nil, false)
		if err != nil {
			return res, fmt.Errorf("cast: study %s: %w", res.RoleID, err)
		}
		res.Studied = slices.Contains(studies, res.RoleID)
	}

	if !res.Patched {
		raw, err := json.Marshal(ariaID)
		if err != nil {
			return res, err
		}
		if _, err := b.ApplyForm(res.RoleID, form.Patch{}.With("target-aria", raw)); err != nil {
			return res, fmt.Errorf("cast: point %s here (study registered, partial): %w", res.RoleID, err)
		}
		res.Patched = true
	}
	return res, nil
}
