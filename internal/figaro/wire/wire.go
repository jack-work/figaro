package wire

import (
	"fmt"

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
		return fmt.Errorf("%w (trunks = false in config.toml starts without the drawn tree; kill -r, gc and lifetimes then follow the stored tree)", err)
	}
	s.SetTree(t)
	return nil
}
