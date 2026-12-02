package cli

import (
	"testing"

	"github.com/jack-work/figaro/api/rpc"
)

func TestARowActionFollowsItsKeyRebinding(t *testing.T) {
	if diags := withUserKeys(t, binds("list", "u", "restore", "r", "")); len(diags) > 0 {
		t.Fatalf("diagnostics: %v", diags)
	}
	tr, _ := studyKeysRig(t)
	v := &formView{src: reapedShaped(), open: map[string]bool{}}
	v.setView(actingView)
	var got []string
	v.act = func(a rpc.ViewAction) { got = append(got, a.Method) }
	tr.showLivePit("form show", v, false)
	tr.pit.lines(100, 20)
	tr.key('u')
	if len(got) != 1 || got[0] != rpc.MethodReapedRestore {
		t.Fatalf("u ran %v, want the restore action", got)
	}
	got = nil
	tr.key('r')
	if len(got) != 0 {
		t.Errorf("the old key still ran %v", got)
	}
	if key := keyForAction(modeList, "restore"); key != "u" {
		t.Errorf("the hint names %q for restore", key)
	}
}

func TestAViewOnlyKeyTheLiveViewDoesNotClaimActsAsUnbound(t *testing.T) {
	for key, want := range map[byte]string{'f': "fork", 'c': "comment"} {
		tr, _ := studyKeysRig(t)
		withFormPit(tr)
		tr.key(key)
		if pitToken(tr) != "none" {
			t.Errorf("%c left the pit open", key)
		}
		if tr.pending != want {
			t.Errorf("%c armed %q, want %q", key, tr.pending, want)
		}
	}
}
