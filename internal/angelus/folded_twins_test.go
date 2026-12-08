package angelus

import (
	"encoding/json"
	"testing"
)

func TestFoldJSONNameAgreesWithEncodingJSON(t *testing.T) {
	type probe struct {
		Field string `json:"if_version_k"`
	}
	for _, key := range []string{"if_version_k", "IF_VERSION_K", "if_verſion_k", "if_version_\u212a", "If_VeRſIoN_\u212a"} {
		var p probe
		if err := json.Unmarshal([]byte(`{"`+key+`":"hit"}`), &p); err != nil {
			t.Fatal(err)
		}
		matched := p.Field == "hit"
		folds := foldJSONName(key) == foldJSONName("if_version_k")
		if matched != folds {
			t.Errorf("%q: encoding/json matched=%v, foldJSONName agrees=%v", key, matched, folds)
		}
	}
	for _, key := range []string{"ıf_version_k", "if_version"} {
		var p probe
		_ = json.Unmarshal([]byte(`{"`+key+`":"hit"}`), &p)
		if p.Field == "hit" || foldJSONName(key) == foldJSONName("if_version_k") {
			t.Errorf("%q must name another field", key)
		}
	}
}
