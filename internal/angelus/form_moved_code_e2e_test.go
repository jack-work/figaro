package angelus_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/jkrpc"
)

func TestAWriteAtAVersionTheFormHasLeftIsRefusedWithItsOwnCode(t *testing.T) {
	r := onBehalfEndpoint(t)
	c, _, err := r.as(t, "figchat-gateway", "gluck")
	require.NoError(t, err)
	set := func(ifVersion uint64, key string) *rpc.SetResponse {
		reply := c.call(rpc.MethodSet, onAria(r.aria, map[string]any{"patch": plainPatch(t, map[string]string{key: "x"}), "if_version": ifVersion}))
		if reply.Error != nil {
			require.Equal(t, rpc.ErrCodeFormMoved, reply.Error.Code)
			require.Contains(t, reply.Error.Message, "form moved: ")
			return nil
		}
		var ok rpc.SetResponse
		require.NoError(t, json.Unmarshal(reply.Result, &ok))
		return &ok
	}
	first := set(0, "one")
	require.NotNil(t, first)
	require.NotNil(t, set(0, "two"))
	require.Nil(t, set(first.Version, "three"))

	err = dialAria(t, r.daemon, r.aria, nil).Call(r.ctx, rpc.MethodSet, map[string]any{"patch": plainPatch(t, map[string]string{"four": "x"}), "if_version": first.Version}, nil)
	var refused *jkrpc.Error
	require.ErrorAs(t, err, &refused)
	require.Equal(t, rpc.ErrCodeFormMoved, refused.Code)
	require.Contains(t, refused.Message, "form moved: ")
}
