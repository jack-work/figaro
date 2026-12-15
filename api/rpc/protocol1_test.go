package rpc

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProtocol1Fixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/protocol1.json")
	require.NoError(t, err)
	var fx struct {
		Accepts []struct {
			Version int  `json:"version"`
			Want    bool `json:"want"`
		} `json:"accepts"`
		PeerProtocol []struct {
			Advertised int `json:"advertised"`
			Want       int `json:"want"`
		} `json:"peer_protocol"`
		LapseMethod []struct {
			Version int    `json:"version"`
			Want    string `json:"want"`
		} `json:"lapse_method"`
		Relay []struct {
			Method  string `json:"method"`
			Version int    `json:"version"`
			Want    string `json:"want"`
		} `json:"relay"`
		AddressIn []struct {
			In   json.RawMessage `json:"in"`
			Want json.RawMessage `json:"want"`
		} `json:"address_in"`
		AddressOut []struct {
			Version int             `json:"version"`
			In      json.RawMessage `json:"in"`
			Want    json.RawMessage `json:"want"`
		} `json:"address_out"`
	}
	require.NoError(t, json.Unmarshal(raw, &fx))
	for _, r := range fx.Accepts {
		require.Equal(t, r.Want, Protocol1Accepts(r.Version), "accepts %d", r.Version)
	}
	for _, r := range fx.PeerProtocol {
		require.Equal(t, r.Want, PeerProtocol(r.Advertised), "peer advertising %d", r.Advertised)
	}
	for _, r := range fx.LapseMethod {
		require.Equal(t, r.Want, Protocol1LapseMethod(r.Version), "lapse for %d", r.Version)
	}
	for _, r := range fx.Relay {
		require.Equal(t, r.Want, Protocol1Relay(r.Method, r.Version), "relay %s to %d", r.Method, r.Version)
	}
	for _, r := range fx.AddressIn {
		require.JSONEq(t, string(r.Want), string(Protocol1AddressIn(r.In)), "in %s", r.In)
	}
	for _, r := range fx.AddressOut {
		require.JSONEq(t, string(r.Want), string(Protocol1AddressOut(r.Version, r.In)), "out %d %s", r.Version, r.In)
		got := Protocol1EntriesOut(r.Version, []json.RawMessage{r.In})
		require.JSONEq(t, string(r.Want), string(got[0]))
	}
}

func TestAConnectionSpeaksWhatItsHelloSaid(t *testing.T) {
	require.Equal(t, ProtocolVersion, ConnProtocol(context.Background()), "a context with no connection is the current protocol")
	ctx := WithConnProtocol(context.Background(), ProtocolVersion)
	require.Equal(t, ProtocolVersion, ConnProtocol(ctx))
	Protocol1Record(ctx, Protocol1)
	require.Equal(t, Protocol1, ConnProtocol(ctx))
	require.Equal(t, Protocol1, ConnProtocol(WithConnProtocol(ctx, ProtocolVersion)), "a passage's protocol is not reset by the connection that serves it")
}
