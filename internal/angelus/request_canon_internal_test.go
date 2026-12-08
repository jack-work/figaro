package angelus

import (
	"reflect"
	"slices"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
)

func TestTheDoorKnowsEveryIDKeyTheResolverReads(t *testing.T) {
	var got []string
	for name := range jsonFields(reflect.TypeFor[idKeys]()) {
		got = append(got, name)
	}
	want := append([]string{rpc.AriaKey}, secondaryIDKeys...)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("the door checks the spelling of %v, the resolver reads %v", got, want)
	}
}
