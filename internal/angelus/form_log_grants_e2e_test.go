package angelus_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/internal/store"
)

// A form's log names who wrote each record. A caller that may read the form
// but not the writer sees the principal and no aria or role: the log must not
// hand out ids the caller could not list.
func TestFormLogShowsTheWriterOnlyToWhoMayReadIt(t *testing.T) {
	r := svcEndpoint(t, "decide:outfit:narrow-decide")
	writer := r.owned
	role, _, err := r.a.Backend.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{
		"name": json.RawMessage(`"Engineer"`), "target-aria": json.RawMessage(`"` + writer + `"`)}, nil))
	require.NoError(t, err)
	board, _, err := r.a.Backend.CreateForm("", form.Build(form.Snapshot{}, map[string]json.RawMessage{"seed": json.RawMessage(`0`)}, nil))
	require.NoError(t, err)
	_, err = r.a.Backend.ApplyFormWrite(board, store.FormWrite{
		Patch:  form.Build(form.Snapshot{}, map[string]json.RawMessage{"state": json.RawMessage(`"claimed"`)}, nil),
		Origin: store.Origin{Principal: "user:1000", Aria: writer},
	})
	require.NoError(t, err)

	read := func() rpc.FormLogWriter {
		t.Helper()
		reply := r.client().call(rpc.MethodFormLog, map[string]any{rpc.AriaKey: board, "key": []string{"state"}})
		require.Nil(t, reply.Error)
		var resp rpc.FormLogResponse
		require.NoError(t, json.Unmarshal(reply.Result, &resp))
		require.Len(t, resp.Records, 1)
		return resp.Records[0].By
	}

	r.grant("read:aria:" + board)
	by := read()
	require.Equal(t, "user:1000", by.Principal)
	require.Empty(t, by.Aria, "the writer's aria reached a caller that may not read it")
	require.Empty(t, by.Roles, "the writer's roles reached a caller that may not read them")

	r.grant("read:aria:"+board, "read:aria:"+writer)
	by = read()
	require.Equal(t, writer, by.Aria)
	require.Empty(t, by.Roles, "a role the caller may not read was shown")

	r.grant("read:aria:"+board, "read:aria:"+writer, "list:aria:"+role)
	by = read()
	require.Equal(t, []rpc.FormLogRole{{ID: role, Name: "Engineer"}}, by.Roles)
}
