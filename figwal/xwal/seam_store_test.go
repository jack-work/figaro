package xwal

import "testing"

func seamStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenStore(t.TempDir(), StoreOptions{Main: "main"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}
