package wire

import (
	"github.com/jack-work/figaro/internal/store"
)

type Capabilities struct {
	Trunks bool
}

func Install(s *store.XwalStore, root string, caps Capabilities) error {
	if !caps.Trunks {
		return nil
	}
	t, err := store.OpenTopologyTree(s, root)
	if err != nil {
		return err
	}
	s.SetTree(t)
	return nil
}
