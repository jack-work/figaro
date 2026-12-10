package store

import (
	"encoding/json"
	"testing"

	"github.com/jack-work/figaro/api/message"
)

func TestTheFoldReadsAPayloadsRoleAsEncodingJSONDoes(t *testing.T) {
	for _, payload := range []string{
		`{"role":"user","content":[]}`,
		`{"content":[{"text":"a \"role\": b","type":"prose"}],"role":"assistant","timestamp":3}`,
		`{"accepted":true,"content":[]}`,
		`{"content":{"role":"nested"},"role":"genesis"}`,
		`{"role":"us\u0065r"}`,
		`{"role":null}`,
		`[1,2]`,
		``,
		`{"Role":"user","content":[]}`,
		`{"ROLE":"assistant"}`,
		`{"role":"user","role":"genesis"}`,
		`{"role":"genesis","Role":"user"}`,
		`{"role": "a,b"}`,
		`{"role":"genesis"} trailing`,
		`{"role":"genesis",`,
		`{"role":"genesis","content":[}`,
		`{"content":[],"role":"genesis"}`,
		`{}`,
	} {
		var want struct {
			Role message.Role `json:"role"`
		}
		_ = json.Unmarshal([]byte(payload), &want)
		if got := leadingRole([]byte(payload)); got != want.Role {
			t.Errorf("%s: role %q, encoding/json reads %q", payload, got, want.Role)
		}
	}
}
