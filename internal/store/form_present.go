package store

import (
	"errors"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/internal/formguard"
)

var ErrPresentOnly = errors.New("form: this form keeps only present state; a patched write does not apply")

var ErrPatchedAndPresent = errors.New("form: one write may not change both the patched and the present state: they are kept in two files, and a stop between them would keep half of it")

func NewPresentForm() *Form {
	f := NewMemForm()
	f.presentOnly = true
	return f
}

func (f *Form) Present() (form.Snapshot, uint64) {
	st := f.state.Load()
	return st.present, st.presentVersion
}

func (f *Form) HeadPresent() (form.Snapshot, uint64) {
	st := f.head.Load()
	return st.present, st.presentVersion
}

func (f *Form) ApplyPresent(patch form.Patch, guards []formguard.Guard) (uint64, error) {
	verdict, err := f.ApplyWrite(FormWrite{Present: patch, Guards: guards})
	return verdict.PresentVersion, err
}
