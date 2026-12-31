package figaro

// An aria observes a set of forms. Every IR append stamps the set's positions
// and the provider translator derives each member's patch-fold between stamps;
// there is no push and no watcher, the stamp is the moment of observation.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/jack-work/figaro/internal/arialog"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/internal/authz"
	"github.com/jack-work/figaro/internal/formdelta"
	"github.com/jack-work/figaro/internal/store"
)

// StudiesKey lives on the aria's own form, so a fork inherits the relationship
// while the studied form is never copied.
const StudiesKey = store.StudiesKey

func StudiesFromSnapshot(snap form.Snapshot) []string { return form.Studies(snap) }

// resumeStudies re-declares the observed set from the bound form, the durable truth.
func (a *Agent) resumeStudies() {
	ids := StudiesFromSnapshot(a.form.Snapshot())
	a.backend.SetObservedForms(a.id, ids)

}

// requireStudyTarget shares one rule and wording with the hub's half.
func (a *Agent) requireStudyTarget(formID string) error {
	return store.RequireStudyTarget(a.backend, a.id, formID)
}

// Study is durable on the bound form, declared to the store, and stated in the IR.
// No transactional guarantee: that is cast's job.
func (a *Agent) Study(formID string, keys []string) ([]string, error) {
	if err := a.requireStudyTarget(formID); err != nil {
		return nil, err
	}
	decl, err := a.declareStudy(formID, keys, false)
	if err != nil {
		return nil, err
	}
	if decl.Changed {
		a.appendStudyMark(formID, true)
	}
	return decl.Studies, nil
}

func (a *Agent) Drop(formID string) ([]string, error) {
	decl, err := a.declareStudy(formID, nil, true)
	if err != nil {
		return nil, err
	}
	if decl.Changed {
		a.appendStudyMark(formID, false)
	}
	return decl.Studies, nil
}

// declareStudy writes through the store, then refreshes the agent's own bound form
// mirror, which renders from an in-memory snapshot.
func (a *Agent) declareStudy(formID string, keys []string, drop bool) (store.StudyDecl, error) {
	sb, ok := a.backend.(studyBackend)
	if !ok {
		// A missing source is legal on drop; a missing store is not.
		return store.StudyDecl{}, fmt.Errorf("study: this backend cannot study")
	}
	var decl store.StudyDecl
	var err error
	if drop {
		decl, err = sb.DropForm(a.id, formID)
	} else {
		decl, err = sb.StudyForm(a.id, formID, keys)
	}
	if err != nil || !decl.Changed {
		return decl, err
	}
	a.publishStudies(decl)
	return decl, nil
}

func (a *Agent) publishStudies(decl store.StudyDecl) {
	a.studiesMu.Lock()
	defer a.studiesMu.Unlock()
	if decl.Version <= a.studiesVersion {
		return
	}
	a.studiesVersion = decl.Version
	set := map[string]json.RawMessage{}
	var remove []string
	for k, raw := range decl.Declared {
		if raw == nil {
			remove = append(remove, k)
			continue
		}
		set[k] = raw
	}
	a.form.Apply(form.Build(a.form.Snapshot(), set, remove))
	if a.backend != nil {
		a.backend.SetObservedForms(a.id, decl.Studies)
	}
}

type studyBackend interface {
	StudyForm(observerID, sourceFormID string, keys []string) (store.StudyDecl, error)
	DropForm(observerID, sourceFormID string) (store.StudyDecl, error)
}

// appendStudyMark queues the transition; the drain loop writes it at a round boundary.
func (a *Agent) appendStudyMark(formID string, began bool) {
	if a.figLog == nil {
		return
	}
	a.inbox.Send(event{
		typ:       eventStudyMark,
		studyMark: &message.StudyMark{FormID: formID, Began: began},
	})
}

func (a *Agent) TellStudyLeft(formID string) <-chan error {
	done := make(chan error, 1)
	if a.figLog == nil {
		done <- fmt.Errorf("study: %s keeps no log", a.id)
		return done
	}
	a.inbox.Send(event{
		typ:       eventStudyMark,
		studyMark: &message.StudyMark{FormID: formID},
		studyLeft: done,
	})
	return done
}

func (a *Agent) serviceStudyMark(evt event) {
	if evt.studyLeft == nil {
		a.writeStudyMark(evt.studyMark)
		return
	}
	evt.studyLeft <- a.tellStudyLeft(evt.studyMark)
}

func (a *Agent) tellStudyLeft(mark *message.StudyMark) error {
	if guard, ok := a.backend.(interface {
		SourceLeft(id string) (bool, error)
	}); ok {
		left, err := guard.SourceLeft(mark.FormID)
		if err != nil {
			return fmt.Errorf("%s cannot be read: its study is not ended: %w", mark.FormID, err)
		}
		if !left {
			return nil
		}
	}
	e, err := a.writer().Append(arialog.Entry[message.Message]{Payload: message.Message{
		Role:      message.RoleInput,
		Study:     mark,
		Timestamp: time.Now().UnixMilli(),
	}})
	if err != nil {
		return err
	}
	if fb, ok := a.backend.(formdelta.Backend); ok {
		if err := formdelta.RecordDelivered(fb, a.id, a.figLog, e); err != nil {
			return err
		}
	}
	if _, err := a.declareStudy(mark.FormID, nil, true); err != nil {
		return err
	}
	if ender, ok := a.backend.(interface{ EndStudy(string, string) error }); ok {
		return ender.EndStudy(a.id, mark.FormID)
	}
	return nil
}

func (a *Agent) writeStudyMark(mark *message.StudyMark) {
	if a.figLog == nil || mark == nil {
		return
	}
	_, _ = a.writer().Append(arialog.Entry[message.Message]{Payload: message.Message{
		Role:      message.RoleInput,
		Study:     mark,
		Timestamp: time.Now().UnixMilli(),
	}})
}

// castOp runs on the caller's goroutine, not the inbox: a cast from inside
// this aria's own turn would otherwise wait on the loop running that turn.
type castOp struct {
	roleID    string      // "" when rolePatch mints one
	rolePatch *form.Patch // the role is born cast
	mintedBy  string
	withheld  string
	noStudy   bool
}

type castResult struct {
	roleID   string
	studied  bool
	patched  bool
	withheld string
	err      error
}

func (a *Agent) serviceCast(op *castOp) castResult {
	res := castResult{roleID: op.roleID}

	if op.rolePatch != nil {
		// Mint under the null form with target-aria set, so there is no separate patch step to half-fail.
		b, _ := json.Marshal(a.id)
		cast := form.Merge(*op.rolePatch, form.Build(form.Snapshot{},
			map[string]json.RawMessage{"target-aria": b}, nil))
		id, _, err := a.backend.CreateForm("", cast, store.MintedBy(op.mintedBy), store.AtRoot())
		if err != nil {
			res.err = fmt.Errorf("cast: mint role: %w", err)
			return res
		}
		res.roleID = id
		res.patched = true
	} else {
		if err := store.RequireCastTarget(a.backend, op.roleID); err != nil {
			res.err = err
			return res
		}
	}

	if op.noStudy {
		res.withheld = op.withheld
		return a.pointRoleHere(res)
	}
	held, err := a.backend.FormState(a.id)
	if err != nil {
		res.err = fmt.Errorf("cast: %w", err)
		return res
	}
	if err := store.RefuseKeyedCastStudy(held, res.roleID); err != nil {
		res.err = fmt.Errorf("cast: study %s: %w", res.roleID, err)
		return res
	}
	if err := a.requireStudyTarget(res.roleID); err != nil {
		res.err = fmt.Errorf("cast: study %s: %w", res.roleID, err)
		return res
	}
	decl, err := a.declareStudy(res.roleID, nil, false)
	if err != nil {
		res.err = fmt.Errorf("cast: study %s: %w", res.roleID, err)
		return res
	}
	if decl.Changed {
		a.appendStudyMark(res.roleID, true)
		res.studied = true
	}

	return a.pointRoleHere(res)
}

func (a *Agent) pointRoleHere(res castResult) castResult {
	if res.patched {
		return res
	}
	b, _ := json.Marshal(a.id)
	if _, err := a.backend.ApplyForm(res.roleID, form.Build(form.Snapshot{}, map[string]json.RawMessage{"target-aria": b}, nil)); err != nil {
		res.err = fmt.Errorf("cast: point %s here (study registered: partial): %w", res.roleID, err)
		return res
	}
	res.patched = true
	return res
}

// Cast runs on the caller's goroutine; see castOp.
func (a *Agent) Cast(ctx context.Context, roleID string, rolePatch *form.Patch) (castResult, error) {
	if err := ctx.Err(); err != nil {
		return castResult{}, fmt.Errorf("cast: %w", err)
	}
	why, withheld := authz.CastStudyWithheld(ctx)
	res := a.serviceCast(&castOp{roleID: roleID, rolePatch: rolePatch, mintedBy: authz.PrincipalText(authz.PrincipalOf(ctx)), withheld: why, noStudy: withheld})
	return res, res.err
}

func (a *Agent) StudyList() []string {
	return StudiesFromSnapshot(a.form.Snapshot())
}

type studyManyBackend interface {
	StudyForms(observerID string, studies []store.StudySpec) (store.StudyDecl, error)
}

func (a *Agent) StudyMany(studies []store.StudySpec) ([]string, error) {
	for _, s := range studies {
		if err := a.requireStudyTarget(s.Form); err != nil {
			return nil, err
		}
	}
	sb, ok := a.backend.(studyManyBackend)
	if !ok {
		return nil, fmt.Errorf("study: this backend cannot study")
	}
	decl, err := sb.StudyForms(a.id, studies)
	if decl.Changed {
		a.publishStudies(decl)
		for _, s := range studies {
			if slices.Contains(decl.Studies, s.Form) {
				a.appendStudyMark(s.Form, true)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return decl.Studies, nil
}

func (a *Agent) roleAttributes() []attribute.KeyValue {
	b, ok := a.backend.(interface{ RolesHeldBy(aria string) []string })
	if !ok {
		return nil
	}
	held := b.RolesHeldBy(a.id)
	if len(held) == 0 {
		return nil
	}
	return []attribute.KeyValue{attribute.String("figaro.role", strings.Join(held, ","))}
}
