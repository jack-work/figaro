package cli

import (
	"github.com/jack-work/figaro/internal/boot"
	"github.com/jack-work/figaro/internal/store"
)

func claimOfflineStore(root, role string) (release func(), err error) {
	f, err := boot.ClaimStore(root, role)
	if err != nil {
		return nil, err
	}
	return func() { f.Close() }, nil
}

func openOfflineBackend(root, role string) (*store.XwalBackend, func() error, error) {
	release, err := claimOfflineStore(root, role)
	if err != nil {
		return nil, nil, err
	}
	be, err := store.NewXwalBackend(root, 0)
	if err != nil {
		release()
		return nil, nil, err
	}
	return be, func() error {
		defer release()
		return be.Close()
	}, nil
}
