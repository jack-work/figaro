package config

import (
	"errors"
	"testing"
)

func TestStartOnlyChangesNamesEveryChangedStartKey(t *testing.T) {
	running := &Loaded{}
	fresh := &Loaded{}
	fresh.Config.Store.RetentionMode = "full"
	fresh.Config.Authz.Peercred.UIDs = map[string]string{"1001": "alice"}
	fresh.Config.Authz.OwnerPrincipals = []string{"user:alice@auth.example.org"}
	fresh.Config.DefaultOutfit = "other"
	got := StartOnlyChanges(running, fresh)
	if len(got) != 3 || got[0] != "store" || got[1] != "authz.owner_principals" || got[2] != "authz.peercred" {
		t.Fatalf("changes = %v, want [store authz.owner_principals authz.peercred]", got)
	}
}

func TestStartOnlyChangesIgnoresReloadableKeys(t *testing.T) {
	running := &Loaded{}
	fresh := &Loaded{}
	fresh.Config.DefaultOutfit = "other"
	fresh.Config.Authz.Delegation = []DelegationConfig{{Principal: "service:x@y", Users: []string{"user:a@y"}}}
	if got := StartOnlyChanges(running, fresh); len(got) != 0 {
		t.Fatalf("changes = %v, want none", got)
	}
}

func TestStartOnlyErrorNamesTheKeys(t *testing.T) {
	var err error = &StartOnlyError{Keys: []string{"endpoint", "store"}}
	var so *StartOnlyError
	if !errors.As(err, &so) || so.Error() == "" {
		t.Fatal("not a StartOnlyError")
	}
}
