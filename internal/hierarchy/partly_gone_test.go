package hierarchy

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestAPartlyFailedDeleteSaysWhoIsGoneAndWhoIsNot(t *testing.T) {
	cause := errors.New("the disk is full")
	for _, tc := range []struct {
		err  *PartlyGoneError
		says []string
	}{
		{&PartlyGoneError{Gone: []string{"b", "@c"}, Spared: []string{"a"}, Err: cause}, []string{"2 of 3 are deleted: b, @c", "not deleted: a", "ask again", "the disk is full"}},
		{&PartlyGoneError{Gone: []string{"a"}, Err: cause}, []string{"deleted: a", "in the background", "the disk is full"}},
	} {
		for _, want := range tc.says {
			if !strings.Contains(tc.err.Error(), want) {
				t.Errorf("%q does not say %q", tc.err.Error(), want)
			}
		}
		if !errors.Is(tc.err, cause) {
			t.Error("the cause is lost")
		}
	}
}

type lone struct{ Engine }

func (lone) Node(id string) (Node, bool)             { return Node{ID: id, Aria: true}, true }
func (lone) DeleteSet(id string) []string            { return []string{id} }
func (lone) StorageOrphans(string) ([]string, error) { return nil, nil }
func (lone) Overrides() map[string]string            { return nil }
func (lone) DrawnChildren(string) []string           { return nil }
func (lone) Drawn(string) (string, bool)             { return "", true }
func (lone) Stored(string) (string, bool)            { return "", true }

// What is committed is the plan as it was derived anew. A condition the caller
// set and the derivation dropped is a condition nobody judges.
func TestADerivedPlanKeepsEverythingItsCallerAskedFor(t *testing.T) {
	asked := Plan{Op: Kill, Node: "a"}
	v := reflect.ValueOf(&asked).Elem()
	derived := map[string]bool{"Moves": true, "Delete": true, "Version": true}
	for i := range v.NumField() {
		name, f := v.Type().Field(i).Name, v.Field(i)
		if name == "Op" || name == "Node" || name == "Lift" || derived[name] {
			continue
		}
		fill(t, name, f)
	}
	got, err := (&Hierarchy{eng: lone{}}).derive(asked)
	if err != nil {
		t.Fatal(err)
	}
	g := reflect.ValueOf(got)
	for i := range v.NumField() {
		name := v.Type().Field(i).Name
		if !derived[name] && !reflect.DeepEqual(g.Field(i).Interface(), v.Field(i).Interface()) {
			t.Errorf("%s is %v after the derivation, the caller asked for %v", name, g.Field(i), v.Field(i))
		}
	}
	if !slices.Equal(got.Delete, []string{"a"}) {
		t.Errorf("it takes %v", got.Delete)
	}
}

func fill(t *testing.T, name string, f reflect.Value) {
	t.Helper()
	switch f.Kind() {
	case reflect.Int:
		f.SetInt(7)
	case reflect.Uint64:
		f.SetUint(7)
	case reflect.Bool:
		f.SetBool(true)
	case reflect.String:
		f.SetString("x")
	case reflect.Slice:
		f.Set(reflect.ValueOf([]string{"x"}))
	case reflect.Map:
		f.Set(reflect.ValueOf(map[string]string{"x": "y"}))
	case reflect.Pointer:
		f.Set(reflect.New(f.Type().Elem()))
	case reflect.Struct:
		for i := range f.NumField() {
			fill(t, name, f.Field(i))
		}
	default:
		t.Fatalf("the row cannot fill %s, a %s", name, f.Kind())
	}
}
